package main

// text applets

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func cmdGrep(args []string) int {
	ignoreCase, invert, count, lineNo, onlyMatch := false, false, false, false, false
	quiet, fixed := false, false
	var rest, pats []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 && !strings.HasPrefix(a, "--") {
			for _, c := range a[1:] {
				switch c {
				case 'i':
					ignoreCase = true
				case 'v':
					invert = true
				case 'c':
					count = true
				case 'n':
					lineNo = true
				case 'o':
					onlyMatch = true
				case 'q':
					quiet = true
				case 'E', 's', 'h', 'H':
					// extended regexp is what we speak anyway; the rest are cosmetic
				case 'F':
					fixed = true
				case 'e':
					if i+1 >= len(args) {
						fmt.Fprintln(os.Stderr, "grep: option requires an argument -- e")
						return 2
					}
					i++
					pats = append(pats, args[i])
				default:
					fmt.Fprintf(os.Stderr, "grep: unknown option -%c\n", c)
					return 2
				}
			}
			continue
		}
		rest = append(rest, a)
	}
	if len(pats) > 0 {
		rest = append(pats, rest...)
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: grep [-ivcnoEFqs] pattern [file...]")
		return 2
	}
	pattern := rest[0]
	npats := len(pats)
	if npats < 1 {
		npats = 1
	}
	if npats > 1 {
		quoted := make([]string, 0, npats)
		for _, p := range rest[:npats] {
			if fixed {
				p = regexp.QuoteMeta(p)
			}
			quoted = append(quoted, p)
		}
		pattern = "(?:" + strings.Join(quoted, "|") + ")"
		rest = rest[npats:]
	} else {
		rest = rest[1:]
		if fixed {
			pattern = regexp.QuoteMeta(pattern)
		}
	}
	pat := pattern
	if ignoreCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		fmt.Fprintf(os.Stderr, "grep: %v\n", err)
		return 2
	}

	readers, cleanup, _ := openInputs(rest)
	defer cleanup()

	matchedAny := false
	multi := len(rest) > 1
	for i, r := range readers {
		name := ""
		if multi && i < len(rest) {
			name = rest[i] + ":"
		}
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		hits := 0
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			ok := re.MatchString(text)
			if invert {
				ok = !ok
			}
			if !ok {
				continue
			}
			hits++
			if quiet {
				matchedAny = true
				return 0
			}
			if onlyMatch {
				for _, m := range re.FindAllString(text, -1) {
					fmt.Println(name + m)
				}
				continue
			}
			if count {
				continue
			}
			prefix := name
			if lineNo {
				prefix += strconv.Itoa(line) + ":"
			}
			fmt.Println(prefix + text)
		}
		if hits > 0 {
			matchedAny = true
		}
		if count {
			fmt.Printf("%s%d\n", name, hits)
		}
	}
	if matchedAny {
		return 0
	}
	return 1
}

func readAllLineText(r interface{ Read([]byte) (int, error) }) string {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return string(buf)
}

func cmdSort(args []string) int {
	reverse, numeric, unique := false, false, false
	var files []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for _, c := range a[1:] {
				switch c {
				case 'r':
					reverse = true
				case 'n':
					numeric = true
				case 'u':
					unique = true
				default:
					fmt.Fprintf(os.Stderr, "sort: unknown option -%c\n", c)
					return 1
				}
			}
			continue
		}
		files = append(files, a)
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	var lines []string
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
	}
	less := func(a, b string) bool { return a < b }
	if numeric {
		less = func(a, b string) bool {
			fa, _ := strconv.ParseFloat(strings.Fields(a + " ")[0], 64)
			fb, _ := strconv.ParseFloat(strings.Fields(b + " ")[0], 64)
			return fa < fb
		}
	}
	sort.SliceStable(lines, func(i, j int) bool {
		if reverse {
			return less(lines[j], lines[i])
		}
		return less(lines[i], lines[j])
	})
	prev := ""
	for i, l := range lines {
		if unique && i > 0 && l == prev {
			continue
		}
		fmt.Println(l)
		prev = l
	}
	return 0
}

func cmdUniq(args []string) int {
	count := false
	var files []string
	for _, a := range args {
		switch a {
		case "-c":
			count = true
		case "-d", "-u":
			// accepted but treated as plain pass-through
		default:
			files = append(files, a)
		}
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		prev := ""
		n := 0
		flush := func() {
			if n == 0 {
				return
			}
			if count {
				fmt.Printf("%7d %s\n", n, prev)
			} else {
				fmt.Println(prev)
			}
		}
		for sc.Scan() {
			l := sc.Text()
			if n > 0 && l == prev {
				n++
				continue
			}
			flush()
			prev, n = l, 1
		}
		flush()
	}
	return 0
}

func cmdTr(args []string) int {
	deleteMode, squeeze := false, false
	var rest []string
	for _, a := range args {
		switch a {
		case "-d":
			deleteMode = true
		case "-s":
			squeeze = true
		case "-ds", "-sd":
			deleteMode, squeeze = true, true
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: tr [-d] [-s] set1 [set2]")
		return 1
	}
	set1 := expandSet(rest[0])
	data := readAllLineText(os.Stdin)
	drop := map[rune]bool{}
	for _, c := range set1 {
		drop[c] = true
	}
	var b strings.Builder
	var prev rune
	first := true
	for _, c := range data {
		if deleteMode && drop[c] {
			continue
		}
		if !deleteMode && len(rest) > 1 {
			idx := strings.IndexRune(set1, c)
			if idx >= 0 {
				set2 := []rune(expandSet(rest[1]))
				if idx < len(set2) {
					c = set2[idx]
				} else if len(set2) > 0 {
					c = set2[len(set2)-1]
				}
			}
		}
		if squeeze && !first && c == prev {
			continue
		}
		b.WriteRune(c)
		prev, first = c, false
	}
	fmt.Print(b.String())
	return 0
}

// expandSet understands the basic escapes and a-z ranges.
func expandSet(s string) string {
	var out []rune
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '\\' && i+1 < len(rs) {
			i++
			switch rs[i] {
			case 'n':
				out = append(out, '\n')
			case 't':
				out = append(out, '\t')
			case 'r':
				out = append(out, '\r')
			default:
				out = append(out, rs[i])
			}
			continue
		}
		if i+2 < len(rs) && rs[i+1] == '-' {
			for c := rs[i]; c <= rs[i+2]; c++ {
				out = append(out, c)
			}
			i += 2
			continue
		}
		out = append(out, rs[i])
	}
	return string(out)
}

func cmdCut(args []string) int {
	delim := "\t"
	fields := ""
	chars := ""
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-d" && i+1 < len(args):
			delim = args[i+1]
			i++
		case strings.HasPrefix(a, "-d"):
			delim = a[2:]
		case a == "-f" && i+1 < len(args):
			fields = args[i+1]
			i++
		case strings.HasPrefix(a, "-f"):
			fields = a[2:]
		case a == "-c" && i+1 < len(args):
			chars = args[i+1]
			i++
		case strings.HasPrefix(a, "-c"):
			chars = a[2:]
		default:
			files = append(files, a)
		}
	}
	readers, cleanup, _ := openInputs(files)
	defer cleanup()
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if chars != "" {
				idx, _ := strconv.Atoi(strings.Split(chars, "-")[0])
				if idx > 0 && idx <= len(line) {
					fmt.Println(string(line[idx-1]))
				} else {
					fmt.Println()
				}
				continue
			}
			parts := strings.Split(line, delim)
			idx, _ := strconv.Atoi(strings.Split(fields, ",")[0])
			if idx > 0 && idx <= len(parts) {
				fmt.Println(parts[idx-1])
			} else {
				fmt.Println()
			}
		}
	}
	return 0
}
