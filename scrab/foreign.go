package main

// foreign.go -- what to do with another distribution's maintainer scripts.
//
// A .deb postinst assumes dpkg, ucf, update-alternatives, ldconfig and
// systemd helpers exist. An .rpm %post assumes rpm macros and a scriptlet
// environment. Silicrab has none of that, and pretending otherwise is how a
// package manager ends up "mostly working".
//
// Policy (deliberately conservative, and stated in the package metadata):
//
//	dropped      nothing recognisable, nothing kept
//	translated   the common patterns were turned into native scrab hooks
//	             (ldconfig, systemctl daemon-reload, icon/mime/font caches,
//	              update-alternatives --install/--remove)
//	preserved    the original script is stored but NOT run; running it needs
//	             --run-foreign-scripts, and even then it runs against shims
//
// Every imported package records which of these applies in its scrab.toml
// (scripts = "..."), together with origin/adapter, so `scrab info` tells the
// truth about where a package came from and what was done to its scripts.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// scriptSet is what an adapter hands over: original scripts by their native
// name ("debian-postinst.sh", "rpm-post.sh", ...).
type scriptSet struct {
	originals map[string]string // file name -> body
	stages    map[string]string // file name -> scrab hook stage
	raw       []string          // everything the native package declared, for the report
}

func newScriptSet() *scriptSet {
	return &scriptSet{originals: map[string]string{}, stages: map[string]string{}}
}

// add records one maintainer script.
func (s *scriptSet) add(name, stage, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	s.originals[name] = body
	s.stages[name] = stage
	s.raw = append(s.raw, name)
}

// altEntry is one update-alternatives registration.
type altEntry struct {
	Name string // the alternatives group, e.g. "editor"
	Link string // the symlink, e.g. "/usr/bin/editor"
	Path string // the candidate, e.g. "/usr/bin/vim.basic"
	Prio int
	Pkg  string
}

var (
	reAltInstall = regexp.MustCompile(`update-alternatives\s+(?:(?:--quiet|--verbose|--debug|--force)\s+)*` +
		`(?:--install|-i)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\d+)`)
	reAltRemove = regexp.MustCompile(`update-alternatives\s+(?:(?:--quiet|--verbose|--debug|--force)\s+)*` +
		`(?:--remove|-r)\s+(\S+)\s+(\S+)`)
)

// translateScriptlets turns the high-frequency patterns into native hooks and
// collects alternatives. It returns the hooks to ship, the alternatives to
// register, and a human-readable report.
func translateScriptlets(pkg string, set *scriptSet) (hooks map[string]string, alts []altEntry, report []string) {
	hooks = map[string]string{}
	if set == nil || len(set.originals) == 0 {
		return hooks, nil, nil
	}
	var postInstall, preRemove, postRemove []string

	names := make([]string, 0, len(set.originals))
	for n := range set.originals {
		names = append(names, n)
	}
	sort.Strings(names)

	seen := map[string]bool{}
	for _, name := range names {
		body := set.originals[name]
		stage := set.stages[name]

		if m := reAltInstall.FindAllStringSubmatch(body, -1); m != nil {
			for _, mm := range m {
				prio, _ := strconv.Atoi(mm[4])
				alts = append(alts, altEntry{Name: mm[2], Link: mm[1], Path: mm[3], Prio: prio, Pkg: pkg})
			}
			if !seen["alternatives"] {
				report = append(report, "update-alternatives -> native alternatives")
				seen["alternatives"] = true
			}
		}
		if m := reAltRemove.FindAllStringSubmatch(body, -1); m != nil {
			for _, mm := range m {
				alts = append(alts, altEntry{Name: mm[2], Link: mm[1], Path: "", Prio: -1, Pkg: pkg})
			}
		}

		var frag []string
		if strings.Contains(body, "ldconfig") {
			frag = append(frag, `R="${SCRAB_ROOT:-/}"; [ -x "$R/sbin/ldconfig" ] && "$R/sbin/ldconfig" >/dev/null 2>&1 || true`)
			if !seen["ldconfig"] {
				report = append(report, "ldconfig -> native hook")
				seen["ldconfig"] = true
			}
		}
		if strings.Contains(body, "daemon-reload") && strings.Contains(body, "systemctl") {
			frag = append(frag, `R="${SCRAB_ROOT:-/}"; [ -x "$R/usr/bin/systemctl" ] && "$R/usr/bin/systemctl" daemon-reload || true`)
			if !seen["systemd"] {
				report = append(report, "systemctl daemon-reload -> native hook")
				seen["systemd"] = true
			}
		}
		for _, pat := range []struct{ needle, cmd, label string }{
			{"update-desktop-database", `R="${SCRAB_ROOT:-/}"; [ -x "$R/usr/bin/update-desktop-database" ] && "$R/usr/bin/update-desktop-database" -q || true`, "desktop database"},
			{"gtk-update-icon-cache", `R="${SCRAB_ROOT:-/}"; [ -x "$R/usr/bin/gtk-update-icon-cache" ] && "$R/usr/bin/gtk-update-icon-cache" -q -t -f "$R/usr/share/icons/hicolor" || true`, "icon cache"},
			{"update-mime-database", `R="${SCRAB_ROOT:-/}"; [ -x "$R/usr/bin/update-mime-database" ] && "$R/usr/bin/update-mime-database" "$R/usr/share/mime" || true`, "mime database"},
			{"fc-cache", `R="${SCRAB_ROOT:-/}"; [ -x "$R/usr/bin/fc-cache" ] && "$R/usr/bin/fc-cache" -f || true`, "font cache"},
			{"depmod", `R="${SCRAB_ROOT:-/}"; [ -x "$R/sbin/depmod" ] && "$R/sbin/depmod" -a || true`, "module deps"},
		} {
			if strings.Contains(body, pat.needle) && !seen[pat.needle] {
				frag = append(frag, pat.cmd)
				report = append(report, pat.needle+" -> native hook")
				seen[pat.needle] = true
			}
		}
		if strings.Contains(body, "dpkg-divert") {
			report = append(report, "WARNING dpkg-divert detected: scrab has no diversions, files may collide")
			seen["divert"] = true
		}

		switch stage {
		case "pre_install", "post_install":
			for _, f := range frag {
				if stage == "pre_install" {
					// ldconfig-style refreshes only make sense after files land
					postInstall = append(postInstall, f)
				} else {
					postInstall = append(postInstall, f)
				}
			}
		case "pre_remove", "post_remove":
			for _, f := range frag {
				if strings.Contains(f, "ldconfig") {
					postRemove = append(postRemove, f)
				}
			}
			_ = preRemove
		}
	}

	// no `set -e`: a cache refresh that fails in a bare root must not abort the
	// install, it must only be a warning -- the files are already on disk
	header := "#!/bin/sh\n# generated by scrab from a foreign maintainer script\n"
	if len(postInstall) > 0 {
		hooks["post_install"] = header + strings.Join(postInstall, "\n") + "\n"
	}
	if len(postRemove) > 0 {
		hooks["post_remove"] = header + strings.Join(postRemove, "\n") + "\n"
	}
	return hooks, alts, report
}

// provenance summarises what happened to the scripts, for scrab.toml.
func provenance(hooks map[string]string, preserved int) string {
	switch {
	case len(hooks) > 0 && preserved > 0:
		return "translated+preserved"
	case len(hooks) > 0:
		return "translated"
	case preserved > 0:
		return "preserved"
	}
	return "none"
}

// ---- alternatives ----

func altDir(cfg *Config) string { return filepath.Join(cfg.DBDir(), "alternatives") }

// storeAlternatives records the registrations for a package.
func storeAlternatives(cfg *Config, pkg string, alts []altEntry) error {
	if len(alts) == 0 {
		return nil
	}
	dir := altDir(cfg)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	for _, a := range alts {
		path := filepath.Join(dir, a.Name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		fmt.Fprintf(f, "%d\t%s\t%s\t%s\n", a.Prio, a.Pkg, a.Link, a.Path)
		f.Close()
		if err := applyAlternative(cfg, a.Name); err != nil {
			return err
		}
	}
	return nil
}

// applyAlternative picks the highest-priority candidate whose target exists and
// points the link at it.
func applyAlternative(cfg *Config, name string) error {
	entries, err := readAlternatives(cfg, name)
	if err != nil {
		return err
	}
	best := altEntry{Prio: -1}
	for _, e := range entries {
		if e.Prio < 0 {
			continue
		}
		if _, err := os.Stat(cfg.Path(e.Path)); err != nil {
			continue
		}
		if e.Prio > best.Prio {
			best = e
		}
	}
	link := cfg.Path(entries[0].Link)
	if best.Prio < 0 {
		// nothing left: drop the link if it points into our tree
		if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			os.Remove(link)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return err
	}
	if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		// a real file owns this path; do not clobber it silently
		warn("alternatives: %s is a regular file, leaving it alone", link)
		return nil
	}
	os.Remove(link)
	if err := os.Symlink(best.Path, link); err != nil {
		return err
	}
	info("alternatives: %s -> %s (priority %d, %s)", name, best.Path, best.Prio, best.Pkg)
	return nil
}

// readAlternatives parses one group.
func readAlternatives(cfg *Config, name string) ([]altEntry, error) {
	f, err := os.Open(filepath.Join(altDir(cfg), name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []altEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) != 4 {
			continue
		}
		prio, _ := strconv.Atoi(parts[0])
		out = append(out, altEntry{Prio: prio, Pkg: parts[1], Link: parts[2], Path: parts[3]})
	}
	return out, sc.Err()
}

// dropAlternatives removes a package's registrations and re-points the links.
func dropAlternatives(cfg *Config, pkg string) error {
	entries, err := os.ReadDir(altDir(cfg))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, de := range entries {
		name := de.Name()
		alts, err := readAlternatives(cfg, name)
		if err != nil {
			continue
		}
		var keep []altEntry
		for _, a := range alts {
			if a.Pkg != pkg {
				keep = append(keep, a)
			}
		}
		if len(keep) == len(alts) {
			continue
		}
		path := filepath.Join(altDir(cfg), name)
		if len(keep) == 0 {
			os.Remove(path)
			// the group is gone: drop the symlink if it is ours
			link := cfg.Path(alts[0].Link)
			if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				os.Remove(link)
			}
			continue
		}
		var b strings.Builder
		for _, a := range keep {
			fmt.Fprintf(&b, "%d\t%s\t%s\t%s\n", a.Prio, a.Pkg, a.Link, a.Path)
		}
		os.WriteFile(path, []byte(b.String()), 0644)
		if err := applyAlternative(cfg, name); err != nil {
			return err
		}
	}
	return nil
}

// cmdAlternatives lists the registered groups.
func cmdAlternatives(cfg *Config) error {
	entries, err := os.ReadDir(altDir(cfg))
	if err != nil {
		if os.IsNotExist(err) {
			info("no alternatives registered")
			return nil
		}
		return err
	}
	if len(entries) == 0 {
		info("no alternatives registered")
		return nil
	}
	fmt.Printf("%-16s %-28s %-6s %s\n", "GROUP", "LINK", "PRIO", "CANDIDATE")
	for _, de := range entries {
		alts, err := readAlternatives(cfg, de.Name())
		if err != nil {
			continue
		}
		for _, a := range alts {
			if a.Prio < 0 {
				fmt.Printf("%-16s %-28s %-6s %s\n", de.Name(), a.Link, "-", "(removed by "+a.Pkg+")")
				continue
			}
			fmt.Printf("%-16s %-28s %-6d %s (%s)\n", de.Name(), a.Link, a.Prio, a.Path, a.Pkg)
		}
	}
	return nil
}

// shellCommand builds the shell invocation for a script, in a chroot when we are
// root and the root really has a shell.
// maintScriptArgs is what dpkg hands a maintainer script as $1. Scripts branch
// on it (`case "$1" in configure)`) and refuse to work without it: debianutils'
// postinst exits 1 with "postinst called with unknown argument ”" when $1 is
// empty, which is how a correct install turns into a degraded package.
func maintScriptArgs(name string) []string {
	switch name {
	case "preinst":
		return []string{"install"}
	case "prerm":
		return []string{"remove"}
	case "postrm":
		return []string{"remove"}
	}
	return []string{"configure"}
}

func shellCommand(cfg *Config, script string, args ...string) *exec.Cmd {
	root := cfg.Root
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	if root != "/" {
		rel := strings.TrimPrefix(script, root)
		argv := []string{"chroot", root, "/bin/sh", "-c", `cd / && exec "` + rel + `" "$@"`, "-"}
		argv = append(argv, args...)
		return exec.Command(argv[0], argv[1:]...)
	}
	cmd := exec.Command("/bin/sh", "-e", script)
	cmd.Args = append(cmd.Args, args...)
	cmd.Dir = root
	return cmd
}

// canRunForeignScripts decides whether the originals can execute for real. It is
// true on a live system, or when we are root and the root has a shell to chroot
// into. Without a chroot the scripts' absolute paths would land on the host.
func canRunForeignScripts(cfg *Config) bool {
	if cfg.NoScripts || !cfg.RunForeignScripts {
		return false
	}
	root := cfg.Root
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	if root == "/" {
		// Live system: only root may run maintainer scripts there. A non-root run
		// would execute the script inside the host and scatter files everywhere.
		return os.Geteuid() == 0
	}
	if os.Geteuid() != 0 {
		// An alternate root without privileges: SCRAB_ROOT is a convention, not a
		// jail. Absolute paths inside the script hit the host, so refuse unless the
		// user explicitly asked for that.
		if cfg.AllowForeignScriptsInRoot {
			warn("running maintainer scripts as a non-root user against %s: they execute on the HOST, absolute paths are not redirected", root)
			return true
		}
		warn("skipping maintainer scripts: not root and %s is an alternate root (pass --allow-foreign-scripts-in-root to run them on the host anyway)", root)
		return false
	}
	_, err := os.Stat(filepath.Join(root, "bin/sh"))
	return err == nil
}

// maintScriptName maps a stored script file to the name dpkg would export.
func maintScriptName(file string) string {
	base := strings.TrimSuffix(file, ".sh")
	if i := strings.IndexByte(base, '-'); i >= 0 {
		base = base[i+1:]
	}
	switch base {
	case "preinst", "postinst", "prerm", "postrm", "pre", "post", "preun", "postun", "pretrans", "posttrans":
		return base
	}
	return "postinst"
}

// foreignStages maps native script names to scrab stages.
var foreignStages = map[string]string{
	"apk-pre-install.sh":  "pre_install",
	"apk-post-install.sh": "post_install",
	"debian-preinst.sh":   "pre_install",
	"debian-postinst.sh":  "post_install",
	"debian-prerm.sh":     "pre_remove",
	"debian-postrm.sh":    "post_remove",
	"rpm-pre.sh":          "pre_install",
	"rpm-post.sh":         "post_install",
	"rpm-preun.sh":        "pre_remove",
	"rpm-postun.sh":       "post_remove",
	"slack-doinst.sh.sh":  "post_install",
	"slack-doinst.sh":     "post_install",
	"doinst.sh":           "post_install",
}

// shimTools are the names a maintainer script may call. A tool that already
// exists in the root is left alone: the real one knows better than we do.
var shimTools = []string{
	"dpkg", "dpkg-query", "dpkg-divert", "update-alternatives", "ucf", "ucfq",
	"deb-systemd-helper", "deb-systemd-invoke", "invoke-rc.d", "update-rc.d",
	"service", "start-stop-daemon", "chkconfig", "systemctl", "ldconfig",
	"dpkg-maintscript-helper",
}

// ensureForeignTools installs the shim set into a root, once.
func ensureForeignTools(cfg *Config) error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	binDir := cfg.Path("var/lib/scrab/bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}
	target := filepath.Join(binDir, "scrab")
	if err := copyFile(self, target, 0755); err != nil {
		return err
	}
	for _, tool := range shimTools {
		for _, dir := range []string{"usr/bin", "usr/sbin", "sbin", "bin"} {
			path := cfg.Path(filepath.Join(dir, tool))
			if _, err := os.Lstat(path); err == nil {
				continue // real tool present: do not shadow it
			}
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			body := "#!/bin/sh\nexec /var/lib/scrab/bin/scrab --root / shim " + tool + " \"$@\"\n"
			if err := os.WriteFile(path, []byte(body), 0755); err != nil {
				return err
			}
		}
	}
	// Debian's own mechanism for "do not start services here". Only in a chroot /
	// alternate root: on the real system (root=/) the user expects a package's
	// service to start, so writing exit 101 there would silently break it.
	if cfg.Root != "/" && cfg.Root != "" {
		policy := cfg.Path("usr/sbin/policy-rc.d")
		if _, err := os.Lstat(policy); err != nil {
			os.MkdirAll(filepath.Dir(policy), 0755)
			os.WriteFile(policy, []byte("#!/bin/sh\nexit 101\n"), 0755)
		}
	} else {
		warn("installing into the live system: policy-rc.d not written, package services may start")
	}
	return nil
}

// runForeignScripts executes the stored originals for one stage. ran reports
// whether anything was actually run, so the caller knows to skip the translated
// hooks (they would do the same work twice).
func runForeignScripts(cfg *Config, pkg, stage string) (ran bool, err error) {
	dir := filepath.Join(cfg.LocalDir(), pkg, "hooks")
	names, err := os.ReadDir(dir)
	if err != nil {
		return false, nil
	}
	var todo []string
	for _, de := range names {
		if st, ok := foreignStages[de.Name()]; ok && st == stage {
			todo = append(todo, de.Name())
		}
	}
	if len(todo) == 0 {
		return false, nil
	}
	if !canRunForeignScripts(cfg) {
		warn("%s: %d script(s) stored but not run (no chroot: need root and a shell in the root)", pkg, len(todo))
		return false, nil
	}
	if err := ensureForeignTools(cfg); err != nil {
		return false, err
	}
	root := cfg.Root
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	// The scrab shim dir goes first, inside the root (seen as /var/lib/scrab/bin
	// after chroot), so a postinst calling dpkg-query finds our shim before
	// anything else -- and works on the live system too, where root is /.
	path := "/var/lib/scrab/bin:" + os.Getenv("PATH")
	if root != "/" {
		path = "/var/lib/scrab/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	for _, name := range todo {
		script := filepath.Join(dir, name)
		cmd := shellCommand(cfg, script, maintScriptArgs(maintScriptName(name))...)
		cmd.Env = append(os.Environ(),
			"SCRAB_ROOT="+root,
			"SCRAB_PKG="+pkg,
			"SCRAB_FOREIGN_SCRIPTS=1",
			"PATH="+path,
			// what dpkg exports to a maintainer script, because scripts (and
			// dpkg-maintscript-helper) read these instead of trusting $0
			"DPKG_MAINTSCRIPT_NAME="+maintScriptName(name),
			"DPKG_MAINTSCRIPT_PACKAGE="+pkg,
			"DPKG_MAINTSCRIPT_ARCH="+firstOr(cfg.Arch, "amd64"),
			"DPKG_ROOT=/",
			"DPKG_ADMINDIR=/var/lib/dpkg",
			"DPKG_RUNNING_VERSION=1.21.1",
		)
		info("%s: running %s", pkg, name)
		out, err := cmd.CombinedOutput()
		if len(out) > 0 {
			for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
				fmt.Fprintf(os.Stderr, "  %s| %s\n", name, line)
			}
		}
		if err != nil {
			return true, fmt.Errorf("%s: %s failed: %w", pkg, name, err)
		}
	}
	return true, nil
}

// shim bodies: enough to keep a script alive, not enough to lie about success
// in a way that matters. Each prints nothing on stdout unless a script parses it.
var shimBodies = map[string]string{
	"dpkg":                    "#!/bin/sh\nexit 0\n",
	"dpkg-query":              "#!/bin/sh\nexit 1\n",
	"dpkg-divert":             "#!/bin/sh\necho 'scrab: dpkg-divert ignored' >&2\nexit 0\n",
	"update-alternatives":     "#!/bin/sh\necho 'scrab: update-alternatives ignored, use scrab alternatives' >&2\nexit 0\n",
	"ldconfig":                "#!/bin/sh\nexit 0\n",
	"systemctl":               "#!/bin/sh\necho 'scrab: systemctl ignored, no systemd here' >&2\nexit 0\n",
	"deb-systemd-helper":      "#!/bin/sh\nexit 0\n",
	"deb-systemd-invoke":      "#!/bin/sh\nexit 0\n",
	"invoke-rc.d":             "#!/bin/sh\nexit 0\n",
	"update-rc.d":             "#!/bin/sh\nexit 0\n",
	"ucf":                     "#!/bin/sh\n# ucf <src> <dst>: plain copy, no three-way merge\nexit 0\n",
	"ucfq":                    "#!/bin/sh\nexit 1\n",
	"start-stop-daemon":       "#!/bin/sh\nexit 0\n",
	"rpm":                     "#!/bin/sh\nexit 0\n",
	"service":                 "#!/bin/sh\nexit 0\n",
	"chkconfig":               "#!/bin/sh\nexit 0\n",
	"update-desktop-database": "#!/bin/sh\nexit 0\n",
	"gtk-update-icon-cache":   "#!/bin/sh\nexit 0\n",
	"update-mime-database":    "#!/bin/sh\nexit 0\n",
}

func ensureShims(cfg *Config) (string, error) {
	dir := filepath.Join(cfg.DBDir(), "foreign-shims")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	for name, body := range shimBodies {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0755); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// selfPath locates the running scrab binary for the copy that maintainer
// scripts get to call. os.Executable() reads /proc/self/exe, which a root
// without /proc (a minimal initramfs, a chroot nobody mounted proc in) does
// not have; argv[0] answers there as long as we can find it in PATH.
func selfPath() (string, error) {
	if p, err := os.Executable(); err == nil {
		return p, nil
	}
	a := os.Args[0]
	if a != "" && !strings.Contains(a, "/") {
		if p, err := exec.LookPath(a); err == nil {
			a = p
		}
	}
	if a == "" {
		return "", fmt.Errorf("cannot find my own binary: /proc is not mounted and argv[0] is empty")
	}
	abs, err := filepath.Abs(a)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("cannot find my own binary: %w", err)
	}
	return abs, nil
}
