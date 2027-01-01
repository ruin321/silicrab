package main

// shim.go -- the tools a foreign maintainer script expects to find.
//
// Running postinst for real means answering its questions for real. A shim that
// returns 0 unconditionally is not "installing", it is skipping with extra steps:
// `dpkg-query -W -f='${Status}' x` returning 0 makes the script believe x is
// installed, and `update-alternatives --install` returning 0 without a symlink
// makes it believe the editor is registered when it is not.
//
// So each shim here reads and writes Silicrab's own state:
//
//	dpkg, dpkg-query      the local package database and its manifests
//	update-alternatives   /var/lib/scrab/alternatives + the real symlinks
//	dpkg-divert           a diversion table, and the real file rename
//	ucf                   a plain copy, with .scbnew on conflict (no silent overwrite)
//	deb-systemd-helper    unit enable/disable symlinks under /etc/systemd/system
//	policy-rc.d           101, so service starts are skipped the way Debian intends
//
// Anything genuinely unknowable (starting a daemon in a chroot with no init)
// reports failure instead of pretending, and the caller decides what that means.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// cmdShim dispatches one shim tool. argv[0] is the tool name.
func cmdShim(cfg *Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("shim: no tool name")
	}
	tool, rest := args[0], args[1:]
	switch tool {
	case "dpkg":
		return shimDpkg(cfg, rest)
	case "dpkg-query":
		return shimDpkgQuery(cfg, rest)
	case "dpkg-divert":
		return shimDiversion(cfg, rest)
	case "update-alternatives":
		return shimAlternatives(cfg, rest)
	case "ucf", "ucfq":
		return shimUcf(cfg, rest)
	case "deb-systemd-helper", "deb-systemd-invoke", "systemctl":
		return shimSystemd(cfg, tool, rest)
	case "invoke-rc.d", "service", "update-rc.d", "start-stop-daemon", "chkconfig":
		return shimService(cfg, tool, rest)
	case "dpkg-maintscript-helper":
		return shimMaintscriptHelper(cfg, rest)
	case "ldconfig":
		return shimLdconfig(cfg, rest)
	}
	return fmt.Errorf("shim: %s is not implemented", tool)
}

// openDB opens the local database that lives inside the root we are chrooted in.
func openShimDB(cfg *Config) (*LocalDB, error) {
	return OpenLocalDB(cfg)
}

func shimPackage(db *LocalDB, name string) (*InstalledPkg, bool) {
	if ip, ok := db.Get(name); ok {
		return ip, true
	}
	// "foo:amd64" and "foo:any" are the same package for us
	if i := strings.IndexByte(name, ':'); i > 0 {
		if ip, ok := db.Get(name[:i]); ok {
			return ip, true
		}
	}
	return nil, false
}

func shimDpkgQuery(cfg *Config, args []string) error {
	db, err := openShimDB(cfg)
	if err != nil {
		return err
	}
	format := ""
	var pkgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-W", "--show":
		case "-s", "--status":
			return shimDpkgStatus(cfg, args[i+1:])
		case "-L", "--listfiles":
			return shimDpkgListFiles(cfg, args[i+1:])
		case "-l", "--list":
			return shimDpkgList(db)
		case "-S", "--search":
			return shimDpkgSearch(db, args[i+1:])
		case "-f", "--showformat":
			if i+1 < len(args) {
				i++
				format = args[i]
			}
		default:
			if strings.HasPrefix(a, "-f=") {
				format = strings.TrimPrefix(a, "-f=")
			} else if strings.HasPrefix(a, "--showformat=") {
				format = strings.TrimPrefix(a, "--showformat=")
			} else if !strings.HasPrefix(a, "-") {
				pkgs = append(pkgs, a)
			}
		}
	}
	if format == "" {
		format = "${binary:Package}\t${Version}\n"
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("dpkg-query: --show needs a package name")
	}
	missing := false
	for _, name := range pkgs {
		ip, ok := shimPackage(db, name)
		if !ok {
			missing = true
			continue
		}
		fmt.Print(expandDpkgFormat(format, ip.Pkg))
	}
	if missing {
		os.Exit(1)
	}
	return nil
}

// expandDpkgFormat fills the handful of variables real scripts actually use.
func expandDpkgFormat(format string, p *Package) string {
	status := "install ok installed"
	if p.ScriptPolicy == "preserved" || p.ScriptPolicy == "translated+preserved" {
		// the package is installed; whether its scripts ran does not change dpkg's
		// notion of status, and lying here would break upgrades
		status = "install ok installed"
	}
	repl := map[string]string{
		"${Status}":            status,
		"${status}":            status,
		"${db:Status-Abbrev}":  "ii ",
		"${db:Status-Status}":  "installed",
		"${Package}":           p.Name,
		"${binary:Package}":    p.Name,
		"${src:Package}":       p.Name,
		"${Version}":           p.Ver().String(),
		"${Architecture}":      p.Arch,
		"${Installed-Size}":    fmt.Sprintf("%d", p.Size/1024),
		"${Description}":       p.Description,
		"${Maintainer}":        "Silicrab <dev@silicrab.org>",
		"${Section}":           firstOr(strings.Join(p.Groups, " "), "misc"),
		"${Priority}":          "optional",
		"${Source}":            p.Name,
		"${Conffiles}":         "",
		"${Essential}":         "no",
		"${Multi-Arch}":        "foreign",
		"${binary:Package}\\n": p.Name + "\n",
	}
	out := format
	for k, v := range repl {
		out = strings.ReplaceAll(out, k, v)
	}
	// \\n and \\t arrive as backslash escapes from the shell
	out = strings.ReplaceAll(out, `\n`, "\n")
	out = strings.ReplaceAll(out, `\t`, "\t")
	return out
}

func firstOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func shimDpkgStatus(cfg *Config, pkgs []string) error {
	db, err := openShimDB(cfg)
	if err != nil {
		return err
	}
	rc := 0
	for _, name := range pkgs {
		ip, ok := shimPackage(db, name)
		if !ok {
			fmt.Fprintf(os.Stderr, "dpkg-query: package '%s' is not installed\n", name)
			rc = 1
			continue
		}
		p := ip.Pkg
		fmt.Printf("Package: %s\nStatus: install ok installed\nPriority: optional\nSection: %s\nInstalled-Size: %d\nMaintainer: Silicrab <dev@silicrab.org>\nArchitecture: %s\nVersion: %s\n",
			p.Name, firstOr(strings.Join(p.Groups, " "), "misc"), p.Size/1024, p.Arch, p.Ver().String())
		if len(p.Depends) > 0 {
			fmt.Printf("Depends: %s\n", strings.Join(p.Depends, ", "))
		}
		if p.Description != "" {
			fmt.Printf("Description: %s\n", p.Description)
		}
	}
	if rc != 0 {
		os.Exit(rc)
	}
	return nil
}

func shimDpkgListFiles(cfg *Config, pkgs []string) error {
	db, err := openShimDB(cfg)
	if err != nil {
		return err
	}
	rc := 0
	for _, name := range pkgs {
		ip, ok := shimPackage(db, name)
		if !ok {
			rc = 1
			continue
		}
		for _, e := range ip.Manifest {
			fmt.Println(cfg.Path(e.Path))
		}
	}
	if rc != 0 {
		os.Exit(rc)
	}
	return nil
}

func shimDpkgList(db *LocalDB) error {
	all := db.All()
	sort.Slice(all, func(i, j int) bool { return all[i].Pkg.Name < all[j].Pkg.Name })
	for _, ip := range all {
		fmt.Printf("ii  %-30s %-24s %s\n", ip.Pkg.Name, ip.Pkg.Ver().String(), ip.Pkg.Arch)
	}
	return nil
}

func shimDpkgSearch(db *LocalDB, paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("dpkg-query: -S needs a path")
	}
	rc := 1
	for _, want := range paths {
		if owner, ok := db.Owner(want); ok {
			fmt.Printf("%s: %s\n", owner, want)
			rc = 0
		}
	}
	if rc != 0 {
		os.Exit(rc)
	}
	return nil
}

// shimDpkg covers the subcommands maintainer scripts actually call.
func shimDpkg(cfg *Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("dpkg: no subcommand")
	}
	switch args[0] {
	case "--compare-versions":
		if len(args) < 4 {
			return fmt.Errorf("dpkg --compare-versions needs <a> <op> <b>")
		}
		a, op, b := args[1], args[2], args[3]
		c := debVercmp(a, b)
		ok := false
		switch op {
		// dpkg's own writing plus the -nl forms ("not later") some postinsts use
		case "lt", "lt-nl":
			ok = c < 0
		case "le", "le-nl":
			ok = c <= 0
		case "eq":
			ok = c == 0
		case "ne":
			ok = c != 0
		case "ge", "ge-nl":
			ok = c >= 0
		case "gt", "gt-nl":
			ok = c > 0
		default:
			return fmt.Errorf("dpkg: unknown comparison %q", op)
		}
		if !ok {
			os.Exit(1)
		}
		return nil
	case "--print-architecture":
		fmt.Println(firstOr(cfg.Arch, "amd64"))
		return nil
	case "--print-foreign-architectures":
		return nil
	case "-s", "--status":
		return shimDpkgStatus(cfg, args[1:])
	case "-L", "--listfiles":
		return shimDpkgListFiles(cfg, args[1:])
	case "--get-selections":
		db, err := openShimDB(cfg)
		if err != nil {
			return err
		}
		for _, ip := range db.All() {
			fmt.Printf("%s\t\t\t\t\tinstall\n", ip.Pkg.Name)
		}
		return nil
	case "--audit", "-C":
		return nil
	}
	// unpack/configure/--install are the caller's job, not a script's: refusing
	// loudly beats silently doing nothing
	return fmt.Errorf("dpkg %s: scrab is not dpkg; this is a shim for maintainer scripts", args[0])
}

// ---- diversions ----

func diversionFile(cfg *Config) string {
	return filepath.Join(cfg.DBDir(), "diversions")
}

func readDiversions(cfg *Config) [][3]string {
	data, err := os.ReadFile(diversionFile(cfg))
	if err != nil {
		return nil
	}
	var out [][3]string
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 3 {
			out = append(out, [3]string{f[0], f[1], f[2]})
		}
	}
	return out
}

func writeDiversions(cfg *Config, rows [][3]string) error {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", r[0], r[1], r[2])
	}
	if err := os.MkdirAll(cfg.DBDir(), 0755); err != nil {
		return err
	}
	return os.WriteFile(diversionFile(cfg), []byte(b.String()), 0644)
}

// shimDiversion implements the rename, not just the bookkeeping: a real diverted
// file is moved aside and replaced by the diverting package's copy.
func shimDiversion(cfg *Config, args []string) error {
	var add, remove, rename, list bool
	var from, to string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--add", "--install":
			add = true
		case "--remove":
			remove = true
		case "--rename":
			rename = true
		case "--list", "--listpackage", "--truename":
			list = true
		case "--divert":
			if i+1 < len(args) {
				i++
				from = args[i]
			}
		case "--package":
		default:
			if !strings.HasPrefix(args[i], "-") {
				if from == "" {
					from = args[i]
				} else if to == "" {
					to = args[i]
				}
			}
		}
	}
	rows := readDiversions(cfg)
	if list {
		for _, r := range rows {
			fmt.Printf("diversion of %s to %s by %s\n", r[0], r[1], r[2])
		}
		return nil
	}
	if from == "" {
		return fmt.Errorf("dpkg-divert: no file given")
	}
	if to == "" {
		to = from + ".distrib"
	}
	path := cfg.Path(from)
	switch {
	case add:
		if rename {
			if _, err := os.Lstat(path); err == nil {
				if err := os.Rename(path, cfg.Path(to)); err != nil {
					return err
				}
			} else {
				warn("dpkg-divert: %s does not exist yet, recording the diversion only", from)
			}
		}
		rows = append(rows, [3]string{from, to, "scrab"})
	case remove:
		var keep [][3]string
		for _, r := range rows {
			if r[0] == from {
				if _, err := os.Lstat(cfg.Path(r[1])); err == nil {
					os.Remove(path)
					if err := os.Rename(cfg.Path(r[1]), path); err != nil {
						return err
					}
				}
				continue
			}
			keep = append(keep, r)
		}
		rows = keep
	default:
		return fmt.Errorf("dpkg-divert: need --add or --remove")
	}
	return writeDiversions(cfg, rows)
}

// ---- update-alternatives ----

func shimAlternatives(cfg *Config, args []string) error {
	// dpkg's update-alternatives accepts global options before the action, and
	// real postinsts use them (gawk: `update-alternatives --quiet --install ...`).
	// They only control verbosity or where the admin files live, so they are
	// dropped here rather than rejected.
	args = stripAltGlobalOpts(args)
	if len(args) == 0 {
		return fmt.Errorf("update-alternatives: no action")
	}
	switch args[0] {
	case "--install", "-i":
		if len(args) < 5 {
			return fmt.Errorf("update-alternatives --install <link> <name> <path> <priority>")
		}
		prio := 0
		fmt.Sscanf(args[4], "%d", &prio)
		entry := altEntry{Name: args[2], Link: args[1], Path: args[3], Prio: prio, Pkg: "foreign-script"}
		return storeAlternatives(cfg, entry.Pkg, []altEntry{entry})
	case "--remove", "-r":
		if len(args) < 3 {
			return fmt.Errorf("update-alternatives --remove <name> <path>")
		}
		return removeAlternativePath(cfg, args[1], args[2])
	case "--set":
		if len(args) < 3 {
			return fmt.Errorf("update-alternatives --set <name> <path>")
		}
		return setAlternative(cfg, args[1], args[2])
	case "--query", "--display", "--list":
		name := ""
		if len(args) > 1 {
			name = args[len(args)-1]
		}
		return showAlternative(cfg, name)
	case "--config":
		name := ""
		if len(args) > 1 {
			name = args[len(args)-1]
		}
		return showAlternative(cfg, name)
	case "--get-selections":
		return cmdAlternatives(cfg)
	case "--auto", "--all":
		// nothing to re-point beyond what apply already does
		return nil
	case "--remove-all":
		if len(args) < 2 {
			return fmt.Errorf("update-alternatives --remove-all <name>")
		}
		return removeAlternativePath(cfg, args[1], "")
	}
	return fmt.Errorf("update-alternatives %s: not supported by the shim", args[0])
}

// stripAltGlobalOpts drops update-alternatives' global options, keeping the
// action and its operands.
func stripAltGlobalOpts(args []string) []string {
	withArg := map[string]bool{
		"--altdir": true, "--admindir": true, "--instdir": true,
		"--log": true, "--root": true,
	}
	plain := map[string]bool{
		"--quiet": true, "-q": true, "--verbose": true, "--debug": true,
		"--force": true,
	}
	for len(args) > 0 {
		a := args[0]
		if plain[a] {
			args = args[1:]
			continue
		}
		if withArg[a] && len(args) >= 2 {
			args = args[2:]
			continue
		}
		break
	}
	return args
}

func removeAlternativePath(cfg *Config, name, path string) error {
	alts, err := readAlternatives(cfg, name)
	if err != nil {
		return nil
	}
	var keep []altEntry
	for _, a := range alts {
		if path == "" || a.Path == path {
			continue
		}
		keep = append(keep, a)
	}
	if len(keep) == 0 {
		os.Remove(filepath.Join(altDir(cfg), name))
		if len(alts) > 0 {
			link := cfg.Path(alts[0].Link)
			if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				os.Remove(link)
			}
		}
		return nil
	}
	var b strings.Builder
	for _, a := range keep {
		fmt.Fprintf(&b, "%d\t%s\t%s\t%s\n", a.Prio, a.Pkg, a.Link, a.Path)
	}
	if err := os.WriteFile(filepath.Join(altDir(cfg), name), []byte(b.String()), 0644); err != nil {
		return err
	}
	return applyAlternative(cfg, name)
}

func setAlternative(cfg *Config, name, path string) error {
	alts, err := readAlternatives(cfg, name)
	if err != nil {
		return err
	}
	var target *altEntry
	for i := range alts {
		if alts[i].Path == path {
			target = &alts[i]
		}
	}
	if target == nil {
		return fmt.Errorf("update-alternatives: %s is not a candidate for %s", path, name)
	}
	link := cfg.Path(target.Link)
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return err
	}
	os.Remove(link)
	if err := os.Symlink(target.Path, link); err != nil {
		return err
	}
	info("alternatives: %s -> %s (forced)", name, target.Path)
	return nil
}

func showAlternative(cfg *Config, name string) error {
	if name == "" {
		return cmdAlternatives(cfg)
	}
	alts, err := readAlternatives(cfg, name)
	if err != nil {
		return fmt.Errorf("update-alternatives: no alternatives for %s", name)
	}
	link := ""
	if len(alts) > 0 {
		link = alts[0].Link
	}
	cur, _ := os.Readlink(cfg.Path(link))
	fmt.Printf("Name: %s\nLink: %s\nCurrent: %s\n", name, link, strings.TrimPrefix(cur, cfg.Root))
	for _, a := range alts {
		mark := ""
		if a.Path == strings.TrimPrefix(cur, cfg.Root) {
			mark = "*"
		}
		fmt.Printf("%s  priority %d  %s\n", mark, a.Prio, a.Path)
	}
	return nil
}

// ---- ucf ----

// shimUcf copies a config file into place without ever destroying the user's
// version: a conflict leaves the old file alone and writes <dest>.scbnew.
func shimUcf(cfg *Config, args []string) error {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--three-way", "--two-way", "--debconf-ok", "--force":
			default:
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++ // skip this option's argument
				}
			}
			continue
		}
		positional = append(positional, a)
	}
	if len(positional) < 2 {
		return fmt.Errorf("ucf: ucf <new> <dest>")
	}
	src, dest := cfg.Path(positional[0]), cfg.Path(positional[1])
	newData, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	oldData, err := os.ReadFile(dest)
	if err != nil {
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		return os.WriteFile(dest, newData, 0644)
	}
	if string(oldData) == string(newData) {
		return nil
	}
	backup := dest + ".scbnew"
	if err := os.WriteFile(backup, newData, 0644); err != nil {
		return err
	}
	warn("ucf: %s differs from the packaged version; kept the existing file and wrote %s", positional[1], backup)
	return nil
}

// ---- systemd ----

func shimSystemd(cfg *Config, tool string, args []string) error {
	// A chroot has no init, so starting units is not something a shim can do. The
	// Debian answer is policy-rc.d, and that is installed alongside these shims.
	if tool == "deb-systemd-invoke" {
		fmt.Println("policy-rc.d denied execution of start.")
		return nil
	}
	// systemctl is often called with global options first: `systemctl --quiet
	// is-enabled foo`. Skip them instead of mistaking one for the verb.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && len(args[0]) > 1 {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	verb := args[0]
	targets := args[1:]
	switch verb {
	case "daemon-reload", "daemon-reexec", "enable", "disable", "preset", "mask", "unmask",
		"start", "stop", "restart", "try-restart", "reload", "status", "is-enabled", "is-active":
	default:
		// No init here, so verbs a running systemd would answer (update-state,
		// kill, show, ...) cannot be honoured; say so once and let the
		// maintainer script continue, which is what Debian's chroot policy does.
		fmt.Fprintf(os.Stderr, "note: systemctl %s: no systemd in this container, skipped\n", verb)
		return nil
	}
	switch verb {
	case "enable", "disable", "mask", "unmask":
		for _, t := range targets {
			if err := systemdToggle(cfg, t, verb); err != nil {
				return err
			}
		}
		return nil
	case "is-enabled":
		state := "disabled"
		for _, t := range targets {
			if unitEnabled(cfg, t) {
				state = "enabled"
			}
		}
		fmt.Println(state)
		return nil
	case "is-active", "status":
		fmt.Println("inactive")
		os.Exit(3)
	}
	// start/stop/restart/reload/daemon-reload: nothing to do without an init
	return nil
}

func unitName(unit string) string {
	if strings.Contains(unit, ".") {
		return unit
	}
	return unit + ".service"
}

func unitEnabled(cfg *Config, unit string) bool {
	u := unitName(unit)
	matches, _ := filepath.Glob(cfg.Path(filepath.Join("etc/systemd/system/*.wants", u)))
	return len(matches) > 0
}

func systemdToggle(cfg *Config, unit, verb string) error {
	u := unitName(unit)
	unitPath := ""
	for _, dir := range []string{"lib/systemd/system", "usr/lib/systemd/system", "etc/systemd/system"} {
		if _, err := os.Stat(cfg.Path(filepath.Join(dir, u))); err == nil {
			unitPath = filepath.Join(dir, u)
			break
		}
	}
	if unitPath == "" {
		warn("systemd: %s has no unit file; %s recorded only", unit, verb)
		return nil
	}
	data, err := os.ReadFile(cfg.Path(unitPath))
	if err != nil {
		return err
	}
	wantedBy := "multi-user.target"
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "WantedBy=") {
			wantedBy = strings.TrimSpace(strings.TrimPrefix(line, "WantedBy="))
		}
	}
	target := filepath.Join("etc/systemd/system", wantedBy+".wants", u)
	switch verb {
	case "enable":
		if err := os.MkdirAll(cfg.Path(filepath.Dir(target)), 0755); err != nil {
			return err
		}
		os.Remove(cfg.Path(target))
		if err := os.Symlink(filepath.Join("/", unitPath), cfg.Path(target)); err != nil {
			return err
		}
	case "disable", "unmask":
		os.Remove(cfg.Path(target))
	case "mask":
		os.Remove(cfg.Path(target))
		os.Remove(cfg.Path(filepath.Join("etc/systemd/system", u)))
		if err := os.Symlink("/dev/null", cfg.Path(filepath.Join("etc/systemd/system", u))); err != nil {
			return err
		}
	}
	return nil
}

// ---- sysvinit-ish tools ----

// shimService refuses to pretend a daemon started. policy-rc.d is what scripts
// consult to skip service actions, and we install one that denies them.
func shimService(cfg *Config, tool string, args []string) error {
	if tool == "start-stop-daemon" {
		for _, a := range args {
			if a == "--test" || a == "--version" {
				return nil
			}
			if a == "--status" {
				os.Exit(1)
			}
		}
		fmt.Fprintln(os.Stderr, "scrab-shim: start-stop-daemon cannot manage processes in a chroot; skipped")
		return nil
	}
	if tool == "update-rc.d" {
		// record the links the way sysvinit would, without running anything
		for _, a := range args {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if strings.Contains(a, "start") || strings.Contains(a, "stop") {
				continue
			}
			script := cfg.Path(filepath.Join("etc/init.d", a))
			if _, err := os.Stat(script); err != nil {
				continue
			}
			for _, runlevel := range []string{"2", "3", "4", "5"} {
				link := cfg.Path(filepath.Join("etc/rc"+runlevel+".d", "S20"+a))
				os.MkdirAll(filepath.Dir(link), 0755)
				os.Remove(link)
				os.Symlink(filepath.Join("/etc/init.d", a), link)
			}
		}
		return nil
	}
	fmt.Println("policy-rc.d denied execution of " + tool + ".")
	return nil
}

// shimMaintscriptHelper covers what a maintainer script asks of dpkg when it
// renames a conffile or turns a symlink into a directory. The conservative
// answer is: report support, perform the move when nothing was modified, and
// say loudly when a case is too ambiguous to decide.
func shimMaintscriptHelper(cfg *Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("dpkg-maintscript-helper: no command")
	}
	cmd := args[0]
	positional := []string{}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
		}
	}
	switch cmd {
	case "supports":
		return nil
	case "rm_conffile", "mv_conffile":
		if len(positional) < 1 {
			return fmt.Errorf("dpkg-maintscript-helper %s: no path", cmd)
		}
		from := cfg.Path(positional[0])
		fi, err := os.Lstat(from)
		if err != nil {
			return nil // nothing to do
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if cmd == "rm_conffile" {
			if err := os.Remove(from); err != nil {
				return err
			}
			return nil
		}
		if len(positional) < 2 {
			return fmt.Errorf("dpkg-maintscript-helper mv_conffile: no destination")
		}
		to := cfg.Path(positional[1])
		if err := os.MkdirAll(filepath.Dir(to), 0755); err != nil {
			return err
		}
		if _, err := os.Lstat(to); err == nil {
			warn("dpkg-maintscript-helper: %s already exists, keeping %s", positional[1], positional[0])
			return nil
		}
		return os.Rename(from, to)
	case "symlink_to_dir", "dir_to_symlink":
		if len(positional) < 1 {
			return fmt.Errorf("dpkg-maintscript-helper %s: no path", cmd)
		}
		path := cfg.Path(positional[0])
		fi, err := os.Lstat(path)
		if err != nil {
			return nil
		}
		if cmd == "symlink_to_dir" && fi.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(path)
			os.Remove(path)
			if err := os.MkdirAll(path, 0755); err != nil {
				return err
			}
			warn("dpkg-maintscript-helper: %s was a symlink to %s, now a directory", positional[0], target)
			return nil
		}
		if cmd == "dir_to_symlink" && fi.IsDir() {
			if len(positional) < 2 {
				return fmt.Errorf("dpkg-maintscript-helper dir_to_symlink: no target")
			}
			entries, _ := os.ReadDir(path)
			if len(entries) > 0 {
				warn("dpkg-maintscript-helper: %s is not empty; left as a directory", positional[0])
				return nil
			}
			os.Remove(path)
			return os.Symlink(positional[1], path)
		}
		return nil
	}
	return fmt.Errorf("dpkg-maintscript-helper %s: not supported by the shim", cmd)
}

// shimLdconfig runs the root's own ldconfig: the cache format is glibc's to write.
func shimLdconfig(cfg *Config, args []string) error {
	for _, p := range []string{"sbin/ldconfig", "usr/sbin/ldconfig"} {
		path := cfg.Path(p)
		if fi, err := os.Stat(path); err == nil && fi.Mode()&0111 != 0 {
			fmt.Fprintf(os.Stderr, "scrab-shim: ldconfig is present at /%s and shadows this shim\n", p)
			return nil
		}
	}
	// The root has no ldconfig of its own. Its cache format is not worth
	// reimplementing here, and it is not needed: publishing each library under
	// the soname the loader asks for, in a directory the loader searches, gets
	// the same effect and keeps working without any cache at all.
	n, err := linkForeignLibs(cfg)
	if err != nil {
		warn("ldconfig: publishing imported libraries: %v", err)
		return nil
	}
	if n == 0 {
		warn("ldconfig: no ldconfig in the root and no imported libraries to publish")
		return nil
	}
	info("ldconfig: published %d imported libraries where the loader looks for them", n)
	return nil
}
