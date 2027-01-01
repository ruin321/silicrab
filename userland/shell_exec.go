package main

// shell execution: run the AST built by shell_parse.go

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type shell struct {
	interactive bool
	last        int
	exitNow     bool
	exitCode    int

	args     []string
	zero     string
	curIn    io.Reader
	curOut   io.Writer
	curErr   io.Writer
	heredocs []heredocBody
	funcs    map[string]node
	jobs     []*bgJob
	traps    map[string]string
	loop     int
	brk      int
	cont     int
	inFunc   int
	retNow   bool
	retCode  int
}

type bgJob struct {
	pid int
	cmd string
	c   *exec.Cmd
}

func cmdShell(args []string) int {
	sh := &shell{funcs: map[string]node{}, traps: map[string]string{}}

	command := ""
	script := ""
	var post []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		// everything after the script name (or after -c CMD) belongs to the
		// script, even when it looks like an option: `sh script.sh --install x`
		// must give the script --install, not swallow it here
		if script != "" || command != "" {
			post = append(post, a)
			continue
		}
		switch {
		case a == "-c" && i+1 < len(args):
			command = args[i+1]
			i++
		case a == "-l" || a == "--login":
			sourceFile(sh, "/etc/profile")
		case a == "-i":
			sh.interactive = true
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// ignore -e/-x and friends
		default:
			script = a
		}
	}

	if command != "" {
		// `sh -c cmd name arg...`: the first word after the command is $0
		if len(post) > 0 {
			sh.zero = post[0]
			sh.args = append([]string{}, post[1:]...)
		}
		code := sh.runString(command)
		sh.runExitTrap()
		return code
	}
	if script != "" {
		// `sh script.sh a b`: $0 is the script, $1.. are the arguments
		sh.zero = script
		sh.args = post
		code := sh.runFile(script)
		sh.runExitTrap()
		return code
	}
	if isTTY(os.Stdin) {
		sh.interactive = true
		signal.Ignore(os.Interrupt)
		// SX_NO_PROFILE skips the rc files: a test, or a rescue session on a
		// machine whose profile is not something this shell can run
		if os.Getenv("SX_NO_PROFILE") == "" {
			sourceFile(sh, "/etc/profile")
			if home := os.Getenv("HOME"); home != "" {
				sourceFile(sh, filepath.Join(home, ".sxrc"))
			}
		}
		sh.repl()
		return sh.last
	}
	return sh.runReader(os.Stdin)
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// readLineRaw reads one line byte by byte, so a following read() in the same
// script does not lose bytes behind a buffer. With raw unset a backslash at end
// of line continues to the next line.
func readLineRaw(in io.Reader, raw bool) (line string, eof bool, ok bool) {
	buf := make([]byte, 1)
	var b strings.Builder
	for {
		n, err := in.Read(buf)
		if n == 0 || err != nil {
			// end of input: the last unterminated line is still data
			return b.String(), true, b.Len() > 0
		}
		c := buf[0]
		if c == 0x0a {
			return b.String(), false, true
		}
		if c == '\\' && !raw {
			m, err2 := in.Read(buf)
			if m == 0 || err2 != nil {
				b.WriteByte('\\')
				return b.String(), true, true
			}
			if buf[0] == 0x0a {
				continue // backslash-newline: line continues
			}
			b.WriteByte(buf[0])
			continue
		}
		b.WriteByte(c)
	}
}

// endsWithContinuation reports whether a line ends with an odd number of
// backslashes, which asks for the next line to be joined onto it.
func endsWithContinuation(line string) bool {
	n := 0
	for i := len(line) - 1; i >= 0 && line[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// storeReadFields splits line on $IFS and assigns the names. The last name keeps
// whatever is left over, separators included.
func storeReadFields(names []string, line string) bool {
	if len(names) == 0 {
		names = []string{"REPLY"}
	}
	ifs, set := os.LookupEnv("IFS")
	if !set {
		ifs = " \t\n"
	}
	if ifs == "" {
		os.Setenv(names[0], line)
		for _, n := range names[1:] {
			os.Setenv(n, "")
		}
		return true
	}
	seps := ifs
	var fields []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if strings.IndexByte(seps, c) >= 0 {
			if c == ' ' || c == '\t' || c == '\n' {
				// whitespace separators collapse and leading ones are skipped
				if cur.Len() > 0 {
					fields = append(fields, cur.String())
					cur.Reset()
				}
				continue
			}
			fields = append(fields, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		fields = append(fields, cur.String())
	}
	for i, n := range names {
		if i == len(names)-1 {
			if i < len(fields) {
				os.Setenv(n, strings.Join(fields[i:], string(seps[0])))
			} else {
				os.Setenv(n, "")
			}
			break
		}
		if i < len(fields) {
			os.Setenv(n, fields[i])
		} else {
			os.Setenv(n, "")
		}
	}
	return true
}

// setTrap records a trap action. EXIT is the one we can honour, so it is run
// when the script ends; other signals are remembered only so `trap` can list
// them, and the shell does not pretend to handle them.
func (sh *shell) setTrap(sig, act string) {
	if act == "-" || act == "" {
		delete(sh.traps, sig)
		return
	}
	sh.traps[sig] = act
}

// runExitTrap runs the EXIT trap once, if there is one.
func (sh *shell) runExitTrap() {
	act, ok := sh.traps["EXIT"]
	if !ok {
		return
	}
	delete(sh.traps, "EXIT")
	sh.runString(act)
}

func (sh *shell) runFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	src := stripShebang(string(data))
	p := newParser(src, sh)
	lst, err := p.parseProgram()
	if err != nil {
		// name the file: "sh: unexpected ( near line 52" tells you nothing about
		// which profile fragment is broken
		fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
		return 2
	}
	return sh.execList(lst)
}

func (sh *shell) repl() {
	if !isTTY(os.Stdin) {
		// pipes and scripts: no cursor to move, so the plain reader is right
		r := newLineReader(os.Stdin)
		for {
			line, err := r.readLine()
			if err != nil && line == "" {
				return
			}
			sh.last = sh.runString(strings.TrimRight(line, "\n"))
			if sh.exitNow {
				return
			}
			if err != nil {
				return
			}
		}
	}
	t := newTerm(os.Stdin, os.Stdout)
	hist := loadHistory()
	for {
		e := newEditor(t, sh.prompt())
		e.hist = hist
		e.hidx = len(hist)
		line, code, err := e.readLine()
		if code == -1 {
			sh.last = 130
			continue
		}
		if err != nil && line == "" {
			fmt.Println()
			return
		}
		// A trailing backslash continues the command on the next line, the same
		// way a script does (readLineRaw handles that there). Without this a
		// command pasted from a README - `scrab repo add ... \
		//   --type deb ...` - runs truncated and the continuation line is taken
		// for a command of its own.
		for endsWithContinuation(line) {
			e2 := newEditor(t, "> ")
			e2.hist = hist
			e2.hidx = len(hist)
			next, c2, err2 := e2.readLine()
			if c2 == -1 {
				line = ""
				break
			}
			line = line[:len(line)-1] + next
			if err2 != nil && next == "" {
				break
			}
		}
		if strings.TrimSpace(line) != "" {
			hist = appendHistory(hist, line)
		}
		sh.last = sh.runString(line)
		if sh.exitNow {
			return
		}
		if err != nil {
			return
		}
	}
}

func (sh *shell) prompt() string {
	if p := os.Getenv("PS1"); p != "" {
		return expandPrompt(p)
	}
	wd, _ := os.Getwd()
	if home := os.Getenv("HOME"); home != "" && strings.HasPrefix(wd, home) {
		wd = "~" + strings.TrimPrefix(wd, home)
	}
	// The hostname is read, not hardcoded: an installed system that says
	// silicon in /etc/hostname has to say silicon here too.
	host, _ := os.Hostname()
	if host == "" {
		host = "silicrab"
	}
	// SiC palette: amber for the machine, a cool blue path, and a sign that
	// says at a glance whether you are root. The name is bold so the eye can
	// skip it; the path is the part you actually read.
	if os.Getuid() == 0 {
		return "\x1b[1;38;5;180m" + host + "\x1b[0m \x1b[38;5;111m" + wd + "\x1b[0m \x1b[1;31m#\x1b[0m "
	}
	return "\x1b[1;38;5;180m" + host + "\x1b[0m \x1b[38;5;111m" + wd + "\x1b[0m \x1b[1;32m$\x1b[0m "
}

func (sh *shell) runReader(r io.Reader) int {
	data, err := io.ReadAll(r)
	if err != nil {
		return 1
	}
	return sh.runString(string(data))
}

func (sh *shell) runString(src string) int {
	src = stripShebang(src)
	p := newParser(src, sh)
	lst, err := p.parseProgram()
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 2
	}
	return sh.execList(lst)
}

func stripShebang(src string) string {
	if strings.HasPrefix(src, "#!") {
		if nl := strings.IndexByte(src, '\n'); nl >= 0 {
			return src[nl+1:]
		}
		return ""
	}
	return src
}

func sourceFile(sh *shell, path string) {
	if _, err := os.Stat(path); err == nil {
		sh.runFile(path)
	}
}

// ---- execution ----

func (sh *shell) execList(l *listNode) int {
	if l == nil {
		return 0
	}
	code := 0
	for i, ao := range l.items {
		if i < len(l.bg) && l.bg[i] {
			if c := sh.tryBackground(ao); c >= 0 {
				code = c
				sh.last = code
				continue
			}
		}
		code = sh.execAndOr(ao)
		sh.last = code
		if sh.exitNow || sh.retNow {
			return code
		}
		if sh.brk > 0 || sh.cont > 0 {
			return code
		}
	}
	return code
}

// tryBackground launches a plain external pipeline in the background.
func (sh *shell) tryBackground(ao *andOrNode) int {
	if len(ao.rest) > 0 || ao.first == nil || len(ao.first.cmds) != 1 {
		fmt.Fprintln(os.Stderr, "sh: background execution is limited to simple commands")
		return 0
	}
	cmd := ao.first.cmds[0]
	if cmd.comp != nil || len(cmd.words) == 0 {
		fmt.Fprintln(os.Stderr, "sh: background execution is limited to simple commands")
		return 0
	}
	argv, err := sh.expandWords(cmd.words)
	if err != nil {
		return 2
	}
	assignEnv, argv := applyAssignments(argv)
	if len(argv) == 0 {
		return 2
	}
	c, err := buildCmd(argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	c.Env = append(os.Environ(), assignEnv...)
	applyRedirs(c, cmd.redirs, sh)
	if err := c.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 126
	}
	sh.jobs = append(sh.jobs, &bgJob{pid: c.Process.Pid, cmd: strings.Join(argv, " "), c: c})
	fmt.Printf("[%d] %d\n", len(sh.jobs), c.Process.Pid)
	go c.Wait()
	return 0
}

func (sh *shell) execAndOr(ao *andOrNode) int {
	if ao == nil || ao.first == nil {
		return 0
	}
	code := sh.execPipeline(ao.first)
	for _, op := range ao.rest {
		switch op.op {
		case "&&":
			if code == 0 {
				code = sh.execPipeline(op.p)
			}
		case "||":
			if code != 0 {
				code = sh.execPipeline(op.p)
			}
		}
		if sh.exitNow || sh.retNow || sh.brk > 0 || sh.cont > 0 {
			return code
		}
	}
	return code
}

func (sh *shell) in() io.Reader {
	if sh.curIn != nil {
		return sh.curIn
	}
	return os.Stdin
}

func (sh *shell) out() io.Writer {
	if sh.curOut != nil {
		return sh.curOut
	}
	return os.Stdout
}

func (sh *shell) err() io.Writer {
	if sh.curErr != nil {
		return sh.curErr
	}
	return os.Stderr
}

func (sh *shell) execPipeline(p *pipelineNode) int {
	code := 0
	if len(p.cmds) == 1 {
		code = sh.execCmd(p.cmds[0], sh.in(), sh.out(), sh.err())
	} else if sh.allExternal(p.cmds) {
		code = sh.execPipeExternal(p.cmds)
	} else {
		code = sh.execPipeBuffered(p.cmds)
	}
	if p.negate {
		if code == 0 {
			return 1
		}
		return 0
	}
	return code
}

// allExternal reports whether every stage can be started as a real process
// (that path keeps real pipes, so `cat big | wc` streams instead of buffering).
func (sh *shell) allExternal(cmds []*cmdNode) bool {
	for _, c := range cmds {
		if c.comp != nil || len(c.words) == 0 {
			return false
		}
		name := c.words[0].text
		if isBuiltinName(name) {
			return false
		}
		if _, ok := sh.funcs[name]; ok {
			return false
		}
	}
	return true
}

func (sh *shell) execPipeExternal(cmds []*cmdNode) int {
	var procs []*exec.Cmd
	var prevOut *os.File
	for i, cmd := range cmds {
		argv, err := sh.expandWords(cmd.words)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 2
		}
		// `FOO=bar cmd | other` is legal in every pipeline position
		assignEnv, argv := applyAssignments(argv)
		if len(argv) == 0 {
			fmt.Fprintln(os.Stderr, "sh: empty command in pipeline")
			return 2
		}
		c, err := buildCmd(argv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 127
		}
		c.Env = append(os.Environ(), assignEnv...)
		var next *os.File
		if i < len(cmds)-1 {
			pr, pw, err := os.Pipe()
			if err != nil {
				fmt.Fprintf(os.Stderr, "sh: %v\n", err)
				return 1
			}
			c.Stdout = pw
			next = pr
			defer pw.Close()
		} else {
			c.Stdout = sh.out()
		}
		if prevOut != nil {
			c.Stdin = prevOut
		} else {
			c.Stdin = sh.in()
		}
		c.Stderr = os.Stderr
		applyRedirs(c, cmd.redirs, sh)
		if err := c.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 126
		}
		if c.Stdout != nil && c.Stdout != os.Stdout {
			if f, ok := c.Stdout.(*os.File); ok && f != prevOut {
				f.Close()
			}
		}
		if prevOut != nil {
			prevOut.Close()
		}
		prevOut = next
		procs = append(procs, c)
	}
	code := 0
	for _, c := range procs {
		if err := c.Wait(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
	}
	return code
}

// execPipeBuffered runs a pipeline stage by stage, carrying output in memory.
// Used when a stage is a builtin or a function, which cannot be forked.
func (sh *shell) execPipeBuffered(cmds []*cmdNode) int {
	data := []byte(nil)
	code := 0
	for i, cmd := range cmds {
		var in io.Reader = sh.in()
		if i > 0 {
			in = bytes.NewReader(data)
		}
		var buf bytes.Buffer
		var out io.Writer = sh.out()
		if i < len(cmds)-1 {
			out = &buf
		}
		code = sh.execCmd(cmd, in, out, sh.err())
		data = buf.Bytes()
		if i < len(cmds)-1 && len(data) == 0 {
			data = nil
		}
	}
	return code
}

func (sh *shell) execCmd(cmd *cmdNode, stdin io.Reader, stdout, stderr io.Writer) int {
	if cmd == nil {
		return 0
	}
	if cmd.comp != nil {
		return sh.execCompound(cmd.comp, cmd.redirs, stdin, stdout, stderr)
	}
	argv, err := sh.expandWords(cmd.words)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 2
	}
	assignEnv, argv := applyAssignments(argv)
	if len(argv) == 0 {
		// pure redirection: create/truncate the files
		for _, r := range cmd.redirs {
			switch r.kind {
			case '<':
				if _, err := openFor(r, sh); err != nil {
					fmt.Fprintf(os.Stderr, "sh: %v\n", err)
					return 1
				}
			case '>', 'a':
				f, err := openFor(r, sh)
				if err != nil {
					fmt.Fprintf(os.Stderr, "sh: %v\n", err)
					return 1
				}
				f.Close()
			}
		}
		return 0
	}
	// redirections apply to builtins and functions too, not just to programs
	in2, out2, err2, files, ok := sh.streamRedirs(cmd.redirs, stdin, stdout, stderr)
	if !ok {
		return 1
	}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	if code, handled := sh.builtin(argv, in2, out2, err2); handled {
		return code
	}
	if body, ok := sh.funcs[argv[0]]; ok {
		return sh.callFunction(argv[0], body, argv[1:], in2, out2, err2)
	}
	c, err := buildCmd(argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	c.Env = append(os.Environ(), assignEnv...)
	c.Stdin = in2
	c.Stdout = out2
	c.Stderr = err2
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 126
	}
	return 0
}

func (sh *shell) execCompound(n node, redirs []redir, stdin io.Reader, stdout, stderr io.Writer) int {
	// redirections on compound commands: swap streams for the duration
	var toClose []*os.File
	oldOut, oldErr := stdout, stderr
	oldIn := stdin
	oldCurIn, oldCurOut, oldCurErr := sh.curIn, sh.curOut, sh.curErr
	defer func() {
		stdout, stderr, stdin = oldOut, oldErr, oldIn
		sh.curIn, sh.curOut, sh.curErr = oldCurIn, oldCurOut, oldCurErr
		for _, f := range toClose {
			f.Close()
		}
	}()
	for _, r := range redirs {
		if r.kind == 'd' {
			switch {
			case r.fd == 2 && r.dup == 1:
				stderr = stdout
			case r.fd == 1 && r.dup == 2:
				stdout = stderr
			case r.fd == 0 && r.dup == 1:
				stdin = strings.NewReader("")
			}
			continue
		}
		if r.kind == 'h' {
			stdin = strings.NewReader(sh.heredocText(r.hd))
			continue
		}
		f, err := openFor(r, sh)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 1
		}
		switch r.kind {
		case '<':
			stdin = f
		case '>', 'a':
			if r.fd == 2 {
				stderr = f
			} else {
				stdout = f
			}
		}
		toClose = append(toClose, f)
	}

	sh.curIn, sh.curOut, sh.curErr = stdin, stdout, stderr

	switch v := n.(type) {
	case *braceNode:
		return sh.execList(v.body)
	case *subshellNode:
		// no fork: run in the same shell (documented limitation)
		return sh.execList(v.body)
	case *ifNode:
		for _, br := range v.branches {
			if sh.execList(br.cond) == 0 {
				return sh.execList(br.body)
			}
		}
		if v.elseBody != nil {
			return sh.execList(v.elseBody)
		}
		return 0
	case *loopNode:
		code := 0
		sh.loop++
		defer func() { sh.loop-- }()
		for {
			c := sh.execList(v.cond)
			if v.until {
				if c == 0 {
					break
				}
			} else if c != 0 {
				break
			}
			code = sh.execList(v.body)
			if sh.brk > 0 {
				sh.brk--
				break
			}
			if sh.cont > 0 {
				sh.cont--
				continue
			}
			if sh.exitNow || sh.retNow {
				break
			}
		}
		return code
	case *forNode:
		var items []string
		if len(v.words) == 0 {
			items = append([]string{}, sh.args...)
		} else {
			var err error
			items, err = sh.expandWordsParts(v.words)
			if err != nil {
				fmt.Fprintf(os.Stderr, "sh: %v\n", err)
				return 2
			}
		}
		code := 0
		sh.loop++
		defer func() { sh.loop-- }()
		for _, it := range items {
			os.Setenv(v.name, it)
			code = sh.execList(v.body)
			if sh.brk > 0 {
				sh.brk--
				break
			}
			if sh.cont > 0 {
				sh.cont--
				continue
			}
			if sh.exitNow || sh.retNow {
				break
			}
		}
		return code
	case *caseNode:
		subject := strings.Join(sh.expandParts(v.subject), " ")
		for _, item := range v.items {
			for _, pat := range item.patterns {
				fields := sh.expandParts(pat)
				for _, f := range fields {
					// shell pattern semantics: `*` also matches `/` inside a
					// path, which filepath.Match refuses; hashset strings such
					// as `#/bin/sh#` need the shell behaviour.
					if matchShellPat(f, subject) {
						return sh.execList(item.body)
					}
				}
			}
		}
		return 0
	case *funcNode:
		return 0
	}
	return 0
}

func matchPattern(pat, s string) bool {
	ok, err := filepath.Match(pat, s)
	if err != nil {
		return pat == s
	}
	return ok
}

func (sh *shell) callFunction(name string, body node, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	saved := sh.args
	sh.args = args
	sh.inFunc++
	code := sh.execCompound(body, nil, stdin, stdout, stderr)
	sh.inFunc--
	if sh.retNow {
		sh.retNow = false
		code = sh.retCode
	}
	sh.args = saved
	return code
}

// expandWords expands simple-command words into argv (with globbing).
func (sh *shell) expandWords(words []token) ([]string, error) {
	var argv []string
	for _, t := range words {
		fields := sh.expandParts(t.word)
		if wordHasGlob(t.word) {
			var out []string
			for _, f := range fields {
				matches, _ := filepath.Glob(f)
				if len(matches) > 0 {
					out = append(out, matches...)
				} else {
					out = append(out, f)
				}
			}
			fields = out
		}
		argv = append(argv, fields...)
	}
	return argv, nil
}

func (sh *shell) expandWordsParts(lists [][]part) ([]string, error) {
	var out []string
	for _, w := range lists {
		fields := sh.expandParts(w)
		if wordHasGlob(w) {
			var globbed []string
			for _, f := range fields {
				matches, _ := filepath.Glob(f)
				if len(matches) > 0 {
					globbed = append(globbed, matches...)
				} else {
					globbed = append(globbed, f)
				}
			}
			fields = globbed
		}
		out = append(out, fields...)
	}
	return out, nil
}

// ---- redirections ----

func openFor(r redir, sh *shell) (*os.File, error) {
	fields := sh.expandParts(r.target)
	name := strings.Join(fields, " ")
	switch r.kind {
	case '<':
		return os.Open(name)
	case '>':
		return os.Create(name)
	case 'a':
		return os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	}
	return nil, fmt.Errorf("bad redirection")
}

func applyRedirs(c *exec.Cmd, redirs []redir, sh *shell) {
	applyRedirsW(c, redirs, sh)
}

// streamRedirs opens the redirections of a command and returns the streams the
// command should use, plus the files to close afterwards.
func (sh *shell) streamRedirs(redirs []redir, stdin io.Reader, stdout, stderr io.Writer) (io.Reader, io.Writer, io.Writer, []*os.File, bool) {
	var files []*os.File
	for _, r := range redirs {
		if r.kind == 'd' {
			switch {
			case r.fd == 2 && r.dup == 1:
				stderr = stdout
			case r.fd == 1 && r.dup == 2:
				stdout = stderr
			case r.fd == 0 && r.dup == 1:
				stdin = strings.NewReader("")
			}
			continue
		}
		if r.kind == 'h' {
			stdin = strings.NewReader(sh.heredocText(r.hd))
			continue
		}
		f, err := openFor(r, sh)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			for _, c := range files {
				c.Close()
			}
			return nil, nil, nil, nil, false
		}
		switch r.kind {
		case '<':
			stdin = f
		case '>', 'a':
			if r.fd == 2 {
				stderr = f
			} else {
				stdout = f
			}
		}
		files = append(files, f)
	}
	return stdin, stdout, stderr, files, true
}

func applyRedirsW(c *exec.Cmd, redirs []redir, sh *shell) {
	for _, r := range redirs {
		if r.kind == 'd' {
			switch {
			case r.fd == 2 && r.dup == 1:
				c.Stderr = c.Stdout
			case r.fd == 1 && r.dup == 2:
				c.Stdout = c.Stderr
			}
			continue
		}
		f, err := openFor(r, sh)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			continue
		}
		switch r.kind {
		case '<':
			c.Stdin = f
		case '>', 'a':
			if r.fd == 2 {
				c.Stderr = f
			} else {
				c.Stdout = f
			}
		}
	}
}

// ---- helpers ----

func buildCmd(argv []string) (*exec.Cmd, error) {
	if _, ok := applets[argv[0]]; ok {
		return exec.Command(selfPath(), append([]string{argv[0]}, argv[1:]...)...), nil
	}
	path, err := lookPath(argv[0])
	if err != nil {
		return nil, err
	}
	return exec.Command(path, argv[1:]...), nil
}

var selfPathCache string

func selfPath() string {
	if selfPathCache != "" {
		return selfPathCache
	}
	for _, cand := range []string{"/proc/self/exe", "/bin/sx", "/sbin/init"} {
		if real, err := os.Readlink(cand); err == nil && real != "" {
			selfPathCache = real
			return real
		}
		if cand != "/proc/self/exe" {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				selfPathCache = cand
				return cand
			}
		}
	}
	if p, err := lookPath("sx"); err == nil {
		selfPathCache = p
		return p
	}
	selfPathCache = "sx"
	return selfPathCache
}

// applyAssignments handles `FOO=bar` and `FOO=bar cmd ...`. With a command the
// names go into that command's environment only, the way every real shell does
// it; bare `FOO=bar` sets a shell variable that later lines can read.
func applyAssignments(argv []string) (env []string, rest []string) {
	i := 0
	for i < len(argv) {
		w := argv[i]
		eq := strings.IndexByte(w, '=')
		if eq <= 0 || !validName(w[:eq]) {
			break
		}
		env = append(env, w)
		i++
	}
	rest = argv[i:]
	if len(rest) == 0 {
		for _, kv := range env {
			if j := strings.IndexByte(kv, '='); j > 0 {
				os.Setenv(kv[:j], kv[j+1:])
			}
		}
	}
	return env, rest
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// expandPrompt handles the escapes people put in PS1: \w \W \u \h \$ \n
func expandPrompt(p string) string {
	wd, _ := os.Getwd()
	home := os.Getenv("HOME")
	shortWd := wd
	if home != "" && strings.HasPrefix(wd, home) {
		shortWd = "~" + strings.TrimPrefix(wd, home)
	}
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	if user == "" {
		user = uidName(os.Getuid())
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '\\' || i+1 >= len(p) {
			b.WriteByte(p[i])
			continue
		}
		i++
		switch p[i] {
		case 'w':
			b.WriteString(shortWd)
		case 'W':
			b.WriteString(filepath.Base(wd))
		case 'u':
			b.WriteString(user)
		case 'h':
			b.WriteString(strings.SplitN(host, ".", 2)[0])
		case 'e', 'E':
			b.WriteByte(0x1b)
		case '[', ']':
			// marks a non-printing sequence for the line editor's width math;
			// the escape bytes themselves are already emitted by the caller
			if p[i] == ']' {
				b.WriteByte(0x07)
			}
		case '$':
			if os.Getuid() == 0 {
				b.WriteByte('#')
			} else {
				b.WriteByte('$')
			}
		case 'n':
			b.WriteByte('\n')
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String()
}

// ---- builtins ----

func isBuiltinName(name string) bool {
	switch name {
	case "cd", "exit", "export", "unset", "pwd", "echo", "type", "umask", ".", "source", "set",
		"break", "continue", "return", "shift", "jobs", "wait", "read", ":", "eval", "exec",
		"command":
		return true
	}
	return false
}

func (sh *shell) builtin(argv []string, in io.Reader, out, errw io.Writer) (int, bool) {
	switch argv[0] {
	case "cd":
		dir := os.Getenv("HOME")
		if len(argv) > 1 {
			dir = argv[1]
		}
		if dir == "" {
			dir = "/"
		}
		if err := os.Chdir(dir); err != nil {
			fmt.Fprintf(errw, "cd: %v\n", err)
			return 1, true
		}
		if wd, err := os.Getwd(); err == nil {
			os.Setenv("PWD", wd)
		}
		return 0, true
	case "exit":
		code := sh.last
		if len(argv) > 1 {
			code, _ = strconv.Atoi(argv[1])
		}
		sh.exitNow, sh.exitCode = true, code
		return code, true
	case "export":
		for _, a := range argv[1:] {
			kv := strings.SplitN(a, "=", 2)
			if len(kv) == 2 {
				os.Setenv(kv[0], kv[1])
			} else {
				os.Setenv(kv[0], os.Getenv(kv[0]))
			}
		}
		return 0, true
	case "unset":
		for _, a := range argv[1:] {
			os.Unsetenv(a)
		}
		return 0, true
	case "command":
		// `command -v name` is how most desktop and init scripts test for a
		// program, and `command name ...` is how they run one past a shell
		// function. Neither works without this builtin: startxfce4 checks for
		// dbus-launch that way before doing anything.
		args := argv[1:]
		wantPath := false
		for len(args) > 0 {
			switch args[0] {
			case "-v", "-V":
				wantPath = true
				args = args[1:]
				continue
			case "--":
				args = args[1:]
			}
			break
		}
		if len(args) == 0 {
			return 0, true
		}
		if wantPath {
			code := 0
			for _, a := range args {
				if p, err := lookPath(a); err == nil {
					fmt.Fprintln(out, p)
				} else if _, ok := applets[a]; ok {
					fmt.Fprintln(out, a)
				} else if _, ok := sh.funcs[a]; ok {
					fmt.Fprintln(out, a)
				} else {
					code = 1
				}
			}
			return code, true
		}
		c, err := buildCmd(args)
		if err != nil {
			fmt.Fprintf(errw, "sh: %v\n", err)
			return 127, true
		}
		c.Stdin, c.Stdout, c.Stderr = in, out, errw
		if err := c.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return ee.ExitCode(), true
			}
			fmt.Fprintf(errw, "sh: %v\n", err)
			return 126, true
		}
		return 0, true
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Fprintln(out, wd)
		return 0, true
	case "echo":
		newline := true
		args := argv[1:]
		if len(args) > 0 && args[0] == "-n" {
			newline = false
			args = args[1:]
		}
		if newline {
			fmt.Fprintln(out, strings.Join(args, " "))
		} else {
			fmt.Fprint(out, strings.Join(args, " "))
		}
		return 0, true
	case "type":
		code := 0
		for _, a := range argv[1:] {
			if _, ok := sh.funcs[a]; ok {
				fmt.Fprintf(out, "%s: shell function\n", a)
			} else if _, ok := applets[a]; ok {
				fmt.Fprintf(out, "%s: silicrab applet\n", a)
			} else if p, err := lookPath(a); err == nil {
				fmt.Fprintf(out, "%s: %s\n", a, p)
			} else {
				fmt.Fprintf(out, "%s: not found\n", a)
				code = 1
			}
		}
		return code, true
	case "umask":
		if len(argv) > 1 {
			var v uint32
			fmt.Sscanf(argv[1], "%o", &v)
			syscall.Umask(int(v))
			return 0, true
		}
		old := syscall.Umask(0)
		syscall.Umask(old)
		fmt.Fprintf(out, "%04o\n", old)
		return 0, true
	case ".", "source":
		if len(argv) < 2 {
			fmt.Fprintln(errw, "usage: . file")
			return 1, true
		}
		return sh.runFile(argv[1]), true
	case "set":
		// `set -- a b c` replaces the positional parameters; bare `set` lists
		// the environment; `set -x` style flags are accepted and kept for later
		if len(argv) > 1 && argv[1] == "--" {
			sh.args = append([]string{}, argv[2:]...)
			return 0, true
		}
		if len(argv) == 1 {
			for _, e := range sortedEnv() {
				fmt.Fprintln(out, e)
			}
			return 0, true
		}
		return 0, true
	case "break":
		n := 1
		if len(argv) > 1 {
			n, _ = strconv.Atoi(argv[1])
		}
		if sh.loop == 0 {
			fmt.Fprintln(errw, "break: not in a loop")
			return 1, true
		}
		sh.brk = n
		return 0, true
	case "continue":
		n := 1
		if len(argv) > 1 {
			n, _ = strconv.Atoi(argv[1])
		}
		if sh.loop == 0 {
			fmt.Fprintln(errw, "continue: not in a loop")
			return 1, true
		}
		sh.cont = n
		return 0, true
	case "return":
		code := sh.last
		if len(argv) > 1 {
			code, _ = strconv.Atoi(argv[1])
		}
		if sh.inFunc == 0 {
			// `return` at top level behaves like exit, but only for scripts
			if sh.interactive {
				fmt.Fprintln(errw, "return: not in a function")
				return 1, true
			}
			sh.exitNow, sh.exitCode = true, code
			return code, true
		}
		sh.retNow, sh.retCode = true, code
		return code, true
	case "shift":
		n := 1
		if len(argv) > 1 {
			n, _ = strconv.Atoi(argv[1])
		}
		if n > len(sh.args) {
			n = len(sh.args)
		}
		sh.args = sh.args[n:]
		return 0, true
	case "jobs":
		for i, j := range sh.jobs {
			fmt.Fprintf(out, "[%d] %d %s\n", i+1, j.pid, j.cmd)
		}
		return 0, true
	case "wait":
		code := 0
		for _, j := range sh.jobs {
			if err := j.c.Wait(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
				}
			}
		}
		sh.jobs = nil
		return code, true
	case "read":
		// `read [-r] name...`: one line from stdin, split with $IFS. The last
		// name takes the rest of the line, which is how maintainer scripts walk
		// /etc/shells with `while IFS='#' read -r line _`.
		raw := false
		var names []string
		for _, a := range argv[1:] {
			if a == "-r" {
				raw = true
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				continue
			}
			names = append(names, a)
		}
		line, eof, ok := readLineRaw(in, raw)
		if !ok {
			return 1, true
		}
		if storeReadFields(names, line) && eof {
			return 0, true
		}
		if eof && line == "" {
			return 1, true
		}
		return 0, true
	case "trap":
		if len(argv) == 1 {
			for sig, act := range sh.traps {
				fmt.Printf("trap -- '%s' %s\n", act, sig)
			}
			return 0, true
		}
		act := argv[1]
		if len(argv) == 2 {
			// `trap CMD` with no signal list means EXIT in every real shell
			sh.setTrap("EXIT", act)
			return 0, true
		}
		for _, sig := range argv[2:] {
			sh.setTrap(strings.ToUpper(sig), act)
		}
		return 0, true
	case ":":
		return 0, true
	case "eval":
		return sh.runString(strings.Join(argv[1:], " ")), true
	case "exec":
		if len(argv) == 1 {
			return 0, true
		}
		c, err := buildCmd(argv[1:])
		if err != nil {
			fmt.Fprintf(errw, "sh: %v\n", err)
			return 127, true
		}
		c.Env = os.Environ()
		c.Stdin, c.Stdout, c.Stderr = in, out, errw
		err = c.Run()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				sh.exitNow, sh.exitCode = true, ee.ExitCode()
				return ee.ExitCode(), true
			}
			return 126, true
		}
		sh.exitNow, sh.exitCode = true, 0
		return 0, true
	}
	return 0, false
}

// ---- line reader ----

type lineReader struct {
	r *bufio.Reader
}

func newLineReader(f *os.File) *lineReader { return &lineReader{r: bufio.NewReader(f)} }

func (l *lineReader) readLine() (string, error) {
	line, err := l.r.ReadString('\n')
	return line, err
}
