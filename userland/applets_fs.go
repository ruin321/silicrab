package main

// filesystem applets

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

type lsOpts struct {
	long, all, human, reverse, timeSort, dirOnly, onePerLine bool
}

func cmdLs(args []string) int {
	o := lsOpts{}
	var paths []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for _, c := range a[1:] {
				switch c {
				case 'l':
					o.long = true
				case 'a':
					o.all = true
				case 'h':
					o.human = true
				case 'r':
					o.reverse = true
				case 't':
					o.timeSort = true
				case 'd':
					o.dirOnly = true
				case '1':
					o.onePerLine = true
				default:
					fmt.Fprintf(os.Stderr, "ls: unknown option -%c\n", c)
					return 1
				}
			}
			continue
		}
		paths = append(paths, a)
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}

	code := 0
	for i, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ls: %s: %v\n", p, shortErr(err))
			code = 1
			continue
		}
		if len(paths) > 1 {
			if i > 0 {
				fmt.Println()
			}
			fmt.Printf("%s:\n", p)
		}
		if !fi.IsDir() || o.dirOnly {
			printEntry(os.Stdout, p, fi, o)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ls: %s: %v\n", p, shortErr(err))
			code = 1
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !o.all && strings.HasPrefix(e.Name(), ".") {
				continue
			}
			names = append(names, e.Name())
		}
		sort.Strings(names)
		if o.reverse {
			for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
				names[i], names[j] = names[j], names[i]
			}
		}
		for _, n := range names {
			full := filepath.Join(p, n)
			fi, err := os.Lstat(full)
			if err != nil {
				continue
			}
			printEntry(os.Stdout, full, fi, o)
		}
	}
	return code
}

func printEntry(w io.Writer, path string, fi os.FileInfo, o lsOpts) {
	name := filepath.Base(path)
	if path == "." || path == "/" {
		name = path
	}
	if o.long && fi.Mode()&os.ModeSymlink != 0 {
		target, _ := os.Readlink(path)
		fmt.Fprintf(w, "%s %d %s %s %s %s -> %s\n",
			modeString(fi), nlink(fi), ownerName(fi, true), ownerName(fi, false),
			sizeString(fi.Size(), o.human), name, target)
		return
	}
	if o.long {
		fmt.Fprintf(w, "%s %d %s %s %s %s\n",
			modeString(fi), nlink(fi), ownerName(fi, true), ownerName(fi, false),
			sizeString(fi.Size(), o.human), name)
		return
	}
	fmt.Fprintln(w, lsPaint(fi, name))
}

// lsPaint colours names the way a terminal user expects, and stays out of the
// way when the output is a pipe: `ls | wc -l` must not count escape codes.
func lsPaint(fi os.FileInfo, name string) string {
	if !isTTY(os.Stdout) || os.Getenv("NO_COLOR") != "" || name == "." || name == "/" {
		return name
	}
	const reset = "\x1b[0m"
	switch m := fi.Mode(); {
	case m&os.ModeSymlink != 0:
		return "\x1b[1;36m" + name + reset
	case m.IsDir():
		return "\x1b[1;34m" + name + reset
	case m&os.ModeNamedPipe != 0:
		return "\x1b[33m" + name + reset
	case m&os.ModeSocket != 0:
		return "\x1b[35m" + name + reset
	case m&os.ModeDevice != 0:
		return "\x1b[1;33m" + name + reset
	case m&0o111 != 0:
		return "\x1b[1;32m" + name + reset
	}
	return name
}

func nlink(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

func sizeString(n int64, human bool) string {
	if !human {
		return strconv.FormatInt(n, 10)
	}
	units := []string{"B", "K", "M", "G", "T"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d%s", n, units[0])
	}
	return fmt.Sprintf("%.1f%s", f, units[i])
}

func modeString(fi os.FileInfo) string {
	m := fi.Mode()
	b := []byte("----------")
	switch {
	case m.IsDir():
		b[0] = 'd'
	case m&os.ModeSymlink != 0:
		b[0] = 'l'
	case m&os.ModeDevice != 0:
		b[0] = 'c'
	}
	perm := m.Perm()
	for i, bit := range []os.FileMode{0400, 0200, 0100, 0040, 0020, 0010, 0004, 0002, 0001} {
		if perm&bit != 0 {
			switch i % 3 {
			case 0:
				b[1+i] = 'r'
			case 1:
				b[1+i] = 'w'
			case 2:
				b[1+i] = 'x'
			}
		}
	}
	return string(b)
}

func cmdCat(args []string) int {
	if len(args) == 0 {
		return copyStdin(os.Stdout)
	}
	code := 0
	for _, p := range args {
		if p == "-" {
			copyStdin(os.Stdout)
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cat: %s: %v\n", p, shortErr(err))
			code = 1
			continue
		}
		if _, err := io.Copy(os.Stdout, f); err != nil {
			code = 1
		}
		f.Close()
	}
	return code
}

func copyStdin(w io.Writer) int {
	if _, err := io.Copy(w, os.Stdin); err != nil {
		return 1
	}
	return 0
}

func cmdCp(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cp [-r] src... dst")
		return 1
	}
	recursive := false
	var rest []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 && !strings.HasPrefix(a, "--") {
			// combined flags: -r, -R, -a recurse; -p/-Z/-f/-v are accepted and
			// have no extra meaning here (no SELinux labels to carry)
			if strings.ContainsAny(a[1:], "rRa") {
				recursive = true
			}
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cp [-r] src... dst")
		return 1
	}
	dst := rest[len(rest)-1]
	srcs := rest[:len(rest)-1]
	code := 0
	for _, src := range srcs {
		if err := copyPath(src, dst, recursive); err != nil {
			fmt.Fprintf(os.Stderr, "cp: %v\n", err)
			code = 1
		}
	}
	return code
}

func copyPath(src, dst string, recursive bool) error {
	fi, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	target := dst
	if di, err := os.Stat(dst); err == nil && di.IsDir() {
		target = filepath.Join(dst, filepath.Base(src))
	}
	if fi.IsDir() {
		if !recursive {
			return fmt.Errorf("%s is a directory (use -r)", src)
		}
		if err := os.MkdirAll(target, fi.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPath(filepath.Join(src, e.Name()), target, true); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func cmdMv(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mv src... dst")
		return 1
	}
	var rest []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 && !strings.HasPrefix(a, "--") {
			continue // -Z/-f/-v/-n: nothing extra to do here
		}
		rest = append(rest, a)
	}
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mv src... dst")
		return 1
	}
	dst := rest[len(rest)-1]
	code := 0
	for _, src := range rest[:len(rest)-1] {
		target := dst
		if di, err := os.Stat(dst); err == nil && di.IsDir() {
			target = filepath.Join(dst, filepath.Base(src))
		}
		if err := os.Rename(src, target); err != nil {
			// cross-device: fall back to copy + remove
			if err2 := copyPath(src, target, true); err2 == nil {
				os.RemoveAll(src)
				continue
			}
			fmt.Fprintf(os.Stderr, "mv: %v\n", err)
			code = 1
		}
	}
	return code
}

func cmdRm(args []string) int {
	recursive, force := false, false
	var rest []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for _, c := range a[1:] {
				switch c {
				case 'r', 'R':
					recursive = true
				case 'f':
					force = true
				default:
					fmt.Fprintf(os.Stderr, "rm: unknown option -%c\n", c)
					return 1
				}
			}
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		if force {
			return 0
		}
		fmt.Fprintln(os.Stderr, "usage: rm [-rf] path...")
		return 1
	}
	code := 0
	for _, p := range rest {
		fi, err := os.Lstat(p)
		if err != nil {
			if !force {
				fmt.Fprintf(os.Stderr, "rm: %s: %v\n", p, shortErr(err))
				code = 1
			}
			continue
		}
		if fi.IsDir() {
			if !recursive {
				fmt.Fprintf(os.Stderr, "rm: %s: is a directory\n", p)
				code = 1
				continue
			}
			if err := os.RemoveAll(p); err != nil {
				fmt.Fprintf(os.Stderr, "rm: %v\n", err)
				code = 1
			}
			continue
		}
		if err := os.Remove(p); err != nil {
			fmt.Fprintf(os.Stderr, "rm: %v\n", err)
			code = 1
		}
	}
	return code
}

func cmdMkdir(args []string) int {
	parents := false
	var rest []string
	for _, a := range args {
		if a == "-p" {
			parents = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: mkdir [-p] dir...")
		return 1
	}
	code := 0
	for _, d := range rest {
		var err error
		if parents {
			err = os.MkdirAll(d, 0755)
		} else {
			err = os.Mkdir(d, 0755)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "mkdir: %v\n", err)
			code = 1
		}
	}
	return code
}

func cmdRmdir(args []string) int {
	code := 0
	for _, d := range args {
		if err := os.Remove(d); err != nil {
			fmt.Fprintf(os.Stderr, "rmdir: %v\n", err)
			code = 1
		}
	}
	return code
}

func cmdLn(args []string) int {
	symlink, force := false, false
	var rest []string
	for _, a := range args {
		switch a {
		case "-s":
			symlink = true
		case "-f":
			force = true
		case "-sf", "-fs":
			symlink, force = true, true
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 2 {
		fmt.Fprintln(os.Stderr, "usage: ln [-s] [-f] target link")
		return 1
	}
	if force {
		os.Remove(rest[1])
	}
	var err error
	if symlink {
		err = os.Symlink(rest[0], rest[1])
	} else {
		err = os.Link(rest[0], rest[1])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ln: %v\n", err)
		return 1
	}
	return 0
}

func cmdChmod(args []string) int {
	ref := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--reference="):
			ref = a[len("--reference="):]
		case a == "--reference" && i+1 < len(args):
			ref = args[i+1]
			i++
		case strings.HasPrefix(a, "-") && len(a) > 1 && !strings.ContainsAny(a[1:], "01234567rwxXstugoa+-="):
			// -R/-v/-Z and friends: accepted, behaviour unchanged
		default:
			rest = append(rest, a)
		}
	}
	var mode os.FileMode
	var err error
	if ref != "" {
		fi, e := os.Lstat(ref)
		if e != nil {
			fmt.Fprintf(os.Stderr, "chmod: %v\n", e)
			return 1
		}
		mode = fi.Mode().Perm()
		if len(rest) < 1 {
			fmt.Fprintln(os.Stderr, "usage: chmod --reference=FILE path...")
			return 1
		}
	} else {
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "usage: chmod MODE path...")
			return 1
		}
		mode, err = parseMode(rest[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "chmod: %v\n", err)
			return 1
		}
		rest = rest[1:]
	}
	code := 0
	for _, p := range rest {
		if err := os.Chmod(p, mode); err != nil {
			fmt.Fprintf(os.Stderr, "chmod: %v\n", err)
			code = 1
		}
	}
	return code
}

func parseMode(s string) (os.FileMode, error) {
	if len(s) == 3 || len(s) == 4 {
		if v, err := strconv.ParseUint(s, 8, 32); err == nil {
			return os.FileMode(v), nil
		}
	}
	return 0, fmt.Errorf("bad mode %q", s)
}

func cmdTouch(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: touch file...")
		return 1
	}
	code := 0
	for _, p := range args {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "touch: %v\n", err)
			code = 1
			continue
		}
		f.Close()
	}
	return code
}

func openInputs(args []string) ([]io.Reader, func(), int) {
	var readers []io.Reader
	var closers []*os.File
	if len(args) == 0 {
		readers = append(readers, os.Stdin)
	} else {
		for _, p := range args {
			f, err := os.Open(p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				continue
			}
			closers = append(closers, f)
			readers = append(readers, f)
		}
	}
	cleanup := func() {
		for _, f := range closers {
			f.Close()
		}
	}
	return readers, cleanup, 0
}

func cmdHead(args []string) int {
	n := 10
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-n" && i+1 < len(args) {
			if v, err := strconv.Atoi(args[i+1]); err == nil {
				n = v
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if v, err := strconv.Atoi(a[1:]); err == nil {
				n = v
			}
			continue
		}
		files = append(files, a)
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for i := 0; i < n && sc.Scan(); i++ {
			fmt.Println(sc.Text())
		}
	}
	return 0
}

func cmdTail(args []string) int {
	n := 10
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-n" && i+1 < len(args) {
			if v, err := strconv.Atoi(args[i+1]); err == nil {
				n = v
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if v, err := strconv.Atoi(a[1:]); err == nil {
				n = v
			}
			continue
		}
		files = append(files, a)
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		ring := make([]string, 0, n)
		for sc.Scan() {
			if len(ring) < n {
				ring = append(ring, sc.Text())
			} else {
				copy(ring, ring[1:])
				ring[len(ring)-1] = sc.Text()
			}
		}
		for _, l := range ring {
			fmt.Println(l)
		}
	}
	return 0
}

func cmdWc(args []string) int {
	countLines, countWords, countBytes := false, false, false
	var files []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for _, c := range a[1:] {
				switch c {
				case 'l':
					countLines = true
				case 'w':
					countWords = true
				case 'c':
					countBytes = true
				default:
					fmt.Fprintf(os.Stderr, "wc: unknown option -%c\n", c)
					return 1
				}
			}
			continue
		}
		files = append(files, a)
	}
	if !countLines && !countWords && !countBytes {
		countLines, countWords, countBytes = true, true, true
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	for i, r := range readers {
		data, err := io.ReadAll(r)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wc: %v\n", err)
			return 1
		}
		name := ""
		if len(files) > 0 && i < len(files) {
			name = files[i]
		}
		lines := strings.Count(string(data), "\n")
		words := len(strings.Fields(string(data)))
		var parts []string
		if countLines {
			parts = append(parts, strconv.Itoa(lines))
		}
		if countWords {
			parts = append(parts, strconv.Itoa(words))
		}
		if countBytes {
			parts = append(parts, strconv.Itoa(len(data)))
		}
		out := strings.Join(parts, " ")
		if name != "" {
			out += " " + name
		}
		fmt.Println(out)
	}
	return 0
}

func shortErr(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func ownerName(fi os.FileInfo, uid bool) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "-"
	}
	if uid {
		return uidName(int(st.Uid))
	}
	return gidName(int(st.Gid))
}
