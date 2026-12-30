package main

// shared helpers: utsname strings, uid/gid names, PATH lookup, exec

import (
	"sort"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func toString[T int8 | uint8](b []T) string {
	var sb strings.Builder
	for _, c := range b {
		if c == 0 {
			break
		}
		sb.WriteByte(byte(c))
	}
	return sb.String()
}

func passwdName(uid int, file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return strconv.Itoa(uid)
	}
	want := strconv.Itoa(uid)
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[2] == want {
			return f[0]
		}
	}
	return want
}

func uidName(uid int) string {
	return passwdName(uid, "/etc/passwd")
}

func gidName(gid int) string {
	return passwdName(gid, "/etc/group")
}

// lookPath finds an executable in PATH, skipping directories.
func lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		if isExecutable(name) {
			return name, nil
		}
		return "", fmt.Errorf("%s: not executable", name)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		cand := filepath.Join(dir, name)
		if isExecutable(cand) {
			return cand, nil
		}
	}
	return "", errors.New(name + ": not found")
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode().Perm()&0111 != 0
}

// runExternal execs a program, waiting for it.  If inShell is true it is
// called from the shell, which needs the exit status only.
func runExternal(argv []string, inShell bool) int {
	if len(argv) == 0 {
		return 0
	}
	path, err := lookPath(argv[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "sx: %v\n", err)
		return 127
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "sx: %s: %v\n", argv[0], err)
		return 126
	}
	return 0
}

// selfApplet resolves an applet name to "this binary + applet name" so the
// shell can run applets without any symlink in PATH.
func selfApplet(name string) (string, []string, bool) {
	if _, ok := applets[name]; !ok {
		return "", nil, false
	}
	return "/proc/self/exe", []string{name}, true
}

func execSelf(name string, args []string) int {
	exe, err := os.Executable()
	if err != nil {
		exe = "/proc/self/exe"
	}
	cmd := exec.Command(exe, append([]string{name}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 126
	}
	return 0
}

var _ = syscall.Exec

// sortedEnv returns the environment sorted by name (stable `set` output).
func sortedEnv() []string {
	env := os.Environ()
	sort.Strings(env)
	return env
}
