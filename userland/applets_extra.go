package main

// a few more applets scripts tend to need

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func cmdFind(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: find [path] [-name pattern] [-type f|d] [-maxdepth N]")
		return 1
	}
	root := "."
	i := 0
	if !strings.HasPrefix(args[0], "-") {
		root = args[0]
		i = 1
	}
	namePat := ""
	typ := byte(0)
	maxDepth := -1
	for ; i < len(args); i++ {
		switch args[i] {
		case "-name":
			if i+1 < len(args) {
				namePat = args[i+1]
				i++
			}
		case "-type":
			if i+1 < len(args) {
				typ = args[i+1][0]
				i++
			}
		case "-maxdepth":
			if i+1 < len(args) {
				maxDepth, _ = strconv.Atoi(args[i+1])
				i++
			}
		default:
			fmt.Fprintf(os.Stderr, "find: unsupported predicate %q\n", args[i])
			return 1
		}
	}
	code := 0
	filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if maxDepth >= 0 {
			rel, _ := filepath.Rel(root, path)
			depth := 0
			if rel != "." {
				depth = len(strings.Split(rel, string(os.PathSeparator)))
			}
			if depth > maxDepth {
				return nil
			}
		}
		if typ != 0 {
			if typ == 'f' && !fi.Mode().IsRegular() {
				return nil
			}
			if typ == 'd' && !fi.IsDir() {
				return nil
			}
			if typ == 'l' && fi.Mode()&os.ModeSymlink == 0 {
				return nil
			}
		}
		if namePat != "" {
			ok, _ := filepath.Match(namePat, fi.Name())
			if !ok {
				return nil
			}
		}
		fmt.Println(path)
		return nil
	})
	return code
}

func cmdStat(args []string) int {
	format := ""
	var paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-c" || a == "--format" || a == "--printf":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "stat: -c needs a format")
				return 1
			}
			format = args[i+1]
			i++
		case strings.HasPrefix(a, "--format=") || strings.HasPrefix(a, "-c="):
			format = a[strings.Index(a, "=")+1:]
		case strings.HasPrefix(a, "--printf="):
			format = a[strings.Index(a, "=")+1:]
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// -L / -f and friends are accepted and ignored
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "usage: stat [-c FORMAT] file...")
		return 1
	}
	code := 0
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "stat: %v\n", err)
			code = 1
			continue
		}
		if format != "" {
			fmt.Print(statFormat(format, p, fi) + "\n")
			continue
		}
		fmt.Printf("  File: %s\n", p)
		fmt.Printf("  Size: %d\tType: %s\n", fi.Size(), modeString(fi))
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			fmt.Printf("   Uid: %d\tGid: %d\n", st.Uid, st.Gid)
			fmt.Printf("  Mode: %04o\n", st.Mode&07777)
			fmt.Printf(" Links: %d\tInode: %d\tDevice: %d\n", st.Nlink, st.Ino, st.Dev)
		}
		fmt.Printf("Modify: %s\n", fi.ModTime().Format("2006-01-02 15:04:05 -0700"))
		if fi.Mode()&os.ModeSymlink != 0 {
			t, _ := os.Readlink(p)
			fmt.Printf("  Link: %s -> %s\n", p, t)
		}
	}
	return code
}

// statFormat renders a -c format. The escapes that packaging scripts actually
// use are here: %a %A %U %G %u %g %n %s %F %Y %y %i %h %f %d %D.
func statFormat(f string, path string, fi os.FileInfo) string {
	var st *syscall.Stat_t
	if s, ok := fi.Sys().(*syscall.Stat_t); ok {
		st = s
	}
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			b.WriteByte(f[i])
			continue
		}
		if i+1 >= len(f) {
			b.WriteByte('%')
			break
		}
		i++
		switch f[i] {
		case '%':
			b.WriteByte('%')
		case 'n':
			b.WriteString(path)
		case 's':
			fmt.Fprintf(&b, "%d", fi.Size())
		case 'a':
			fmt.Fprintf(&b, "%o", fi.Mode().Perm())
		case 'A':
			b.WriteString(modeString(fi))
		case 'F':
			b.WriteString(statTypeName(fi))
		case 'U':
			if st != nil {
				b.WriteString(userName(st.Uid))
			}
		case 'G':
			if st != nil {
				b.WriteString(groupName(st.Gid))
			}
		case 'u':
			if st != nil {
				fmt.Fprintf(&b, "%d", st.Uid)
			}
		case 'g':
			if st != nil {
				fmt.Fprintf(&b, "%d", st.Gid)
			}
		case 'Y':
			fmt.Fprintf(&b, "%d", fi.ModTime().Unix())
		case 'y':
			b.WriteString(fi.ModTime().Format("2006-01-02 15:04:05.000000000 -0700"))
		case 'i':
			if st != nil {
				fmt.Fprintf(&b, "%d", st.Ino)
			}
		case 'h':
			if st != nil {
				fmt.Fprintf(&b, "%d", st.Nlink)
			}
		case 'f':
			if st != nil {
				fmt.Fprintf(&b, "%x", st.Mode)
			}
		case 'D':
			if st != nil {
				fmt.Fprintf(&b, "%d", st.Dev)
			}
		default:
			b.WriteByte('%')
			b.WriteByte(f[i])
		}
	}
	return b.String()
}

func statTypeName(fi os.FileInfo) string {
	switch m := fi.Mode(); {
	case m.IsRegular():
		return "regular file"
	case m.IsDir():
		return "directory"
	case m&os.ModeSymlink != 0:
		return "symbolic link"
	case m&os.ModeDevice != 0 && m&os.ModeCharDevice == 0:
		return "block special file"
	case m&os.ModeCharDevice != 0:
		return "character special file"
	case m&os.ModeNamedPipe != 0:
		return "fifo"
	case m&os.ModeSocket != 0:
		return "socket"
	}
	return "unknown"
}

func userName(uid uint32) string {
	if u, ok := lookupUid(int(uid)); ok {
		return u
	}
	return strconv.Itoa(int(uid))
}

func groupName(gid uint32) string {
	if g, ok := lookupGid(int(gid)); ok {
		return g
	}
	return strconv.Itoa(int(gid))
}

func cmdReadlink(args []string) int {
	code := 0
	for _, p := range args {
		t, err := os.Readlink(p)
		if err != nil {
			code = 1
			continue
		}
		fmt.Println(t)
	}
	return code
}

func cmdChown(args []string) int {
	ref := ""
	var rest []string
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--reference="):
			ref = a[len("--reference="):]
		case a == "--reference":
			// value comes next; handled below by index
			rest = append(rest, a)
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// -h/-R/-v/-Z: accepted, the simple behaviour stands
		default:
			rest = append(rest, a)
		}
	}
	if ref == "" {
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--reference" && i+1 < len(rest) {
				ref = rest[i+1]
				rest = append(rest[:i], rest[i+2:]...)
				break
			}
		}
	}
	if ref != "" {
		fi, err := os.Lstat(ref)
		if err != nil {
			fmt.Fprintf(os.Stderr, "chown: %v\n", err)
			return 1
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			fmt.Fprintln(os.Stderr, "chown: cannot read owner of "+ref)
			return 1
		}
		code := 0
		for _, p := range rest {
			if err := os.Chown(p, int(st.Uid), int(st.Gid)); err != nil {
				fmt.Fprintf(os.Stderr, "chown: %v\n", err)
				code = 1
			}
		}
		return code
	}
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "usage: chown [-R] user[:group] path...")
		return 1
	}
	uid, gid, err := parseOwner(rest[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "chown: %v\n", err)
		return 1
	}
	code := 0
	for _, p := range rest[1:] {
		if err := os.Chown(p, uid, gid); err != nil {
			fmt.Fprintf(os.Stderr, "chown: %v\n", err)
			code = 1
		}
	}
	return code
}

func parseOwner(spec string) (int, int, error) {
	uid, gid := -1, -1
	parts := strings.SplitN(spec, ":", 2)
	if parts[0] != "" {
		if n, err := strconv.Atoi(parts[0]); err == nil {
			uid = n
		} else if u, ok := lookupUser(parts[0]); ok {
			uid = u
		} else {
			return -1, -1, fmt.Errorf("unknown user %q", parts[0])
		}
	}
	if len(parts) == 2 && parts[1] != "" {
		if n, err := strconv.Atoi(parts[1]); err == nil {
			gid = n
		} else if g, ok := lookupGroup(parts[1]); ok {
			gid = g
		} else {
			return -1, -1, fmt.Errorf("unknown group %q", parts[1])
		}
	}
	return uid, gid, nil
}

// lookupUid resolves a numeric uid to a name for stat -c %U.
func lookupUid(uid int) (string, bool) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", false
	}
	for _, ln := range strings.Split(string(data), "\n") {
		f := strings.Split(ln, ":")
		if len(f) < 3 {
			continue
		}
		if n, err := strconv.Atoi(f[2]); err == nil && n == uid {
			return f[0], true
		}
	}
	return "", false
}

// lookupGid resolves a numeric gid to a name for stat -c %G.
func lookupGid(gid int) (string, bool) {
	data, err := os.ReadFile("/etc/group")
	if err != nil {
		return "", false
	}
	for _, ln := range strings.Split(string(data), "\n") {
		f := strings.Split(ln, ":")
		if len(f) < 3 {
			continue
		}
		if n, err := strconv.Atoi(f[2]); err == nil && n == gid {
			return f[0], true
		}
	}
	return "", false
}

func lookupUser(name string) (int, bool) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[0] == name {
			n, err := strconv.Atoi(f[2])
			return n, err == nil
		}
	}
	return 0, false
}

func lookupGroup(name string) (int, bool) {
	data, err := os.ReadFile("/etc/group")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[0] == name {
			n, err := strconv.Atoi(f[2])
			return n, err == nil
		}
	}
	return 0, false
}

// cmdTest implements `test EXPR` and `[ EXPR ]`, enough for the checks a
// shell script normally makes: -e -f -d -r -w -x -z -n -s, string =/!=,
// integer -eq -ne -lt -le -gt -ge, and ! negation.
func cmdTest(args []string) int {
	if len(args) > 0 && args[len(args)-1] == "]" {
		args = args[:len(args)-1]
	}
	res := evalTest(args)
	if res {
		return 0
	}
	return 1
}

func evalTest(a []string) bool {
	if len(a) == 0 {
		return false
	}
	if a[0] == "!" {
		return !evalTest(a[1:])
	}
	if len(a) == 1 {
		return a[0] != ""
	}
	if len(a) == 2 {
		switch a[0] {
		case "-e":
			_, err := os.Stat(a[1])
			return err == nil
		case "-f":
			fi, err := os.Stat(a[1])
			return err == nil && fi.Mode().IsRegular()
		case "-d":
			fi, err := os.Stat(a[1])
			return err == nil && fi.IsDir()
		case "-r":
			return access(a[1], 4)
		case "-w":
			return access(a[1], 2)
		case "-x":
			return access(a[1], 1)
		case "-z":
			return a[1] == ""
		case "-n":
			return a[1] != ""
		case "-s":
			fi, err := os.Stat(a[1])
			return err == nil && fi.Size() > 0
		}
		return false
	}
	if len(a) == 3 {
		switch a[1] {
		case "=":
			return a[0] == a[2]
		case "!=":
			return a[0] != a[2]
		}
		x, err1 := strconv.Atoi(a[0])
		y, err2 := strconv.Atoi(a[2])
		if err1 == nil && err2 == nil {
			switch a[1] {
			case "-eq":
				return x == y
			case "-ne":
				return x != y
			case "-lt":
				return x < y
			case "-le":
				return x <= y
			case "-gt":
				return x > y
			case "-ge":
				return x >= y
			}
		}
	}
	return false
}

func access(p string, mode uint32) bool {
	if err := syscall.Access(p, mode); err != nil {
		return false
	}
	return true
}

// cmdRealpath resolves paths the way coreutils realpath does. Debian's
// add-shell/remove-shell call `realpath -m` to normalise a shell path, so a
// rootfs without this applet cannot add /bin/dash to /etc/shells.
func cmdRealpath(args []string) int {
	missing, existing, quiet, noSyms := false, false, false, false
	var relTo string
	var paths []string
	for _, a := range args {
		switch {
		case a == "-m" || a == "--canonicalize-missing":
			missing = true
		case a == "-e" || a == "--canonicalize-existing":
			existing = true
		case a == "-q" || a == "--quiet":
			quiet = true
		case a == "-s" || a == "--strip" || a == "--no-symlinks":
			noSyms = true
		case strings.HasPrefix(a, "--relative-to="):
			relTo = a[len("--relative-to="):]
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// -z and friends: accepted, output stays newline separated
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "realpath: missing operand")
		return 1
	}
	code := 0
	for _, p := range paths {
		out, err := canonicalize(p, missing, existing, noSyms)
		if err != nil {
			code = 1
			if !quiet {
				fmt.Fprintf(os.Stderr, "realpath: %s: %v\n", p, err)
			}
			continue
		}
		if relTo != "" {
			if r, err := filepath.Rel(relTo, out); err == nil {
				out = r
			}
		}
		fmt.Println(out)
	}
	return code
}

// canonicalize walks the path one component at a time so that symlinks in the
// middle are resolved while the final component may still be missing, which is
// what `realpath` does without -e.
func canonicalize(p string, missing, existing, noSyms bool) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if noSyms {
		return filepath.Clean(abs), nil
	}
	parts := strings.Split(filepath.Clean(abs), "/")
	cur := "/"
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		cand := filepath.Join(cur, seg)
		fi, err := os.Lstat(cand)
		last := i == len(parts)-1
		if err != nil {
			if missing || (last && !existing) {
				cur = cand
				continue
			}
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			// resolve the link and re-walk what it points at
			target, err := os.Readlink(cand)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(cur, target)
			}
			resolved, err := canonicalize(target, missing, missing, false)
			if err != nil {
				return "", err
			}
			cur = resolved
			continue
		}
		cur = cand
	}
	return cur, nil
}
