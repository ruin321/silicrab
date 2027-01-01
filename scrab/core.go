package main

// core.go -- transaction engine: resolving dependencies, installing, uprading
// and removing packages.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type candidate struct {
	pkg  *Package
	repo string
}

type Solver struct {
	cfg       *Config
	db        *LocalDB
	byName    map[string]candidate
	providers map[string][]candidate
	// byRepo keeps the best candidate per repository, so --from <repo> can still
	// find a package whose newest version lives elsewhere.
	byRepo map[string]map[string]candidate
	// from, when set, is the repository the user asked for (--from <repo>).
	from string
	// fellBack records names requested from "from" that had to come from
	// somewhere else (either missing there, or a dependency not carried by it).
	fellBack []string
}

func NewSolver(cfg *Config, db *LocalDB, idxs []*Index) *Solver {
	s := &Solver{cfg: cfg, db: db, byName: map[string]candidate{}, providers: map[string][]candidate{},
		byRepo: map[string]map[string]candidate{}}
	for _, ix := range idxs {
		for _, p := range ix.Packages {
			if !archMatches(p.Arch, cfg.Arch) {
				continue
			}
			cur, ok := s.byName[p.Name]
			if !ok || p.Ver().Compare(cur.pkg.Ver()) > 0 {
				s.byName[p.Name] = candidate{pkg: p, repo: ix.Repo}
			}
			m, ok := s.byRepo[ix.Repo]
			if !ok {
				m = map[string]candidate{}
				s.byRepo[ix.Repo] = m
			}
			if cur, ok := m[p.Name]; !ok || p.Ver().Compare(cur.pkg.Ver()) > 0 {
				m[p.Name] = candidate{pkg: p, repo: ix.Repo}
			}
			for _, pr := range p.Provides {
				spec := ParseDepSpec(pr)
				s.providers[spec.Name] = append(s.providers[spec.Name], candidate{pkg: p, repo: ix.Repo})
			}
		}
	}
	return s
}

// Find returns the best repository package matching a dependency spec. When the
// solver is pinned to one repository, that repository is consulted first and the
// global search is only a fallback.
func (s *Solver) Find(dep DepSpec) (candidate, bool) {
	if s.from != "" {
		if c, ok := s.findIn(s.from, dep); ok {
			return c, true
		}
		if c, ok := s.findGlobal(dep); ok {
			s.fellBack = append(s.fellBack, fmt.Sprintf("%s (%s has no matching build, used %s)", dep.Name, s.from, c.repo))
			return c, true
		}
		return candidate{}, false
	}
	return s.findGlobal(dep)
}

// findIn looks a dependency up inside one repository.
func (s *Solver) findIn(repo string, dep DepSpec) (candidate, bool) {
	m := s.byRepo[repo]
	if m == nil {
		return candidate{}, false
	}
	if c, ok := m[dep.Name]; ok && dep.Satisfies(c.pkg.Ver().String()) {
		return c, true
	}
	for _, c := range s.providers[dep.Name] {
		if c.repo != repo {
			continue
		}
		ver := c.pkg.Version
		for _, pr := range c.pkg.Provides {
			ps := ParseDepSpec(pr)
			if ps.Name == dep.Name && ps.Ver != "" {
				ver = ps.Ver
			}
		}
		if dep.Satisfies(ver) {
			return c, true
		}
	}
	return candidate{}, false
}

// findGlobal is the unpinned lookup.
func (s *Solver) findGlobal(dep DepSpec) (candidate, bool) {
	if c, ok := s.byName[dep.Name]; ok {
		if dep.Satisfies(c.pkg.Ver().String()) {
			return c, true
		}
	}
	for _, c := range s.providers[dep.Name] {
		ver := c.pkg.Version
		for _, pr := range c.pkg.Provides {
			ps := ParseDepSpec(pr)
			if ps.Name == dep.Name && ps.Ver != "" {
				ver = ps.Ver
			}
		}
		if dep.Satisfies(ver) {
			return c, true
		}
	}
	return candidate{}, false
}

// isForeignFormat reports whether a package was built by another distribution
// (deb/rpm/arch/apk/...). Only those are subject to the core-component rule;
// our own .scb packages, including scrab itself, install normally.
func isForeignFormat(p *Package) bool {
	return p.Format != "" && p.Format != "scb"
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (s *Solver) installedSatisfies(dep DepSpec) bool {
	if ip, ok := s.db.Get(dep.Name); ok && dep.Satisfies(ip.Pkg.Ver().String()) {
		return true
	}
	for _, ip := range s.db.All() {
		for _, pr := range ip.Pkg.Provides {
			ps := ParseDepSpec(pr)
			if ps.Name != dep.Name {
				continue
			}
			ver := ps.Ver
			if ver == "" {
				ver = ip.Pkg.Version
			}
			if dep.Satisfies(ver) {
				return true
			}
		}
	}
	return false
}

type PlanEntry struct {
	Pkg    *Package
	Repo   string
	Action string // "install", "upgrade", "downgrade", "reinstall"
	Old    *Package
	Path   string // resolved .scb path, filled in by Preflight
}

type Plan struct {
	Entries  []*PlanEntry
	byName   map[string]*PlanEntry
	explicit map[string]bool
	skipped  []string
	// provided collects dependency names that the distribution supplies itself,
	// so they are neither downloaded nor installed.
	provided []string
}

func newPlan() *Plan {
	return &Plan{byName: map[string]*PlanEntry{}, explicit: map[string]bool{}}
}

func (p *Plan) add(e *PlanEntry) {
	p.Entries = append(p.Entries, e)
	p.byName[e.Pkg.Name] = e
}

func (p *Plan) satisfies(dep DepSpec) bool {
	e, ok := p.byName[dep.Name]
	if !ok {
		return false
	}
	return dep.Satisfies(e.Pkg.Ver().String())
}

// providesSpec reports whether a package already in the plan supplies this
// dependency name through Provides: (awk is satisfied by mawk, debconf by
// debconf-2.0, and so on). Satisfying it only by package name would reject
// every virtual dependency in a foreign repository.
func (p *Plan) providesSpec(dep DepSpec) bool {
	for _, e := range p.Entries {
		for _, pr := range e.Pkg.Provides {
			ps := ParseDepSpec(pr)
			if ps.Name != dep.Name {
				continue
			}
			ver := e.Pkg.Ver().String()
			if ps.Ver != "" {
				ver = ps.Ver
			}
			if dep.Satisfies(ver) {
				return true
			}
		}
	}
	return false
}

// Resolve builds an ordered install plan for the given targets.
func (s *Solver) Resolve(targets []string, force, upgradeMode bool) (*Plan, error) {
	plan := newPlan()
	visiting := map[string]bool{}

	var addPkg func(c candidate) error
	addPkg = func(c candidate) error {
		if _, done := plan.byName[c.pkg.Name]; done {
			return nil
		}
		if visiting[c.pkg.Name] {
			return nil // dependency cycle: break it, the runtime will cope
		}
		visiting[c.pkg.Name] = true
		for _, d := range c.pkg.Depends {
			spec := ParseDepSpec(d)
			if s.installedSatisfies(spec) || plan.satisfies(spec) || plan.providesSpec(spec) {
				continue
			}
			dc, ok := s.Find(spec)
			if !ok {
				return fmt.Errorf("%s: required dependency %q is not available in any repository", c.pkg.Name, d)
			}
			if s.cfg.isProtected(dc.pkg.Name) && isForeignFormat(dc.pkg) && !s.cfg.AllowProtected {
				plan.provided = append(plan.provided, spec.Name)
				continue
			}
			if err := addPkg(dc); err != nil {
				return err
			}
		}
		visiting[c.pkg.Name] = false
		entry := &PlanEntry{Pkg: c.pkg, Repo: c.repo}
		if old, ok := s.db.Get(c.pkg.Name); ok {
			entry.Old = old.Pkg
			switch {
			case old.Pkg.Ver().Compare(c.pkg.Ver()) == 0 && !force:
				plan.skipped = append(plan.skipped, fmt.Sprintf("%s is up to date (%s)", c.pkg.Name, c.pkg.Ver().String()))
				plan.byName[c.pkg.Name] = &PlanEntry{Pkg: old.Pkg, Action: "skip"}
				return nil
			case old.Pkg.Ver().Compare(c.pkg.Ver()) > 0 && !force:
				plan.skipped = append(plan.skipped, fmt.Sprintf("%s: installed %s is newer than repository %s", c.pkg.Name, old.Pkg.Ver().String(), c.pkg.Ver().String()))
				plan.byName[c.pkg.Name] = &PlanEntry{Pkg: old.Pkg, Action: "skip"}
				return nil
			}
			switch cmp := old.Pkg.Ver().Compare(c.pkg.Ver()); {
			case cmp == 0:
				entry.Action = "reinstall"
			case cmp < 0:
				entry.Action = "upgrade"
			default:
				entry.Action = "downgrade"
			}
		} else {
			entry.Action = "install"
		}
		plan.add(entry)
		return nil
	}

	for _, t := range targets {
		spec := ParseDepSpec(t)
		// an already-installed target that is up to date short-circuits
		c, ok := s.Find(spec)
		if !ok {
			if s.installedSatisfies(spec) {
				plan.skipped = append(plan.skipped, fmt.Sprintf("%s is already installed", spec.Name))
				continue
			}
			return nil, fmt.Errorf("target %q not found in any repository", t)
		}
		if s.cfg.isProtected(c.pkg.Name) && isForeignFormat(c.pkg) && !s.cfg.AllowProtected {
			return nil, fmt.Errorf("%s is a core Silicrab component (%s) -- refusing to take it from %q. Override with --allow-protected if you really mean it",
				c.pkg.Name, s.cfg.ProtectedReason(c.pkg.Name), c.repo)
		}
		plan.explicit[c.pkg.Name] = true
		if err := addPkg(c); err != nil {
			return nil, err
		}
	}

	// final check: every dependency of every entry must be satisfied
	for _, e := range plan.Entries {
		for _, d := range e.Pkg.Depends {
			spec := ParseDepSpec(d)
			if plan.satisfies(spec) || plan.providesSpec(spec) || s.installedSatisfies(spec) || containsStr(plan.provided, spec.Name) {
				continue
			}
			return nil, fmt.Errorf("%s: unresolved dependency %q after solving", e.Pkg.Name, d)
		}
	}

	if upgradeMode {
		var filtered []*PlanEntry
		for _, e := range plan.Entries {
			if e.Action == "upgrade" {
				filtered = append(filtered, e)
			} else {
				plan.skipped = append(plan.skipped, fmt.Sprintf("%s is already up to date", e.Pkg.Name))
			}
		}
		plan.Entries = filtered
		plan.byName = map[string]*PlanEntry{}
		for _, e := range filtered {
			plan.byName[e.Pkg.Name] = e
		}
	}
	return plan, nil
}

// ---- download + preflight ----

func (s *Solver) download(p *Package) (string, error) {
	if p.RepoName == "local" && p.LocalFile != "" {
		sum, size, err := hashFile(p.LocalFile)
		if err != nil {
			return "", err
		}
		p.SHA256, p.PackedSize = sum, size
		return p.LocalFile, nil
	}
	if p.Filename == "" {
		p.Filename = fmt.Sprintf("%s-%s-%d.scb", p.Name, p.Version, p.Release)
	}
	dest := filepath.Join(s.cfg.PkgCacheDir(), p.Filename)
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return "", err
	}
	if sum, size, err := hashFile(dest); err == nil {
		if p.SHA256 == "" || sum == p.SHA256 {
			p.PackedSize = size
			return dest, nil
		}
	}
	repo, ok := s.cfg.RepoByName(p.RepoName)
	if !ok {
		return "", fmt.Errorf("repository %q is not configured", p.RepoName)
	}
	baseURL := repo.URL
	if repo.IsDeb() {
		// sync may have followed the architecture to ubuntu-ports; the
		// Filename paths inside the index are relative to that same tree, so
		// the download has to land on the same base or every arm64 deb 404s.
		baseURL = ubuntuPortsBase(baseURL, debArchOf(s.cfg.Arch))
	}
	url := urlJoin(baseURL, p.Filename)
	info("downloading %s from %s", p.Filename, repo.Name)
	if err := fetchTo(url, dest); err != nil {
		return "", err
	}
	sum, size, err := hashFile(dest)
	if err != nil {
		return "", err
	}
	if p.SHA256 != "" && sum != p.SHA256 {
		os.Remove(dest)
		return "", fmt.Errorf("%s: checksum mismatch (index %s, download %s)", p.Filename, p.SHA256, sum)
	}
	p.SHA256 = sum
	p.PackedSize = size
	return dest, nil
}

// isDebFile reports whether a path is still a raw .deb rather than a converted .scb.
// isArchPkgFile reports whether path is an Arch package archive.
func isArchPkgFile(path string) bool {
	p := strings.ToLower(path)
	for _, ext := range []string{".pkg.tar.zst", ".pkg.tar.xz", ".pkg.tar.gz", ".pkg.tar.bz2", ".pkg.tar"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}

func isDebFile(path string) bool {
	p := strings.ToLower(path)
	return strings.HasSuffix(p, ".deb") || strings.HasSuffix(p, ".udeb")
}

// RepoName is recorded on packages by the solver so downloads know where to go.
func (p *Package) repoName() string { return p.RepoName }

// Preflight downloads every package and checks conflicts before touching the
// system. Returns archive headers keyed by package name.
func (s *Solver) Preflight(plan *Plan) (map[string]*SCBHeader, error) {
	headers := map[string]*SCBHeader{}
	for _, e := range plan.Entries {
		e.Pkg.RepoName = e.Repo
		path, err := s.download(e.Pkg)
		if err != nil {
			return nil, err
		}
		// A .deb straight from the archive is converted on the way in; a package
		// that was already imported (local .scb, or a cached convert) is not.
		if e.Pkg.Format == "deb" && isDebFile(path) {
			// a .deb is imported into the native format first, so everything
			// downstream (verification, extraction, db, remove) stays the same
			scb, err := debToSCB(s.cfg, e.Pkg, path)
			if err != nil {
				return nil, err
			}
			path = scb
		}
		if e.Pkg.Format == "arch" && isArchPkgFile(path) {
			// Same story as a .deb: the archive is converted once on the way in,
			// so verification, extraction, the database and removal all keep
			// working on the native format.
			if _, scb, err := ImportPackage(s.cfg, path); err == nil {
				path = scb
			} else {
				return nil, err
			}
		}
		h, err := ReadSCB(path)
		if err != nil {
			return nil, err
		}
		if h.Meta.Name != e.Pkg.Name || h.Meta.Ver().Compare(e.Pkg.Ver()) != 0 {
			return nil, fmt.Errorf("%s: archive metadata (%s) does not match the repository index", path, h.Meta.FullName())
		}
		headers[e.Pkg.Name] = h
		e.Path = path
	}
	// package-level conflicts
	for _, e := range plan.Entries {
		for _, c := range e.Pkg.Conflicts {
			spec := ParseDepSpec(c)
			if other, ok := plan.byName[spec.Name]; ok && other.Pkg.Name != e.Pkg.Name && other.Action != "skip" {
				// a versioned conflict only bites when the other version matches,
				// e.g. Breaks: libgssapi-krb5-2 (<< 1.13) must not block 1.19
				if spec.Ver == "" || spec.Satisfies(other.Pkg.Ver().String()) {
					return nil, fmt.Errorf("%s conflicts with %s (both in this transaction)", e.Pkg.Name, spec.Name)
				}
			}
			if ip, ok := s.db.Get(spec.Name); ok && ip.Pkg.Name != e.Pkg.Name {
				if e.Action == "upgrade" && e.Old != nil && e.Old.Name == ip.Pkg.Name {
					continue
				}
				if spec.Ver != "" && !spec.Satisfies(ip.Pkg.Ver().String()) {
					continue
				}
				return nil, fmt.Errorf("%s conflicts with installed package %s", e.Pkg.Name, spec.Name)
			}
		}
	}
	// file-level conflicts. Paths owned by update-alternatives or dpkg-divert are
	// legitimately shared: /usr/bin/editor is a symlink several packages point at,
	// and a diverted path is *meant* to coexist. Those are exempt; only regular
	// files ('f') outside the exemption list are conflict-checked.
	exempt := s.exemptPaths(headers)
	claims := map[string]string{}
	dirs := map[string]string{}
	for _, e := range plan.Entries {
		for _, f := range headers[e.Pkg.Name].Manifest {
			if f.Type == 'd' {
				dirs[f.Path] = e.Pkg.Name
				continue
			}
			if f.Type != 'f' || exempt[f.Path] {
				continue
			}
			if owner, ok := claims[f.Path]; ok && owner != e.Pkg.Name {
				return nil, fmt.Errorf("file conflict: %s is provided by both %s and %s", f.Path, owner, e.Pkg.Name)
			}
			claims[f.Path] = e.Pkg.Name
			if owner, ok := s.db.Owner(f.Path); ok && owner != e.Pkg.Name {
				if s.mayTakeOverConfig(e.Pkg, owner, f.Path) {
					warn("%s: takes over %s from the base system (%s)", e.Pkg.Name, f.Path, owner)
					continue
				}
				return nil, fmt.Errorf("file conflict: %s is already owned by installed package %s", f.Path, owner)
			}
		}
	}
	// a path cannot be a directory in one package and a regular file in another
	for p, owner := range dirs {
		if other, ok := claims[p]; ok && other != owner {
			return nil, fmt.Errorf("path conflict: %s is a directory in %s but a file in %s", p, owner, other)
		}
		if owner, ok := s.db.Owner(p); ok {
			if fi, err := os.Lstat(s.cfg.Path(p)); err == nil && !fi.IsDir() {
				return nil, fmt.Errorf("path conflict: %s is a regular file owned by %s, package %s needs a directory there", p, owner, dirs[p])
			}
		}
	}
	return headers, nil
}

// mayTakeOverConfig decides whether an imported package may replace a file the
// base system already owns. The one case this exists for: /etc is config data,
// and the libc package built here happens to own a few files there (/etc/rpc,
// /etc/protocols, ...) that Ubuntu also ships. Two distros' copies of a table
// like that cannot coexist, and the imported one is the one the imported
// packages expect, so the import wins -- for /etc only, and only over a native
// package, never over another import. Anything the loader or init needs keeps
// the base system's copy.
func (s *Solver) mayTakeOverConfig(incoming *Package, owner string, path string) bool {
	if !isForeignFormat(incoming) {
		return false
	}
	if !strings.HasPrefix(path, "/etc/") {
		return false
	}
	switch path {
	case "/etc/ld.so.conf", "/etc/ld.so.cache", "/etc/passwd", "/etc/group",
		"/etc/fstab", "/etc/profile", "/etc/inittab":
		return false
	}
	ip, ok := s.db.Get(owner)
	if !ok {
		return false
	}
	return s.isBaseSystem(ip.Pkg)
}

// isBaseSystem reports whether this package is part of what Silicrab builds
// itself -- the C library, the shell, the core utilities -- as opposed to
// something imported from another distribution. Imported packages never give
// up their files to each other through an exemption like this one.
func (s *Solver) isBaseSystem(p *Package) bool {
	if !isForeignFormat(p) {
		return true
	}
	if s.cfg.isProtected(p.Name) {
		return true
	}
	for _, prov := range p.Provides {
		name := ParseDepSpec(prov).Name
		if name != "" && s.cfg.isProtected(name) {
			return true
		}
	}
	return false
}

// markDegraded flips the stored flag so `scrab check` can report the package
// even long after the failing command exited.
func (s *Solver) markDegraded(pkg *Package) {
	warn("%s: post-install hook failed, package is degraded (files kept)", pkg.Name)
	ip, ok := s.db.Get(pkg.Name)
	if !ok {
		return
	}
	ip.Pkg.Degraded = true
	if err := s.db.Put(ip.Pkg, ip.Manifest); err != nil {
		warn("%s: cannot record degraded state: %v", pkg.Name, err)
		return
	}
}

// exemptPaths collects the paths that packages may share: every alternatives
// link declared by the packages in this transaction or already installed, and
// every dpkg-divert record on this root.
func (s *Solver) exemptPaths(headers map[string]*SCBHeader) map[string]bool {
	ex := map[string]bool{}
	add := func(m *Package) {
		for _, a := range m.Alternatives {
			// stored as "prio\tlink\tpath\tgroup"
			parts := strings.Split(a, "\t")
			if len(parts) >= 2 && parts[1] != "" {
				ex[parts[1]] = true
			}
			if len(parts) >= 3 && parts[2] != "" {
				ex[parts[2]] = true
			}
		}
	}
	for _, p := range s.db.All() {
		add(p.Pkg)
	}
	for _, h := range headers {
		add(h.Meta)
	}
	for _, d := range readDiversions(s.cfg) {
		if d[0] != "" {
			ex[d[0]] = true
		}
		if d[1] != "" {
			ex[d[1]] = true
		}
	}
	return ex
}

// ---- install execution ----

type ExecOpts struct {
	Noconfirm bool
	NoScripts bool
}

func (s *Solver) Execute(plan *Plan, headers map[string]*SCBHeader, opts ExecOpts) error {
	if len(plan.Entries) == 0 {
		return nil
	}
	var degraded []string
	for _, e := range plan.Entries {
		h := headers[e.Pkg.Name]
		path := e.Path
		if path == "" {
			path = filepath.Join(s.cfg.PkgCacheDir(), e.Pkg.Filename)
		}
		pkg := h.Meta
		pkg.Reason = "dependency"
		if plan.explicit[pkg.Name] {
			pkg.Reason = "explicit"
		}
		if s.cfg.AsDeps {
			pkg.Reason = "dependency"
		}
		if e.Action == "upgrade" && e.Old != nil && e.Old.Reason != "" {
			pkg.Reason = e.Old.Reason
		}
		pkg.InstallDate = time.Now().UTC().Format(time.RFC3339)
		pkg.Scripts = scriptNames(h.Scripts)

		hookPre, hookPost := "pre_install", "post_install"
		switch e.Action {
		case "upgrade", "downgrade":
			hookPre, hookPost = "pre_upgrade", "post_upgrade"
			info("%s %s %s -> %s", e.Action+"ing", pkg.Name, e.Old.Ver().String(), pkg.Ver().String())
		case "reinstall":
			info("reinstalling %s %s", pkg.Name, pkg.Ver().String())
		default:
			info("installing %s %s", pkg.Name, pkg.Ver().String())
		}

		if err := saveHooks(s.cfg, pkg.Name, h.Scripts); err != nil {
			return err
		}
		ranPre, err := runForeignScripts(s.cfg, pkg.Name, hookPre)
		if err != nil {
			return err
		}
		if !ranPre {
			if err := runHook(s.cfg, pkg.Name, hookPre); err != nil {
				// For a foreign package this is a *translated* hook (the real
				// scriptlet could not run). Translation is a best-effort stand-in,
				// so a failure warns instead of aborting the transaction.
				if isForeignFormat(pkg) {
					warn("%s: translated %s hook failed: %v", pkg.Name, hookPre, err)
				} else {
					return err
				}
			}
		}
		tx := NewTx(s.cfg.Root)
		if _, err := ExtractSCB(path, s.cfg.Path("/"), tx, h.Manifest); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", pkg.Name, err)
		}
		// during an upgrade, drop files the old version owned but the new one does not
		if e.Old != nil {
			if old, ok := s.db.Get(pkg.Name); ok {
				removeStale(s.cfg, old.Manifest, h.Manifest)
			}
		}
		if err := s.db.Put(pkg, h.Manifest); err != nil {
			tx.Rollback()
			return err
		}
		tx.Commit()
		// Publish this package's libraries before its postinst runs: scriptlets
		// call their own binaries (fc-cache, update-desktop-database, gtk-update-
		// icon-cache) and those need the loader to see what was just unpacked.
		if n, err := linkForeignLibs(s.cfg); err == nil && n > 0 && s.cfg.Verbose {
			info("%s: published %d libraries for the loader", pkg.Name, n)
		}
		if len(pkg.Alternatives) > 0 {
			if err := registerAlternatives(s.cfg, pkg); err != nil {
				return err
			}
		}
		// Post-install failure does NOT roll back: files stay, the package is
		// marked degraded (dpkg calls this half-configured) and `scrab check`
		// reports it. Rolling back here would delete files the script already
		// registered elsewhere, which is worse than a degraded install.
		noteMissingLibc(s.cfg, pkg.Name, h.Manifest)
		ranPost, err := runForeignScripts(s.cfg, pkg.Name, hookPost)
		if err != nil {
			s.markDegraded(pkg)
			degraded = append(degraded, fmt.Sprintf("%s: %v", pkg.Name, err))
			continue
		}
		if !ranPost {
			if err := runHook(s.cfg, pkg.Name, hookPost); err != nil {
				if isForeignFormat(pkg) {
					warn("%s: translated %s hook failed: %v", pkg.Name, hookPost, err)
				} else {
					s.markDegraded(pkg)
					degraded = append(degraded, fmt.Sprintf("%s: %v", pkg.Name, err))
					continue
				}
			}
		}
	}
	if len(degraded) > 0 {
		return fmt.Errorf("post-install failed, files kept, package marked degraded: %s (run: scrab check)",
			strings.Join(degraded, "; "))
	}
	return nil
}

// registerAlternatives applies the alternatives an imported package carries.
func registerAlternatives(cfg *Config, p *Package) error {
	var alts []altEntry
	for _, line := range p.Alternatives {
		parts := strings.Split(line, "\t")
		if len(parts) < 4 {
			continue
		}
		prio, _ := strconv.Atoi(parts[0])
		alts = append(alts, altEntry{Prio: prio, Link: parts[1], Path: parts[2], Name: parts[3], Pkg: p.Name})
	}
	return storeAlternatives(cfg, p.Name, alts)
}

// noteMissingLibc says out loud what exec will say anyway: a foreign binary
// whose ELF interpreter is not in this rootfs cannot run. 0.1 ships no libc at
// all, so a Debian package installed here is storage, not a working program.
func noteMissingLibc(cfg *Config, name string, m Manifest) {
	if len(m) == 0 {
		return
	}
	seen := map[string]bool{}
	for _, ent := range m {
		if ent.Type != 'f' || ent.Mode&0111 == 0 {
			continue
		}
		f, err := elfInterp(cfg.Path(ent.Path))
		if err != nil || f == "" || seen[f] {
			continue
		}
		seen[f] = true
		if _, err := os.Stat(cfg.Path(f)); err != nil {
			warn("%s: needs %s, which this rootfs does not have yet (0.1 ships no libc, so foreign glibc binaries cannot run)", name, f)
		}
	}
}

func removeStale(cfg *Config, oldM, newM Manifest) {
	keep := map[string]bool{}
	for _, e := range newM {
		keep[e.Path] = true
	}
	for _, e := range oldM {
		if keep[e.Path] {
			continue
		}
		path := cfg.Path(e.Path)
		if err := os.Remove(path); err == nil {
			pruneEmptyDirs(cfg, filepath.Dir(path))
		}
	}
}

func pruneEmptyDirs(cfg *Config, dir string) {
	root := filepath.Clean(cfg.Path("/"))
	for {
		dir = filepath.Clean(dir)
		if dir == root || !strings.HasPrefix(dir, root) {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// ---- removal ----

type RemoveOpts struct {
	Cascade   bool
	NoSave    bool
	Purge     bool
	Noconfirm bool
}

func Remove(cfg *Config, db *LocalDB, names []string, opts RemoveOpts) error {
	// expand cascade: every installed package that depends on a removed one
	targets := map[string]bool{}
	var expand func(n string)
	expand = func(n string) {
		if targets[n] {
			return
		}
		targets[n] = true
		for _, dep := range db.WhoUses(n) {
			expand(dep)
		}
	}
	for _, n := range names {
		if _, ok := db.Get(n); !ok {
			return fmt.Errorf("package %q is not installed", n)
		}
		if !opts.Cascade {
			users := db.WhoUses(n)
			if len(users) > 0 {
				return fmt.Errorf("%s is required by: %s (use --cascade to remove them too)",
					n, strings.Join(users, ", "))
			}
		}
	}
	for _, n := range names {
		if opts.Cascade {
			expand(n)
		} else {
			targets[n] = true
		}
	}
	list := make([]string, 0, len(targets))
	for n := range targets {
		list = append(list, n)
	}
	sort.Strings(list)

	// dependents must go first
	var order []string
	seen := map[string]bool{}
	var walk func(n string)
	walk = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, u := range db.WhoUses(n) {
			if targets[u] {
				walk(u)
			}
		}
		order = append(order, n)
	}
	for _, n := range list {
		walk(n)
	}

	total := int64(0)
	for _, n := range order {
		ip, _ := db.Get(n)
		total += ip.Pkg.Size
	}
	info("removing %d package(s), %s of files", len(order), humanSize(total))

	for _, n := range order {
		ip, ok := db.Get(n)
		if !ok {
			continue
		}
		ranPre, err := runForeignScripts(cfg, n, "pre_remove")
		if err != nil {
			return err
		}
		if !ranPre {
			if err := runHook(cfg, n, "pre_remove"); err != nil {
				return err
			}
		}
		saved := 0
		for _, e := range ip.Manifest {
			if e.Type == 'd' {
				continue
			}
			path := cfg.Path(e.Path)
			fi, err := os.Lstat(path)
			if err != nil {
				continue
			}
			if e.Type == 'l' && fi.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(path)
			} else if fi.Mode().IsRegular() {
				sum, _, herr := hashFile(path)
				modified := herr != nil || (e.SHA256 != "" && e.SHA256 != "-" && sum != e.SHA256)
				if modified && !opts.Purge {
					if !opts.NoSave {
						_ = os.Rename(path, path+".scbsave")
						saved++
					}
				} else {
					_ = os.Remove(path)
				}
			}
			pruneEmptyDirs(cfg, filepath.Dir(path))
		}
		if saved > 0 {
			warn("%s: %d modified file(s) kept as *.scbsave", n, saved)
		}
		if err := dropAlternatives(cfg, n); err != nil {
			return err
		}
		if err := db.Delete(n); err != nil {
			return err
		}
		ranPost, err := runForeignScripts(cfg, n, "post_remove")
		if err != nil {
			return err
		}
		if !ranPost {
			if err := runHook(cfg, n, "post_remove"); err != nil {
				return err
			}
		}
		info("removed %s", n)
		if err := runHook(cfg, n, "post_remove"); err != nil {
			return err
		}
	}
	return nil
}
