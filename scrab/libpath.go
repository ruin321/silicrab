// Publishing imported libraries where this system's loader actually looks.
//
// dpkg-style packages drop their shared objects in /usr/lib/<triplet>/ and
// /lib/<triplet>/ (x86_64-linux-gnu and friends). The glibc built for Silicrab
// is configured with --libdir=/usr/lib, so its loader searches exactly
// /lib64 and /usr/lib -- verified with `ld-linux-x86-64.so.2
// --list-diagnostics`, which reports path.system_dirs=/lib64/ and /usr/lib/.
//
// Nothing in the triplet directories is findable, which is why every imported
// binary used to die with "error while loading shared libraries: libtinfo.so.6:
// cannot open shared object file". The fix is not to reimplement ldconfig's
// binary cache: it is to put each library under the name the loader asks for,
// as a relative symlink in a directory the loader does search. That keeps
// working with no cache, inside a chroot, and for anything started before any
// cache could have been written.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// searchedLibDirs are the directories this loader looks in, in its own order.
var searchedLibDirs = []string{"lib64", "usr/lib", "lib"}

// tripletDirRe matches the dpkg multiarch directories: x86_64-linux-gnu,
// aarch64-linux-gnu, i386-linux-gnu, x86_64-linux-gnux32, ...
var tripletDirRe = regexp.MustCompile(`-linux-gnu`)

// soSoname turns a library file name into the name a binary asks for:
// libtinfo.so.6.3 -> libtinfo.so.6, libacl.so.1 -> libacl.so.1, libfoo.so -> libfoo.so.
func soSoname(name string) string {
	i := strings.Index(name, ".so")
	if i < 0 {
		return ""
	}
	rest := name[i+3:]
	if rest == "" {
		return name
	}
	if !strings.HasPrefix(rest, ".") {
		return ""
	}
	// keep the first version component only, as ldconfig does
	parts := strings.Split(rest[1:], ".")
	if parts[0] == "" {
		return ""
	}
	return name[:i] + ".so." + parts[0]
}

// libSearched reports whether name already resolves in one of the loader's
// directories. Anything that is already there is left alone: publishing a
// package's libc.so.6 over the system's own would be catastrophic.
func libSearched(root, name string) bool {
	for _, d := range searchedLibDirs {
		if _, err := os.Lstat(filepath.Join(root, d, name)); err == nil {
			return true
		}
	}
	return false
}

// linkForeignLibs publishes every shared object found in the dpkg triplet
// directories under /lib64, /usr/lib or /lib. It returns how many links it
// created. Existing names are never replaced.
func linkForeignLibs(cfg *Config) (int, error) {
	root := cfg.Root
	targets := make([]string, 0, len(searchedLibDirs))
	for _, d := range searchedLibDirs {
		if fi, err := os.Stat(filepath.Join(root, d)); err == nil && fi.IsDir() {
			targets = append(targets, d)
		}
	}
	if len(targets) == 0 {
		return 0, nil
	}

	linked := 0
	seen := map[string]bool{}
	for _, parent := range []string{"usr/lib", "lib", "usr/lib64", "lib64"} {
		dir := filepath.Join(root, parent)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !tripletDirRe.MatchString(e.Name()) {
				continue
			}
			src := parent + "/" + e.Name()
			libs, err := os.ReadDir(filepath.Join(root, src))
			if err != nil {
				continue
			}
			for _, l := range libs {
				if l.IsDir() {
					continue
				}
				entryPath := filepath.Join(root, src, l.Name())
				// The names worth publishing are the ones a binary can ask for:
				// the DT_SONAME inside the object, plus the names the package
				// already provides as symlinks next to it (libbz2.so.1 ->
				// libbz2.so.1.0 -> libbz2.so.1.0.4: a binary can ask for either).
				names := make([]string, 0, 2)
				if sn := elfSoname(entryPath); sn != "" {
					names = append(names, sn)
				}
				if sn := soSoname(l.Name()); sn != "" && sn != l.Name() {
					names = append(names, sn)
				}
				if l.Type()&os.ModeSymlink != 0 && strings.Contains(l.Name(), ".so") {
					names = append(names, l.Name())
				}
				for _, name := range names {
					key := src + "/" + name
					if seen[key] {
						continue
					}
					seen[key] = true
					if libSearched(root, name) {
						continue
					}
					// a relative link keeps working when the tree is chrooted,
					// copied out or mounted somewhere else
					for _, t := range targets {
						link := filepath.Join(root, t, name)
						rel, err := filepath.Rel(filepath.Dir(link), entryPath)
						if err != nil {
							rel = entryPath
						}
						if err := os.Symlink(rel, link); err != nil {
							continue
						}
						linked++
						break
					}
				}
			}
		}
	}
	return linked, nil
}
