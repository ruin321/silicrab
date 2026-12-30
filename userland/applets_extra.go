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
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: stat file...")
		return 1
	}
	code := 0
	for _, p := range args {
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "stat: %v\n", err)
			code = 1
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
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: chown user[:group] path...")
		return 1
	}
	uid, gid, err := parseOwner(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "chown: %v\n", err)
		return 1
	}
	code := 0
	for _, p := range args[1:] {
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
