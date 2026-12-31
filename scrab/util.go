package main

// util.go -- transaction helper, hook execution, small shared utilities.

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const scrabVersion = "0.14.1"

func archOfHost() string { return runtime.GOARCH }

// Tx makes a set of file writes atomic-ish: every path that already exists is
// moved aside to <path>.scrabtx before being replaced, so a failure halfway
// through an install can be undone.
type Tx struct {
	root    string
	backups [][2]string
	written []string
	n       int
	done    bool
}

func NewTx(root string) *Tx { return &Tx{root: root} }

func (t *Tx) prepare(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.IsDir() {
		return fmt.Errorf("cannot replace directory %s with a file", path)
	}
	t.n++
	tmp := fmt.Sprintf("%s.scrabtx%d", path, t.n)
	if err := os.Rename(path, tmp); err != nil {
		return err
	}
	t.backups = append(t.backups, [2]string{path, tmp})
	return nil
}

func (t *Tx) addWritten(p string) { t.written = append(t.written, p) }

func (t *Tx) Commit() {
	t.done = true
	for _, b := range t.backups {
		_ = os.Remove(b[1])
	}
}

func (t *Tx) Rollback() {
	if t.done {
		return
	}
	for i := len(t.written) - 1; i >= 0; i-- {
		_ = os.Remove(t.written[i])
	}
	for i := len(t.backups) - 1; i >= 0; i-- {
		_ = os.Rename(t.backups[i][1], t.backups[i][0])
	}
	t.done = true
}

// ---- output ----

func info(format string, a ...any)  { fmt.Printf(":: "+format+"\n", a...) }
func warn(format string, a ...any)  { fmt.Printf("warning: "+format+"\n", a...) }
func failf(format string, a ...any) { fmt.Fprintf(os.Stderr, "error: "+format+"\n", a...) }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func sortedCopy(list []string) []string {
	out := append([]string{}, list...)
	sort.Strings(out)
	return out
}

// confirm asks a yes/no question; --noconfirm answers yes automatically.
func confirm(noconfirm bool, format string, a ...any) bool {
	if noconfirm {
		return true
	}
	fmt.Printf(format+" [Y/n] ", a...)
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		// An answer that never arrived is not the same thing as "no": saying so
		// turns ":: aborted" from a mystery into a diagnosis (a shell that
		// swallowed the line, a closed stdin, a piped run).
		fmt.Fprintf(os.Stderr, "scrab: no answer on stdin (%v), treating it as no\n", err)
		return false
	}
	line = strings.ToLower(strings.TrimSpace(line))
	switch line {
	case "", "y", "yes", "ok", "i", "install":
		return true
	}
	fmt.Printf("scrab: treating %q as no\n", line)
	return false
}

// ---- hooks ----

var hookOrder = []string{"pre_install", "post_install", "pre_remove", "post_remove", "pre_upgrade", "post_upgrade"}

func scriptNames(scripts map[string][]byte) []string {
	var out []string
	for _, n := range hookOrder {
		for k := range scripts {
			if k == n+".sh" {
				out = append(out, k)
			}
		}
	}
	return out
}

// runHook executes a package hook script. When the target root is a real system
// and we are root with a shell inside it, the hook runs inside a chroot;
// otherwise it runs in place with SCRAB_ROOT exported (used by --root tests and
// by non-root installs).
func hookPath(cfg *Config, name, hook string) string {
	return filepath.Join(cfg.LocalDir(), name, "hooks", hook+".sh")
}

// saveHooks stores a package's hook scripts in the local database so that
// removal can replay them long after the .scb left the cache.
func saveHooks(cfg *Config, name string, scripts map[string][]byte) error {
	if len(scripts) == 0 {
		return nil
	}
	dir := filepath.Join(cfg.LocalDir(), name, "hooks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	for n, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, n), body, 0755); err != nil {
			return err
		}
	}
	return nil
}

// runHook executes a stored hook for a package, if it exists.
func runHook(cfg *Config, pkg, hook string) error {
	if cfg.NoScripts {
		return nil
	}
	script := hookPath(cfg, pkg, hook)
	if _, err := os.Stat(script); err != nil {
		return nil
	}
	root := cfg.Root
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	useChroot := os.Geteuid() == 0 && root != "/"
	if useChroot {
		if _, err := os.Stat(filepath.Join(root, "bin/sh")); err != nil {
			useChroot = false
		}
	}
	var cmd *exec.Cmd
	if useChroot {
		rel := strings.TrimPrefix(script, root)
		cmd = exec.Command("chroot", root, "/bin/sh", "-c", fmt.Sprintf("cd / && %s", rel))
	} else {
		cmd = exec.Command("/bin/sh", "-e", script)
		cmd.Dir = root
		cmd.Env = append(os.Environ(),
			"SCRAB_ROOT="+root,
			"SCRAB_PKG="+pkg,
			"SCRAB_INSTALL=1",
			"PATH="+filepath.Join(root, "usr/bin")+":"+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
		)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	info("running %s hook for %s", hook, pkg)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s hook for %s failed: %w", hook, pkg, err)
	}
	return nil
}

// ---- filesystem helpers ----

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case fi.IsDir():
			return os.MkdirAll(target, fi.Mode().Perm())
		case fi.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		case fi.Mode().IsRegular():
			return copyFile(path, target, fi.Mode().Perm())
		}
		return nil
	})
}

// extractArchive unpacks a source tarball or zip into dest.
func extractArchive(path, dest string) error {
	if err := os.MkdirAll(dest, 0755); err != nil {
		return err
	}
	if strings.HasSuffix(path, ".zip") {
		return extractZip(path, dest)
	}
	cmd := exec.Command("tar", "-xf", path, "-C", dest)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func extractZip(path, dest string) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		target := filepath.Join(dest, f.Name)
		if strings.Contains(f.Name, "..") {
			return fmt.Errorf("unsafe path in zip: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode())
		if err != nil {
			rc.Close()
			return err
		}
		_, cerr := io.Copy(out, rc)
		out.Close()
		rc.Close()
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

// stripVersion rewrites "name-1.2.3" to "name" for source directories.
func firstDir(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() {
			return filepath.Join(root, e.Name()), nil
		}
	}
	return root, nil
}
