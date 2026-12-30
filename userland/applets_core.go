package main

// core applets: the small ones that mostly just write to stdout

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func cmdEcho(args []string) int {
	newline := true
	if len(args) > 0 && args[0] == "-n" {
		newline = false
		args = args[1:]
	}
	fmt.Print(strings.Join(args, " "))
	if newline {
		fmt.Print("\n")
	}
	return 0
}

func cmdPrintf(args []string) int {
	if len(args) == 0 {
		return 1
	}
	format := args[0]
	rest := args[1:]
	// bash semantics: reuse the format until every argument is consumed, but
	// run it exactly once when the format consumes nothing
	var b strings.Builder
	for {
		out, err := printfFormat(format, rest)
		if err != nil {
			fmt.Fprintf(os.Stderr, "printf: %v\n", err)
			return 1
		}
		b.WriteString(out)
		n := printfConsumed(format)
		if n == 0 || n >= len(rest) {
			break
		}
		rest = rest[n:]
	}
	fmt.Print(b.String())
	return 0
}

// printfConsumed counts the arguments one pass of the format consumes.
func printfConsumed(format string) int {
	n := 0
	for i := 0; i < len(format); i++ {
		if format[i] == '\\' {
			i++
			continue
		}
		if format[i] != '%' || i+1 >= len(format) {
			continue
		}
		i++
		if format[i] != '%' {
			n++
		}
	}
	return n
}

// printfFormat handles the handful of verbs we care about: %s %d %c %q %%.
func printfFormat(format string, args []string) (string, error) {
	var b strings.Builder
	ai := 0
	next := func() string {
		if ai < len(args) {
			s := args[ai]
			ai++
			return s
		}
		return ""
	}
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c == '\\' && i+1 < len(format) {
			i++
			switch format[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '\\':
				b.WriteByte('\\')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(format[i])
			}
			continue
		}
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(format) {
			b.WriteByte('%')
			continue
		}
		i++
		switch format[i] {
		case 's':
			b.WriteString(next())
		case 'd':
			n, err := strconv.ParseInt(strings.TrimSpace(next()), 10, 64)
			if err != nil {
				n = 0
			}
			b.WriteString(strconv.FormatInt(n, 10))
		case 'c':
			s := next()
			if s != "" {
				b.WriteByte(s[0])
			}
		case 'q':
			b.WriteString(strconv.Quote(next()))
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(format[i])
		}
	}
	return b.String(), nil
}

func cmdPwd(args []string) int {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pwd: %v\n", err)
		return 1
	}
	fmt.Println(wd)
	return 0
}

func cmdTrue(args []string) int  { return 0 }
func cmdFalse(args []string) int { return 1 }

func cmdYes(args []string) int {
	s := "y"
	if len(args) > 0 {
		s = strings.Join(args, " ")
	}
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	for {
		if _, err := fmt.Fprintln(w, s); err != nil {
			return 0
		}
	}
}

func cmdBasename(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: basename path [suffix]")
		return 1
	}
	base := filepath.Base(args[0])
	if len(args) > 1 {
		base = strings.TrimSuffix(base, args[1])
	}
	fmt.Println(base)
	return 0
}

func cmdDirname(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: dirname path")
		return 1
	}
	d := filepath.Dir(args[0])
	if d == "" {
		d = "."
	}
	fmt.Println(d)
	return 0
}

func cmdSeq(args []string) int {
	from, to, step := 1, 0, 1
	var nums []int
	for _, a := range args {
		n, err := strconv.Atoi(a)
		if err != nil {
			fmt.Fprintf(os.Stderr, "seq: %q is not a number\n", a)
			return 1
		}
		nums = append(nums, n)
	}
	switch len(nums) {
	case 1:
		to = nums[0]
	case 2:
		from, to = nums[0], nums[1]
	case 3:
		from, step, to = nums[0], nums[1], nums[2]
	default:
		fmt.Fprintln(os.Stderr, "usage: seq [first [step]] last")
		return 1
	}
	if step == 0 {
		fmt.Fprintln(os.Stderr, "seq: step must not be zero")
		return 1
	}
	for v := from; (step > 0 && v <= to) || (step < 0 && v >= to); v += step {
		fmt.Println(v)
	}
	return 0
}

func cmdSleep(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: sleep seconds")
		return 1
	}
	total := 0.0
	for _, a := range args {
		f, err := strconv.ParseFloat(a, 64)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sleep: bad duration %q\n", a)
			return 1
		}
		total += f
	}
	time.Sleep(time.Duration(total * float64(time.Second)))
	return 0
}

func cmdSync(args []string) int {
	syscall.Sync()
	return 0
}

func cmdEnv(args []string) int {
	// `env FOO=bar cmd args...` runs cmd, otherwise dump the environment
	i := 0
	for i < len(args) && strings.Contains(args[i], "=") {
		kv := strings.SplitN(args[i], "=", 2)
		os.Setenv(kv[0], kv[1])
		i++
	}
	if i < len(args) {
		return runExternal(args[i:], false)
	}
	for _, e := range os.Environ() {
		fmt.Println(e)
	}
	return 0
}

func cmdWhich(args []string) int {
	code := 0
	for _, name := range args {
		if p, err := lookPath(name); err == nil {
			fmt.Println(p)
		} else {
			code = 1
		}
	}
	return code
}

func cmdId(args []string) int {
	g, _ := os.Getgroups()
	fmt.Printf("uid=%d gid=%d groups=%v\n", os.Getuid(), os.Getgid(), g)
	return 0
}

func cmdWhoami(args []string) int {
	if u := os.Getenv("USER"); u != "" {
		fmt.Println(u)
		return 0
	}
	if os.Getuid() == 0 {
		fmt.Println("root")
		return 0
	}
	fmt.Println(uidName(os.Getuid()))
	return 0
}

func cmdUname(args []string) int {
	var uts syscall.Utsname
	syscall.Uname(&uts)
	if len(args) > 0 {
		switch args[0] {
		case "-m":
			fmt.Println(toString(uts.Machine[:]))
			return 0
		case "-r":
			fmt.Println(toString(uts.Release[:]))
			return 0
		case "-s":
			fmt.Println(toString(uts.Sysname[:]))
			return 0
		case "-a":
		default:
			fmt.Fprintf(os.Stderr, "uname: unknown option %q\n", args[0])
			return 1
		}
	}
	if len(args) > 0 && args[0] == "-a" {
		fmt.Printf("%s %s %s %s\n",
			toString(uts.Sysname[:]), toString(uts.Nodename[:]),
			toString(uts.Release[:]), toString(uts.Machine[:]))
		return 0
	}
	fmt.Println(toString(uts.Sysname[:]))
	return 0
}

func cmdHostname(args []string) int {
	// -F file reads the name from a file, like busybox/hostname
	if len(args) >= 2 && args[0] == "-F" {
		b, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "hostname: %v\n", err)
			return 1
		}
		name := strings.TrimSpace(string(b))
		if err := syscall.Sethostname([]byte(name)); err != nil {
			fmt.Fprintf(os.Stderr, "hostname: %v\n", err)
			return 1
		}
		return 0
	}
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err != nil {
		fmt.Fprintf(os.Stderr, "hostname: %v\n", err)
		return 1
	}
	fmt.Println(toString(uts.Nodename[:]))
	return 0
}

func cmdDate(args []string) int {
	if len(args) > 0 && (args[0] == "-u" || args[0] == "--utc") {
		fmt.Println(time.Now().UTC().Format("Mon Jan _2 15:04:05 UTC 2006"))
		return 0
	}
	if len(args) > 0 && args[0] == "+%s" {
		fmt.Println(time.Now().Unix())
		return 0
	}
	fmt.Println(time.Now().Format("Mon Jan _2 15:04:05 MST 2006"))
	return 0
}

func cmdClear(args []string) int {
	fmt.Print("\033[H\033[2J")
	return 0
}

func cmdTee(args []string) int {
	appendMode := false
	var files []string
	for _, a := range args {
		if a == "-a" {
			appendMode = true
			continue
		}
		files = append(files, a)
	}
	writers := []io.Writer{os.Stdout}
	var opened []*os.File
	for _, f := range files {
		flag := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flag |= os.O_APPEND
		} else {
			flag |= os.O_TRUNC
		}
		fh, err := os.OpenFile(f, flag, 0644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tee: %v\n", err)
			return 1
		}
		opened = append(opened, fh)
		writers = append(writers, fh)
	}
	_, err := io.Copy(io.MultiWriter(writers...), os.Stdin)
	for _, fh := range opened {
		fh.Close()
	}
	if err != nil {
		return 1
	}
	return 0
}
