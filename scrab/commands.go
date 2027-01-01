package main

// commands.go -- the non-transactional subcommands: sync, search, info, list,
// owns, clean, key, mkrepo, verify, repo, check.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func loadIndexesAndDB(cfg *Config) ([]*Index, *LocalDB, error) {
	db, err := OpenLocalDB(cfg)
	if err != nil {
		return nil, nil, err
	}
	idxs, err := LoadSyncedIndexes(cfg)
	if err != nil {
		return nil, nil, err
	}
	return idxs, db, nil
}

// ---- sync ----

func cmdSync(cfg *Config) error {
	if len(cfg.Repos) == 0 {
		warn("no repositories configured; add one with: scrab repo add official <url>")
		return nil
	}
	for _, r := range cfg.Repos {
		dir := filepath.Join(cfg.SyncDir(), r.Name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		indexPath := filepath.Join(dir, "scrab-index")
		stashedOld, _ := os.ReadFile(indexPath)
		if r.IsArch() {
			info("syncing %s from %s (arch archive)", r.Name, r.URL)
			ix, err := syncArchRepo(cfg, r)
			if err != nil {
				return err
			}
			if err := os.WriteFile(indexPath, ix.encode(), 0644); err != nil {
				return err
			}
			info("%s: %d package(s) indexed", r.Name, len(ix.Packages))
			continue
		}
		if r.IsDeb() {
			info("syncing %s from %s (deb archive)", r.Name, r.URL)
			ix, err := syncDebRepo(cfg, r)
			if err != nil {
				return err
			}
			if err := os.WriteFile(indexPath, ix.encode(), 0644); err != nil {
				return err
			}
			info("%s: %d package(s) indexed", r.Name, len(ix.Packages))
			continue
		}
		info("syncing %s from %s", r.Name, r.URL)
		if err := fetchTo(urlJoin(r.URL, "scrab-index"), indexPath); err != nil {
			return err
		}
		idxs, err := os.ReadFile(indexPath)
		if err != nil {
			return err
		}
		ix, err := parseIndex(idxs, r.Name)
		if err != nil {
			return fmt.Errorf("%s: %w", r.Name, err)
		}
		if err := checkGeneration(cfg, r.Name, ix, stashedOld); err != nil {
			return err
		}
		if cfg.RequireSignature {
			if err := fetchTo(urlJoin(r.URL, "scrab-index.sig"), indexPath+".sig"); err != nil {
				return fmt.Errorf("%s: cannot fetch scrab-index.sig: %w (disable with require_signature = false)", r.Name, err)
			}
			pub, kid, err := LoadPublicKey(cfg.trustedKeyPath(r.Name))
			if err != nil {
				return fmt.Errorf("repository %q has no trusted key in %s; run: scrab key trust %s <public-key-file>",
					r.Name, cfg.KeyDir(), r.Name)
			}
			if err := VerifyFile(indexPath, pub); err != nil {
				return err
			}
			info("%s: signature OK (key %s)", r.Name, kid)
		} else {
			warn("%s: require_signature is disabled, index is not verified", r.Name)
		}
		info("%s: %d package(s), generation %d", r.Name, len(ix.Packages), ix.Generation)
	}
	return nil
}

// ---- search / info / list ----

func matchPkg(p *Package, terms []string) bool {
	hay := strings.ToLower(p.Name + " " + p.Description + " " + strings.Join(p.Provides, " ") + " " + strings.Join(p.Groups, " "))
	for _, t := range terms {
		if !strings.Contains(hay, strings.ToLower(t)) {
			return false
		}
	}
	return true
}

func cmdSearch(cfg *Config, terms []string) error {
	if len(terms) == 0 {
		return fmt.Errorf("usage: scrab search <keyword>...")
	}
	idxs, db, err := loadIndexesAndDB(cfg)
	if err != nil {
		return err
	}
	var rows [][3]string
	for _, ix := range idxs {
		for _, p := range ix.Packages {
			if !matchPkg(p, terms) {
				continue
			}
			mark := ""
			if ip, ok := db.Get(p.Name); ok {
				mark = " [installed: " + ip.Pkg.Ver().String() + "]"
			}
			rows = append(rows, [3]string{
				ix.Repo + "/" + p.Name,
				p.Ver().String(),
				p.Description + mark,
			})
		}
	}
	if len(rows) == 0 {
		info("no packages matched %q", strings.Join(terms, " "))
		return nil
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i][0] < rows[j][0] })
	for _, r := range rows {
		fmt.Printf("%-28s %-14s %s\n", r[0], r[1], r[2])
	}
	fmt.Printf("\n%d result(s)\n", len(rows))
	return nil
}

func cmdInfo(cfg *Config, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("usage: scrab info <package>...")
	}
	idxs, db, err := loadIndexesAndDB(cfg)
	if err != nil {
		return err
	}
	s := NewSolver(cfg, db, idxs)
	for i, n := range names {
		if i > 0 {
			fmt.Println()
		}
		c, ok := s.Find(ParseDepSpec(n))
		var p *Package
		repoName := ""
		providedAs := ""
		if ok {
			p = c.pkg
			repoName = c.repo
		} else if ip, ok := db.Get(n); ok {
			p = ip.Pkg
		} else if ip, pr, ok := db.Provider(n); ok {
			// `scrab info glibc` has to work: the C library ships as
			// silicrab-libc and is what the dependencies actually resolve to.
			p = ip.Pkg
			providedAs = pr
		} else {
			failf("package %q not found", n)
			continue
		}
		fmt.Printf("Name           : %s\n", p.Name)
		if providedAs != "" {
			fmt.Printf("Provided as    : %s\n", providedAs)
		}
		if repoName != "" {
			fmt.Printf("Repository     : %s\n", repoName)
		}
		fmt.Printf("Version        : %s\n", p.Ver().String())
		fmt.Printf("Architecture   : %s\n", p.Arch)
		fmt.Printf("Description    : %s\n", p.Description)
		if p.URL != "" {
			fmt.Printf("URL            : %s\n", p.URL)
		}
		fmt.Printf("Licenses       : %s\n", strings.Join(p.Licenses, " "))
		if p.Adapter != "" && p.Adapter != "scb" {
			fmt.Printf("Adapter        : %s\n", p.Adapter)
		}
		if p.Origin != "" {
			fmt.Printf("Origin         : %s\n", p.Origin)
		}
		if p.ScriptPolicy != "" {
			fmt.Printf("Scripts        : %s\n", p.ScriptPolicy)
		}
		if p.Notes != "" {
			fmt.Printf("Notes          : %s\n", p.Notes)
		}
		if len(p.PreDepends) > 0 {
			fmt.Printf("Pre-Depends    : %s\n", strings.Join(p.PreDepends, "  "))
		}
		if len(p.Alternatives) > 0 {
			fmt.Printf("Alternatives   : %s\n", strings.Join(p.Alternatives, "  "))
		}
		if len(p.Depends) > 0 {
			fmt.Printf("Depends on     : %s\n", strings.Join(p.Depends, "  "))
		}
		if len(p.OptDepends) > 0 {
			fmt.Printf("Optional deps  : %s\n", strings.Join(p.OptDepends, "  "))
		}
		if len(p.Provides) > 0 {
			fmt.Printf("Provides       : %s\n", strings.Join(p.Provides, "  "))
		}
		if len(p.Conflicts) > 0 {
			fmt.Printf("Conflicts with : %s\n", strings.Join(p.Conflicts, "  "))
		}
		fmt.Printf("Download size  : %s\n", humanSize(p.PackedSize))
		fmt.Printf("Installed size : %s\n", humanSize(p.Size))
		if p.SHA256 != "" {
			fmt.Printf("SHA256         : %s\n", p.SHA256)
		}
		if p.Filename != "" {
			fmt.Printf("Filename       : %s\n", p.Filename)
		}
		if ip, ok := db.Get(p.Name); ok {
			fmt.Printf("Status         : installed %s (%s, since %s)\n",
				ip.Pkg.Ver().String(), ip.Pkg.Reason, ip.Pkg.InstallDate)
			fmt.Printf("Files          : %d\n", len(ip.Manifest))
			missing := 0
			for _, e := range ip.Manifest {
				if _, err := os.Lstat(cfg.Path(e.Path)); err != nil {
					missing++
				}
			}
			if missing > 0 {
				fmt.Printf("Missing files  : %d\n", missing)
			}
		} else {
			fmt.Printf("Status         : not installed\n")
		}
	}
	return nil
}

func cmdList(cfg *Config, mode string) error {
	idxs, db, err := loadIndexesAndDB(cfg)
	if err != nil {
		return err
	}
	switch mode {
	case "installed", "":
		pkgs := db.All()
		if len(pkgs) == 0 {
			info("no packages installed")
			return nil
		}
		fmt.Printf("%-24s %-16s %-12s %s\n", "NAME", "VERSION", "REASON", "SIZE")
		for _, ip := range pkgs {
			fmt.Printf("%-24s %-16s %-12s %s\n", ip.Pkg.Name, ip.Pkg.Ver().String(), ip.Pkg.Reason, humanSize(ip.Pkg.Size))
		}
		fmt.Printf("\n%d package(s) installed\n", len(pkgs))
	case "repo":
		var rows [][3]string
		for _, ix := range idxs {
			for _, p := range ix.Packages {
				rows = append(rows, [3]string{p.Name, p.Ver().String(), ix.Repo})
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i][0] < rows[j][0] })
		for _, r := range rows {
			fmt.Printf("%-24s %-16s %s\n", r[0], r[1], r[2])
		}
		fmt.Printf("\n%d package(s) available\n", len(rows))
	case "upgrades":
		s := NewSolver(cfg, db, idxs)
		n := 0
		for _, ip := range db.All() {
			c, ok := s.byName[ip.Pkg.Name]
			if !ok {
				continue
			}
			if c.pkg.Ver().Compare(ip.Pkg.Ver()) > 0 {
				fmt.Printf("%-24s %-16s -> %s\n", ip.Pkg.Name, ip.Pkg.Ver().String(), c.pkg.Ver().String())
				n++
			}
		}
		if n == 0 {
			info("system is up to date")
		}
	default:
		return fmt.Errorf("unknown list mode %q", mode)
	}
	return nil
}

func cmdOwns(cfg *Config, path string) error {
	db, err := OpenLocalDB(cfg)
	if err != nil {
		return err
	}
	clean := filepath.Clean(path)
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	if owner, ok := db.Owner(clean); ok {
		fmt.Printf("%s is owned by %s\n", clean, owner)
		return nil
	}
	failf("no installed package owns %s", clean)
	return fmt.Errorf("not owned")
}

// ---- maintenance ----

func cmdClean(cfg *Config) error {
	for _, dir := range []string{cfg.PkgCacheDir(), cfg.BuildDir()} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		n := 0
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err == nil {
				n++
			}
		}
		info("cleaned %s (%d entries)", dir, n)
	}
	return nil
}

func cmdKeygen(outdir string) error {
	key, err := GenerateKey()
	if err != nil {
		return err
	}
	if outdir == "" {
		outdir = "."
	}
	if err := os.MkdirAll(outdir, 0755); err != nil {
		return err
	}
	priv := filepath.Join(outdir, "scrab.key")
	pub := filepath.Join(outdir, "scrab.pub")
	if err := key.SavePrivate(priv); err != nil {
		return err
	}
	if err := key.SavePublic(pub); err != nil {
		return err
	}
	info("generated key %s", key.KeyID)
	fmt.Printf("  private key: %s (keep secret, chmod 600)\n", priv)
	fmt.Printf("  public key : %s (publish at <repo>/scrab.pub)\n", pub)
	return nil
}

func cmdKeyTrust(cfg *Config, repo, pubfile string) error {
	pub, kid, err := LoadPublicKey(pubfile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.KeyDir(), 0755); err != nil {
		return err
	}
	data, err := os.ReadFile(pubfile)
	if err != nil {
		return err
	}
	raw := Toml{
		"algorithm":  "ed25519",
		"key_id":     kid,
		"public_key": encodeB64(pub),
	}
	dest := cfg.trustedKeyPath(repo)
	if err := os.WriteFile(dest, EncodeTOML(raw), 0644); err != nil {
		return err
	}
	info("trusted key %s for repository %q -> %s", kid, repo, dest)
	_ = data
	return nil
}

func cmdMkrepo(name, dir, keyPath string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	ix := &Index{Repo: name, Arch: hostArch(), Created: nowRFC3339()}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".scb") {
			continue
		}
		h, err := ReadSCB(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		p := h.Meta
		p.Filename = e.Name()
		ix.Packages = append(ix.Packages, p)
	}
	if len(ix.Packages) == 0 {
		return fmt.Errorf("%s: no .scb packages found", dir)
	}
	sort.Slice(ix.Packages, func(i, j int) bool { return ix.Packages[i].Name < ix.Packages[j].Name })
	// Strictly monotonic: never reuse a generation number, so a client that saw
	// generation N can never be shown a re-signed index with N again.
	gen := nowUnix()
	if old, err := os.ReadFile(filepath.Join(dir, "scrab-index")); err == nil {
		if oix, err := parseIndex(old, name); err == nil && oix.Generation >= gen {
			gen = oix.Generation + 1
		}
	}
	ix.Generation = gen
	idxPath := filepath.Join(dir, "scrab-index")
	if err := os.WriteFile(idxPath, ix.encode(), 0644); err != nil {
		return err
	}
	info("wrote %s (%d packages, generation %d)", idxPath, len(ix.Packages), ix.Generation)
	if keyPath != "" {
		key, err := LoadPrivateKey(keyPath)
		if err != nil {
			return err
		}
		if err := SignFile(idxPath, key); err != nil {
			return err
		}
		if err := key.SavePublic(filepath.Join(dir, "scrab.pub")); err != nil {
			return err
		}
		info("signed with key %s (%s.sig)", key.KeyID, filepath.Base(idxPath))
	}
	return nil
}

func cmdVerify(cfg *Config, targets []string) error {
	if len(targets) == 0 {
		entries, err := os.ReadDir(cfg.PkgCacheDir())
		if err != nil {
			return err
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".scb") {
				targets = append(targets, filepath.Join(cfg.PkgCacheDir(), e.Name()))
			}
		}
	}
	if len(targets) == 0 {
		info("nothing to verify")
		return nil
	}
	bad := 0
	for _, t := range targets {
		n, err := verifySCB(t)
		if err != nil {
			failf("%s: %v", t, err)
			bad++
			continue
		}
		fmt.Printf("%s: OK (%d files)\n", filepath.Base(t), n)
	}
	if bad > 0 {
		return fmt.Errorf("%d package(s) failed verification", bad)
	}
	return nil
}

// cmdCheck walks the installed manifests and reports drift.
func cmdCheck(cfg *Config) error {
	db, err := OpenLocalDB(cfg)
	if err != nil {
		return err
	}
	bad := 0
	for _, ip := range db.All() {
		if ip.Pkg.Degraded {
			fmt.Printf("degraded %s (%s): post-install hook failed, rerun: scrab install --force %s\n",
				ip.Pkg.Ver().String(), ip.Pkg.Name, ip.Pkg.Name)
			bad++
		}
		for _, e := range ip.Manifest {
			if e.Type == 'd' {
				continue
			}
			if contains(ip.Pkg.Backup, e.Path) {
				continue // user-editable configuration: drift is expected
			}
			path := cfg.Path(e.Path)
			fi, err := os.Lstat(path)
			if err != nil {
				fmt.Printf("missing  %s (%s)\n", e.Path, ip.Pkg.Name)
				bad++
				continue
			}
			if e.Type == 'f' && fi.Mode().IsRegular() && e.SHA256 != "" && e.SHA256 != "-" {
				sum, _, herr := hashFile(path)
				if herr == nil && sum != e.SHA256 {
					fmt.Printf("modified %s (%s)\n", e.Path, ip.Pkg.Name)
					bad++
				}
			}
		}
	}
	if bad == 0 {
		info("all installed files match the database")
	}
	return nil
}

func cmdRepoList(cfg *Config) error {
	if len(cfg.Repos) == 0 {
		info("no repositories configured")
		return nil
	}
	fmt.Printf("%-16s %-6s %-22s %-10s %s\n", "NAME", "TYPE", "SUITE", "STATE", "URL")
	for _, r := range cfg.Repos {
		synced := "-"
		if _, err := os.Stat(filepath.Join(cfg.SyncDir(), r.Name, "scrab-index")); err == nil {
			synced = "synced"
		}
		typ := r.Type
		if typ == "" {
			typ = "scrab"
		}
		suite := "-"
		if r.IsDeb() {
			suite = r.Suite
			if r.Component != "" {
				suite += "/" + r.Component
			}
		}
		if r.IsArch() {
			suite = strings.Join(archSubRepos(r), ",")
		}
		fmt.Printf("%-16s %-6s %-22s %-10s %s\n", r.Name, typ, suite, synced, r.URL)
	}
	return nil
}

// ---- import / formats ----

// cmdImport converts foreign packages into .scb and prints what it found.
func cmdImport(cfg *Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: scrab import <file>...")
	}
	for _, a := range args {
		f := formatByExt(a)
		if f == nil {
			return fmt.Errorf("%s: unrecognised package format (known: %s)", a, knownExtList())
		}
		if f.Name == "ebuild" {
			meta, vars := ebuildMeta(a)
			if meta == nil {
				return fmt.Errorf("%s: cannot read ebuild", a)
			}
			fmt.Printf("source recipe  %s %s\n", meta.Name, meta.Ver().String())
			fmt.Printf("  format    %s (Gentoo)\n", f.Name)
			if meta.Description != "" {
				fmt.Printf("  summary   %s\n", meta.Description)
			}
			if meta.URL != "" {
				fmt.Printf("  homepage  %s\n", meta.URL)
			}
			for _, k := range []string{"SLOT", "KEYWORDS", "IUSE", "SRC_URI", "DEPEND", "RDEPEND"} {
				if v := vars[k]; v != "" {
					fmt.Printf("  %-9s %s\n", k, v)
				}
			}
			info("a .ebuild is a source recipe; nothing was installed (use a Scrabuild recipe)")
			continue
		}
		meta, out, err := ImportPackage(cfg, a)
		if err != nil {
			return err
		}
		fmt.Printf("imported        %s-%s  (%s)\n", meta.Name, meta.Ver().String(), meta.Format)
		if meta.Arch != "" {
			fmt.Printf("  arch        %s\n", meta.Arch)
		}
		if meta.Description != "" {
			fmt.Printf("  summary     %s\n", meta.Description)
		}
		if meta.URL != "" {
			fmt.Printf("  homepage    %s\n", meta.URL)
		}
		if len(meta.Depends) > 0 {
			fmt.Printf("  depends     %s\n", strings.Join(meta.Depends, ", "))
		}
		info("wrote %s", out)
	}
	return nil
}

// cmdFormats prints the supported import formats.
func cmdFormats() error {
	fmt.Printf("%-8s %-7s %-18s %-12s %s\n", "ADAPTER", "KIND", "SCRIPTLETS", "ALTERNATIVES", "EXTENSIONS")
	for _, f := range pkgFormats {
		alts := "-"
		if f.Alts {
			alts = "native"
		}
		fmt.Printf("%-8s %-7s %-18s %-12s %s\n", f.Name, f.Kind, f.Script, alts, strings.Join(f.Exts, " "))
		if f.Note != "" {
			fmt.Printf("%-8s %-7s %-18s %-12s   %s\n", "", "", "", "", f.Note)
		}
	}
	return nil
}

// checkGeneration refuses an index whose generation went backwards. A replayed
// old index is exactly an index with a smaller generation than the one already
// cached, so this is the replay guard; --allow-downgrade-index is the escape
// hatch for a repository that legitimately had to be rebuilt from scratch.
func checkGeneration(cfg *Config, repo string, fresh *Index, oldBytes []byte) error {
	if len(oldBytes) == 0 {
		return nil
	}
	old, err := parseIndex(oldBytes, repo)
	if err != nil {
		return nil
	}
	if fresh.Generation >= old.Generation {
		return nil
	}
	if cfg.AllowDowngradeIndex {
		warn("%s: index generation went backwards (%d -> %d), accepted because --allow-downgrade-index", repo, old.Generation, fresh.Generation)
		return nil
	}
	return fmt.Errorf("%s: refusing index downgrade (generation %d -> %d); if the repository really was rebuilt, rerun with --allow-downgrade-index",
		repo, old.Generation, fresh.Generation)
}
