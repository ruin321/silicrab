package main

// main.go -- command line entry point and dispatch for scrab.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const usageText = `scrab -- the Scrab Package Manager (Silicrab Linux)

usage: scrab [options] <command> [arguments]

operations:
  sync                     download and verify repository indexes (scrab-index)
  install <pkg|file>...    install packages with dependencies; foreign files
                           (.deb .rpm .apk .pkg.tar.zst .xbps .xpak .txz .tgz
                            .tazpkg .kpkg .drv .eopkg .pisi .scm) are imported
  remove <pkg>...          uninstall packages
  upgrade                  upgrade every outdated package
  search <keyword>...      search package names, descriptions and provides
  info <pkg>...            show package details
  list [--installed|--repo|--upgrades]
                           list installed / available / upgradable packages
  owns <path>              which package installed this file
  import <file>...         convert a foreign package into .scb (kept in the cache)
                           and show its metadata; install <file> is inline instead
  formats                  list the adapters scrab can import and what they can do
  alternatives             show the update-alternatives groups scrab manages
  build [dir|.scbsrc]      build a package from a Scrabuild recipe
  verify [file.scb...]     re-check payload checksums of packages
  check                    verify installed files against the database
  clean                    empty the package cache and build tree

configuration:
  repo add <name> <url>    add a repository
  repo remove <name>       remove a repository
  repo list                show configured repositories
  keygen                   create an ed25519 signing key pair
  key trust <repo> <file>  trust a repository's public key
  mkrepo <dir> --name <n> [--sign <key>]
                           regenerate a repository index (scrab-index)

options:
  --root <dir>       operate on an alternate install root
  --config <file>    alternate scrab.toml
  -y, --noconfirm    never ask for confirmation
  --no-scripts       do not run package install hooks
  --force            reinstall / downgrade even when versions match
  --asdeps           mark installed packages as dependencies
  --cascade          when removing, also remove dependents
  --nosave           on removal, delete modified files instead of *.scbsave
  --purge            on removal, never keep modified files
  --check            with upgrade: only report, change nothing
  --install          with build: install the package afterwards
  --outdir <dir>     with build: where to write the .scb
  --sign <key>       with build/mkrepo: sign with this private key
  --name <name>      with mkrepo: repository name
  --type deb         with repo add: this is a Debian/Ubuntu archive
  --type arch        with repo add: this is an Arch Linux mirror (core/extra)
  --suite <name>     with repo add --type deb: jammy, bookworm, stable ...
  --component <c>    with repo add: deb component (main, universe ...) or
                     arch repositories (core,extra -- default core,extra)
  --keyring <file>   with repo add --type deb: OpenPGP keyring for InRelease
  --allow-protected  let a foreign repo provide core components (danger)
  --from <repo>      install only from this source, e.g. --from debian
  --no-foreign-scripts
                     do not run an imported package's maintainer scripts
                     (default: run them in a chroot, with dpkg/scrab shims)
  --allow-foreign-scripts-in-root
                     as non-root with --root, run those scripts anyway: they
                     execute on the HOST, not inside the root
  --allow-downgrade-index
                     accept an index whose generation is older than the cache
  -v, --verbose      more output
  -V, --version      print version
`

type globalOpts struct {
	root                string
	config              string
	noconfirm           bool
	noscripts           bool
	force               bool
	asdeps              bool
	verbose             bool
	cascade             bool
	nosave              bool
	purge               bool
	checkOnly           bool
	doInstall           bool
	outdir              string
	sign                string
	name                string
	listMode            string
	repoType            string
	allowProtected      bool
	runForeign          bool
	noForeign           bool
	allowForeignInRoot  bool
	allowDowngradeIndex bool
	from                string
	suite               string
	component           string
	keyring             string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if err.Error() != "silent" {
			failf("%v", err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	var g globalOpts
	var cmd string
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		// after "shim" everything belongs to the tool being emulated: dpkg-query -W
		// must reach the shim untouched
		if cmd == "shim" {
			pos = append(pos, a)
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			name := strings.TrimLeft(a, "-")
			val := ""
			if j := strings.IndexByte(name, '='); j >= 0 {
				val, name = name[j+1:], name[:j]
			}
			take := func() string {
				if val != "" {
					return val
				}
				if i+1 < len(args) {
					i++
					return args[i]
				}
				return ""
			}
			switch name {
			case "root", "r":
				g.root = take()
			case "config":
				g.config = take()
			case "noconfirm", "y", "yes":
				g.noconfirm = true
			case "no-scripts", "noscripts":
				g.noscripts = true
			case "force", "f":
				g.force = true
			case "asdeps":
				g.asdeps = true
			case "verbose", "v":
				g.verbose = true
			case "cascade":
				g.cascade = true
			case "nosave":
				g.nosave = true
			case "purge":
				g.purge = true
			case "check":
				g.checkOnly = true
			case "install":
				g.doInstall = true
			case "outdir":
				g.outdir = take()
			case "sign":
				g.sign = take()
			case "name":
				g.name = take()
			case "type":
				g.repoType = take()
			case "suite":
				g.suite = take()
			case "component":
				g.component = take()
			case "keyring":
				g.keyring = take()
			case "allow-protected":
				g.allowProtected = true
			case "run-foreign-scripts", "foreign-scripts":
				g.runForeign = true
			case "no-foreign-scripts", "no-scriptlets":
				g.noForeign = true
			case "allow-foreign-scripts-in-root":
				g.allowForeignInRoot = true
			case "allow-downgrade-index":
				g.allowDowngradeIndex = true
			case "from":
				g.from = take()
			case "installed":
				g.listMode = "installed"
			case "repo":
				g.listMode = "repo"
			case "upgrades", "upgradable":
				g.listMode = "upgrades"
			case "help", "h":
				fmt.Print(usageText)
				return nil
			case "version", "V":
				fmt.Printf("scrab %s (Silicrab Linux)\n", scrabVersion)
				return nil
			default:
				return fmt.Errorf("unknown option %q (try: scrab --help)", a)
			}
			continue
		}
		if cmd == "" {
			cmd = a
		} else {
			pos = append(pos, a)
		}
	}

	if cmd == "" {
		fmt.Print(usageText)
		return nil
	}

	cfg, err := LoadConfig(g.root, g.config)
	if err != nil {
		return err
	}
	cfg.Noconfirm = g.noconfirm
	cfg.NoScripts = g.noscripts
	cfg.Force = g.force
	cfg.AsDeps = g.asdeps
	cfg.Verbose = g.verbose
	cfg.AllowProtected = g.allowProtected
	cfg.FromRepo = g.from
	cfg.AllowForeignScriptsInRoot = cfg.AllowForeignScriptsInRoot || g.allowForeignInRoot
	cfg.AllowDowngradeIndex = cfg.AllowDowngradeIndex || g.allowDowngradeIndex
	if g.noForeign {
		cfg.RunForeignScripts = false
	} else if g.runForeign {
		cfg.RunForeignScripts = true
	}

	switch cmd {
	case "sync":
		return cmdSync(cfg)
	case "install":
		return cmdInstall(cfg, pos, installOpts{})
	case "remove", "uninstall", "rm":
		return Remove(cfg, mustDB(cfg), pos, RemoveOpts{
			Cascade: g.cascade, NoSave: g.nosave, Purge: g.purge, Noconfirm: g.noconfirm,
		})
	case "upgrade", "update":
		return cmdUpgrade(cfg, g.checkOnly)
	case "search":
		return cmdSearch(cfg, pos)
	case "info":
		return cmdInfo(cfg, pos)
	case "shim":
		return cmdShim(cfg, pos)
	case "alternatives", "alts":
		return cmdAlternatives(cfg)
	case "list":
		return cmdList(cfg, g.listMode)
	case "owns":
		if len(pos) != 1 {
			return fmt.Errorf("usage: scrab owns <path>")
		}
		return cmdOwns(cfg, pos[0])
	case "import":
		return cmdImport(cfg, pos)
	case "formats":
		return cmdFormats()
	case "build":
		target := ""
		if len(pos) > 0 {
			target = pos[0]
		}
		return cmdBuild(cfg, BuildOpts{Target: target, OutDir: g.outdir, Install: g.doInstall, SignKey: g.sign})
	case "verify":
		return cmdVerify(cfg, pos)
	case "check":
		return cmdCheck(cfg)
	case "clean":
		return cmdClean(cfg)
	case "repo":
		return cmdRepo(cfg, g, pos)
	case "keygen":
		return cmdKeygen(g.outdir)
	case "key":
		return cmdKey(cfg, pos)
	case "mkrepo":
		if len(pos) != 1 {
			return fmt.Errorf("usage: scrab mkrepo <dir> --name <repo> [--sign <key>]")
		}
		name := g.name
		if name == "" {
			name = filepath.Base(filepath.Clean(pos[0]))
		}
		return cmdMkrepo(name, pos[0], g.sign)
	default:
		return fmt.Errorf("unknown command %q (try: scrab --help)", cmd)
	}
}

func mustDB(cfg *Config) *LocalDB {
	db, err := OpenLocalDB(cfg)
	if err != nil {
		failf("%v", err)
		os.Exit(1)
	}
	return db
}

func cmdRepo(cfg *Config, g globalOpts, pos []string) error {
	if len(pos) == 0 {
		return fmt.Errorf("usage: scrab repo add|remove|list")
	}
	switch pos[0] {
	case "add":
		if len(pos) < 3 {
			return fmt.Errorf("usage: scrab repo add <name> <url>")
		}
		for _, existing := range cfg.Repos {
			if existing.Name == pos[1] {
				return fmt.Errorf("a source named %q already exists (%s) -- pick another name or remove it first: scrab repo remove %s",
					pos[1], existing.URL, pos[1])
			}
		}
		r := Repo{Name: pos[1], URL: pos[2], Type: g.repoType,
			Suite: g.suite, Component: g.component, Keyring: g.keyring}
		if err := AddRepo(cfg.ConfigPath, r); err != nil {
			return err
		}
		info("added repository %s -> %s", pos[1], pos[2])
		if r.IsDeb() {
			info("deb archive: suite=%s component=%s", r.Suite, r.Component)
			warnMixedSuites(r)
			if r.Keyring == "" {
				if cfg.RequireSignature {
					warn("no keyring set; sync will refuse this source (require_signature = true): add keyring = \"...\" in the [[repo]] block, or set require_signature = false")
				} else {
					warn("no keyring set; require_signature = false, so metadata and packages are fetched without a signature check")
				}
			}
		}
		info("next: scrab sync")
		return nil
	case "remove", "rm":
		if len(pos) < 2 {
			return fmt.Errorf("usage: scrab repo remove <name>")
		}
		// Installed packages remember their origin. Removing the source does not
		// uninstall them, but their origin becomes dangling -- say so instead of
		// letting the next `scrab upgrade` silently walk a different lineage.
		if db, err := OpenLocalDB(cfg); err == nil {
			n := 0
			for _, ip := range db.All() {
				if strings.HasPrefix(ip.Pkg.Origin, pos[1]+"/") {
					n++
				}
			}
			if n > 0 {
				warn("%d installed package(s) came from %q; their origin is now dangling, upgrade will fall back to the remaining sources", n, pos[1])
			}
		}
		if err := RemoveRepo(cfg.ConfigPath, pos[1]); err != nil {
			return err
		}
		info("removed repository %s", pos[1])
		return nil
	case "list", "ls":
		return cmdRepoList(cfg)
	}
	return fmt.Errorf("unknown repo subcommand %q", pos[0])
}

func cmdKey(cfg *Config, pos []string) error {
	if len(pos) > 0 && pos[0] == "trust" {
		if len(pos) < 3 {
			return fmt.Errorf("usage: scrab key trust <repo> <public-key-file>")
		}
		return cmdKeyTrust(cfg, pos[1], pos[2])
	}
	return fmt.Errorf("usage: scrab key trust <repo> <public-key-file>")
}

// ---- install / upgrade ----

type installOpts struct {
	upgrade bool
}

func cmdInstall(cfg *Config, targets []string, opts installOpts) error {
	if len(targets) == 0 {
		return fmt.Errorf("usage: scrab install <package>...")
	}
	idxs, db, err := loadIndexesAndDB(cfg)
	if err != nil {
		return err
	}
	s := NewSolver(cfg, db, idxs)
	if cfg.FromRepo != "" {
		known := false
		for _, r := range cfg.Repos {
			if r.Name == cfg.FromRepo {
				known = true
				break
			}
		}
		if !known {
			names := []string{"local"}
			for _, r := range cfg.Repos {
				names = append(names, r.Name)
			}
			return fmt.Errorf("--from %q: no such source (known: %s)", cfg.FromRepo, strings.Join(names, ", "))
		}
		s.from = cfg.FromRepo
		info("source pinned to %q", cfg.FromRepo)
	}

	names := make([]string, 0, len(targets))
	for _, t := range targets {
		// a path to a foreign package: import it first, then install the .scb
		if fi, serr := os.Stat(t); serr == nil && !fi.IsDir() {
			if f := formatByExt(t); f != nil && f.Name != "scb" {
				meta, out, err := ImportPackage(cfg, t)
				if err != nil {
					return err
				}
				info("preflight %s %s via the %s adapter (inline, not added to any source)",
					meta.Name, meta.Ver().String(), f.Name)
				if meta.ScriptPolicy != "" {
					info("scripts=%s%s", meta.ScriptPolicy,
						map[bool]string{true: " (run because --run-foreign-scripts)", false: " (stored, not run)"}[cfg.RunForeignScripts])
				}
				defer os.Remove(out)
				t = out
			}
		}
		if strings.HasSuffix(t, ".scb") {
			abs, err := filepath.Abs(t)
			if err != nil {
				return err
			}
			h, err := ReadSCB(abs)
			if err != nil {
				return err
			}
			p := h.Meta
			p.RepoName = "local"
			p.LocalFile = abs
			s.byName[p.Name] = candidate{pkg: p, repo: "local"}
			names = append(names, p.Name)
			continue
		}
		names = append(names, t)
	}

	plan, err := s.Resolve(names, cfg.Force, opts.upgrade)
	if err != nil {
		return err
	}
	for _, s := range plan.skipped {
		info("%s", s)
	}
	for _, fb := range s.fellBack {
		info("note: %s", fb)
	}
	if len(plan.provided) > 0 {
		seen := map[string]bool{}
		var names []string
		for _, n := range plan.provided {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		sort.Strings(names)
		info("provided by Silicrab itself, not imported: %s", strings.Join(names, ", "))
		if !cfg.AllowProtected {
			// Silently dropping these is what turns into "installed fine, then
			// every binary dies with ENOENT"; say what it costs and how to opt in.
			warn("these are core components: foreign binaries that link them will not run until this rootfs has its own build of them (or you pass --allow-protected)")
		}
	}
	if len(plan.Entries) == 0 {
		info("nothing to do")
		return nil
	}

	headers, err := s.Preflight(plan)
	if err != nil {
		return err
	}

	var totalDown, totalSize int64
	var summary []string
	for _, e := range plan.Entries {
		totalDown += e.Pkg.PackedSize
		totalSize += e.Pkg.Size
		action := ""
		if e.Action == "upgrade" {
			action = " (upgrade " + e.Old.Ver().String() + " -> " + e.Pkg.Ver().String() + ")"
		}
		summary = append(summary, fmt.Sprintf("  %s %s%s", e.Pkg.Name, e.Pkg.Ver().String(), action))
	}
	fmt.Printf("\nPackages (%d):\n%s\n", len(plan.Entries), strings.Join(summary, "\n"))
	fmt.Printf("\nTotal download size : %s\n", humanSize(totalDown))
	fmt.Printf("Total installed size: %s\n\n", humanSize(totalSize))

	if !confirm(cfg.Noconfirm, "Proceed with installation?") {
		info("aborted")
		return nil
	}

	if err := s.Execute(plan, headers, ExecOpts{Noconfirm: cfg.Noconfirm, NoScripts: cfg.NoScripts}); err != nil {
		return err
	}
	info("transaction finished: %d package(s)", len(plan.Entries))
	if n, err := linkForeignLibs(cfg); err != nil {
		warn("could not publish imported libraries to the loader: %v", err)
	} else if n > 0 {
		info("published %d imported libraries where the loader looks for them", n)
	}
	if !rootHasLibc(cfg) {
		// Do not let "transaction finished" read as "you have working programs":
		// the warnings above already named the loaders that are missing, this
		// line explains why they are missing at all -- and, more importantly,
		// how to get out of it without guessing, because libc6 is a protected
		// component and a plain `install libc6` gets refused.
		fmt.Printf("note: this rootfs has no C library, so foreign ELF binaries were installed but cannot run yet\n")
		fmt.Printf("note: libc6 is a core component, so it is never pulled in automatically; to take the distribution's copy anyway:\n")
		fmt.Printf("      scrab install libc6 --from <repo> --allow-protected\n")
	}
	return nil
}

// rootHasLibc reports whether the target root has a dynamic loader at all.
func rootHasLibc(cfg *Config) bool {
	for _, pat := range []string{"lib/ld-linux*.so*", "lib/ld-musl-*.so*", "lib64/ld-linux*.so*", "lib/libc.so.6", "usr/lib/libc.so.6"} {
		if m, _ := filepath.Glob(cfg.Path(pat)); len(m) > 0 {
			return true
		}
	}
	return false
}

func cmdUpgrade(cfg *Config, checkOnly bool) error {
	idxs, db, err := loadIndexesAndDB(cfg)
	if err != nil {
		return err
	}
	if len(idxs) == 0 {
		return fmt.Errorf("no repository index available, run: scrab sync")
	}
	s := NewSolver(cfg, db, idxs)
	if cfg.FromRepo != "" {
		known := false
		for _, r := range cfg.Repos {
			if r.Name == cfg.FromRepo {
				known = true
				break
			}
		}
		if !known {
			names := []string{"local"}
			for _, r := range cfg.Repos {
				names = append(names, r.Name)
			}
			return fmt.Errorf("--from %q: no such source (known: %s)", cfg.FromRepo, strings.Join(names, ", "))
		}
		s.from = cfg.FromRepo
		info("source pinned to %q", cfg.FromRepo)
	}
	var targets []string
	type row struct{ name, from, to string }
	var rows []row
	for _, ip := range db.All() {
		c, ok := upgradeCandidate(s, ip)
		if !ok {
			continue
		}
		if c.pkg.Ver().Compare(ip.Pkg.Ver()) > 0 {
			targets = append(targets, ip.Pkg.Name)
			rows = append(rows, row{ip.Pkg.Name, ip.Pkg.Ver().String(), c.pkg.Ver().String()})
		}
	}
	if len(rows) == 0 {
		info("system is up to date")
		return nil
	}
	fmt.Printf("%-24s %-16s %s\n", "NAME", "INSTALLED", "AVAILABLE")
	for _, r := range rows {
		fmt.Printf("%-24s %-16s %s\n", r.name, r.from, r.to)
	}
	if checkOnly {
		fmt.Printf("\n%d upgrade(s) available\n", len(rows))
		return nil
	}
	return cmdInstall(cfg, targets, installOpts{upgrade: true})
}

// upgradeCandidate picks the build an upgrade should go to. With --from the
// source is pinned. Otherwise the package's own origin source wins (that is the
// source it was installed from, so upgrades stay in the same lineage); only when
// that source is gone or has no newer build do we fall back to the global
// best-by-version pick, with a note. Ties are broken by [[repo]] order because
// byName keeps the first repository that reached the winning version.
func upgradeCandidate(s *Solver, ip *InstalledPkg) (candidate, bool) {
	if s.from != "" {
		return s.Find(ParseDepSpec(ip.Pkg.Name))
	}
	origin := ip.Pkg.Origin
	if i := strings.Index(origin, "/"); i > 0 && !strings.HasPrefix(origin, "local:") {
		repo := origin[:i]
		if m := s.byRepo[repo]; m != nil {
			if c, ok := m[ip.Pkg.Name]; ok && c.pkg.Ver().Compare(ip.Pkg.Ver()) > 0 {
				return c, true
			}
		}
	}
	c, ok := s.byName[ip.Pkg.Name]
	if !ok {
		return candidate{}, false
	}
	if origin != "" && !strings.HasPrefix(origin, "local:") && !strings.HasPrefix(origin, c.repo+"/") {
		info("%s: origin source %q is gone, falling back to %q", ip.Pkg.Name, origin, c.repo)
	}
	return c, true
}
