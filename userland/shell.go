package main

// the shell: sx sh / sh -c 'cmd' / sh script.sh
//
// supported syntax: words, '..' ".." \escapes, $VAR ${VAR} $? $#, globs,
// redirections (< > >> 2> 2>>), pipelines (|), lists (; && ||), comments (#),
// background (&).  builtins: cd exit export unset set pwd type echo umask
// source (.) .  not implemented yet: if/for/while/case, $( ) substitution.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

type shell struct {
	interactive bool
	last        int
	exitNow     bool
	exitCode    int
}

func cmdShell(args []string) int {
	sh := &shell{}

	command := ""
	script := ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" && i+1 < len(args):
			command = args[i+1]
			i++
		case a == "-l" || a == "--login":
			// login shell: source /etc/profile if present
			sourceFile(sh, "/etc/profile")
		case a == "-i":
			sh.interactive = true
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// ignore unknown flags (-e, -x ...)
		default:
			if script == "" {
				script = a
			}
		}
	}

	if command != "" {
		return sh.runString(command)
	}
	if script != "" {
		return sh.runFile(script)
	}

	// load profile for login-like interactive use
	if isTTY(os.Stdin) {
		sh.interactive = true
		// let children take the Ctrl-C, keep the shell alive
		signal.Ignore(os.Interrupt)
		sourceFile(sh, "/etc/profile")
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

func (sh *shell) runFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	sh.interactive = false
	return sh.runString(string(data))
}

func (sh *shell) repl() {
	r := bufio.NewReader(os.Stdin)
	for {
		fmt.Print(sh.prompt())
		line, err := r.ReadString('\n')
		if err != nil && line == "" {
			fmt.Println()
			return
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
	if os.Getuid() == 0 {
		return wd + " # "
	}
	return wd + " $ "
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
	code := 0
	for _, stmt := range splitStatements(src) {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" || strings.HasPrefix(stmt, "#") {
			continue
		}
		// strip trailing comments outside quotes
		stmt = stripComment(stmt)
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		code = sh.runStatement(stmt)
		sh.last = code
		shellLast = code
		if sh.exitNow {
			return sh.exitCode
		}
	}
	return code
}

// runStatement handles a && b || c
func (sh *shell) runStatement(s string) int {
	parts, ops := splitOps(s)
	code := 0
	for i, p := range parts {
		if i == 0 {
			code = sh.runPipeline(p)
			continue
		}
		switch ops[i-1] {
		case "&&":
			if code == 0 {
				code = sh.runPipeline(p)
			}
		case "||":
			if code != 0 {
				code = sh.runPipeline(p)
			}
		}
	}
	return code
}

func (sh *shell) runPipeline(s string) int {
	s = strings.TrimSpace(s)
	background := false
	if strings.HasSuffix(s, "&") {
		background = true
		s = strings.TrimSpace(strings.TrimSuffix(s, "&"))
	}
	stages := splitTop(s, "|")
	if len(stages) == 1 {
		cmd, err := parseCommand(stages[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 2
		}
		if cmd != nil {
			cmd.argv = applyAssignments(cmd.argv)
		}
		if cmd == nil || len(cmd.argv) == 0 {
			// pure redirection like `> file`: create/truncate it
			for _, r := range cmd.redirs {
				if r.kind == '>' || r.kind == 'a' {
					f, err := r.open()
					if err != nil {
						fmt.Fprintf(os.Stderr, "sh: %v\n", err)
						return 1
					}
					f.Close()
				}
			}
			return 0
		}
		if isBuiltinName(cmd.argv[0]) {
			return sh.runBuiltin(cmd)
		}
		if background {
			return spawnBackground(cmd)
		}
		return runWithRedirs(cmd)
	}

	// real pipeline
	var prevOut *os.File
	var cmds []*command
	for _, st := range stages {
		cmd, err := parseCommand(st)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 2
		}
		if cmd != nil {
			cmd.argv = applyAssignments(cmd.argv)
		}
		if cmd == nil || len(cmd.argv) == 0 {
			fmt.Fprintln(os.Stderr, "sh: empty command in pipeline")
			return 2
		}
		cmds = append(cmds, cmd)
	}

	var procs []*exec.Cmd
	for i, cmd := range cmds {
		var stdout *os.File
		var nextPipe *os.File
		if i < len(cmds)-1 {
			pr, pw, err := os.Pipe()
			if err != nil {
				fmt.Fprintf(os.Stderr, "sh: %v\n", err)
				return 1
			}
			stdout, nextPipe = pw, pr
		}
		stdin := prevOut
		c, err := buildCmd(cmd.argv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 127
		}
		c.Env = os.Environ()
		if stdin != nil {
			c.Stdin = stdin
		} else {
			c.Stdin = os.Stdin
		}
		if stdout != nil {
			c.Stdout = stdout
		} else {
			c.Stdout = os.Stdout
		}
		c.Stderr = os.Stderr
		applyRedirs(c, cmd.redirs)
		if err := c.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 126
		}
		if stdout != nil {
			stdout.Close()
		}
		if stdin != nil {
			stdin.Close()
		}
		procs = append(procs, c)
		prevOut = nextPipe
	}
	code := 0
	for _, c := range procs {
		if err := c.Wait(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
	}
	return code
}

// isBuiltinName reports whether the shell implements the command itself.
func isBuiltinName(name string) bool {
	switch name {
	case "cd", "exit", "export", "unset", "pwd", "echo", "type", "umask", ".", "source", "set":
		return true
	}
	return false
}

// runBuiltin runs a builtin with its redirections applied in-process.
func (sh *shell) runBuiltin(cmd *command) int {
	var in io.Reader = os.Stdin
	var out io.Writer = os.Stdout
	var errw io.Writer = os.Stderr
	var opened []*os.File
	defer func() {
		for _, f := range opened {
			f.Close()
		}
	}()
	for _, r := range cmd.redirs {
		f, err := r.open()
		if err != nil {
			fmt.Fprintf(os.Stderr, "sh: %v\n", err)
			return 1
		}
		opened = append(opened, f)
		switch r.kind {
		case '<':
			in = f
		case '>', 'a':
			if r.fd == 2 {
				errw = f
			} else {
				out = f
			}
		}
	}
	code, _ := sh.builtin(cmd.argv, in, out, errw)
	return code
}

func spawnBackground(cmd *command) int {
	c, err := buildCmd(cmd.argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	c.Env = os.Environ()
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	applyRedirs(c, cmd.redirs)
	if err := c.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 126
	}
	go c.Wait()
	fmt.Printf("[%d]\n", c.Process.Pid)
	return 0
}

func runWithRedirs(cmd *command) int {
	c, err := buildCmd(cmd.argv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 127
	}
	c.Env = os.Environ()
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	applyRedirs(c, cmd.redirs)
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "sh: %v\n", err)
		return 126
	}
	return 0
}

func applyRedirs(c *exec.Cmd, redirs []redir) {
	for _, r := range redirs {
		f, err := r.open()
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

// buildCmd turns argv into an *exec.Cmd: applets are re-entered through this
// binary (with the applet name as argv[0] equivalent), everything else goes
// through PATH.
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

// ---- builtins ----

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
			fmt.Sscanf(argv[1], "%d", &code)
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
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Fprintln(out, wd)
		return 0, true
	case "echo":
		fmt.Fprintln(out, strings.Join(argv[1:], " "))
		return 0, true
	case "type":
		code := 0
		for _, a := range argv[1:] {
			if _, ok := applets[a]; ok {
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
		// `set` alone lists known variables; `set -e` etc. are accepted silently
		if len(argv) == 1 {
			for _, e := range os.Environ() {
				fmt.Fprintln(out, e)
			}
		}
		return 0, true
	}
	return 0, false
}

func sourceFile(sh *shell, path string) {
	if _, err := os.Stat(path); err == nil {
		sh.runFile(path)
	}
}

// ---- lexing ----

// splitStatements splits a script into statements at top-level ';' and
// newlines (newlines inside quotes stay put).
func splitStatements(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			cur.WriteByte(c)
		case '\\':
			cur.WriteByte(c)
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		case ';', '\n':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	out = append(out, cur.String())
	return out
}

// splitTop splits s on the separator verbatim (", ";" or "|"), honouring
// quotes and escapes at the top level.
func splitTop(s, sep string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			cur.WriteByte(c)
		case '\\':
			cur.WriteByte(c)
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		default:
			if i+len(sep) <= len(s) && s[i:i+len(sep)] == sep {
				out = append(out, cur.String())
				cur.Reset()
				i += len(sep) - 1
				continue
			}
			cur.WriteByte(c)
		}
	}
	out = append(out, cur.String())
	return out
}

// splitOps splits on && and || returning the operators too.
func splitOps(s string) ([]string, []string) {
	var parts, ops []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			cur.WriteByte(c)
		case '\\':
			cur.WriteByte(c)
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		default:
			if i+1 < len(s) && (s[i:i+2] == "&&" || s[i:i+2] == "||") {
				parts = append(parts, cur.String())
				ops = append(ops, s[i:i+2])
				cur.Reset()
				i++
				continue
			}
			cur.WriteByte(c)
		}
	}
	parts = append(parts, cur.String())
	return parts, ops
}

func stripComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '\\':
			i++
		case '#':
			// a comment only starts at the beginning of a line, so
			// `echo a#b` stays literal
			if i == 0 || s[i-1] == '\n' {
				return s[:i]
			}
		}
	}
	return s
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

type redir struct {
	kind byte // '<', '>', 'a'
	fd   int
	targ string
}

func (r redir) open() (*os.File, error) {
	switch r.kind {
	case '<':
		return os.Open(r.targ)
	case '>':
		return os.Create(r.targ)
	case 'a':
		return os.OpenFile(r.targ, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	}
	return nil, fmt.Errorf("bad redirection")
}

type command struct {
	argv   []string
	redirs []redir
}

// parseCommand expands one pipeline stage into argv + redirections.
func parseCommand(s string) (*command, error) {
	words, redirs, err := lexWords(s)
	if err != nil {
		return nil, err
	}
	cmd := &command{redirs: redirs}
	for _, w := range words {
		exp, glob := expandWord(w)
		if glob {
			matches, _ := filepath.Glob(exp)
			if len(matches) > 0 {
				cmd.argv = append(cmd.argv, matches...)
				continue
			}
		}
		cmd.argv = append(cmd.argv, exp)
	}
	return cmd, nil
}

type word struct {
	text   string
	quoted bool
}

func lexWords(s string) ([]string, []redir, error) {
	var words []string
	var redirs []redir
	var cur strings.Builder
	haveWord := false
	flush := func() {
		if haveWord {
			words = append(words, cur.String())
			cur.Reset()
			haveWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', '\t', '\n':
			flush()
		case '\'':
			haveWord = true
			i++
			for i < len(s) && s[i] != '\'' {
				cur.WriteByte(s[i])
				i++
			}
		case '"':
			haveWord = true
			i++
			for i < len(s) && s[i] != '"' {
				// inside "..." a backslash only escapes $ ` " \ and newline,
				// so `printf "a\nb"` keeps its \n for printf to interpret
				if s[i] == '\\' && i+1 < len(s) {
					switch s[i+1] {
					case '$', '`', '"', '\\':
						i++
					}
				}
				cur.WriteByte(s[i])
				i++
			}
		case '\\':
			haveWord = true
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		case '<', '>':
			flush()
			r := redir{kind: c}
			if c == '>' && i+1 < len(s) && s[i+1] == '>' {
				r.kind = 'a'
				i++
			}
			// target follows, possibly after spaces
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			start := j
			var quote byte
			for j < len(s) {
				ch := s[j]
				if quote != 0 {
					if ch == quote {
						quote = 0
					}
				} else if ch == '\'' || ch == '"' {
					quote = ch
				} else if ch == ' ' || ch == '\t' {
					break
				}
				j++
			}
			targ := strings.Trim(s[start:j], `"'`)
			if targ == "" {
				return nil, nil, fmt.Errorf("missing redirection target")
			}
			exp, _ := expandWord(targ)
			r.targ = exp
			redirs = append(redirs, r)
			i = j - 1
		case '2':
			// 2> / 2>>
			if i+1 < len(s) && s[i+1] == '>' && !haveWord {
				flush()
				r := redir{kind: '>', fd: 2}
				i++
				if i+1 < len(s) && s[i+1] == '>' {
					r.kind = 'a'
					i++
				}
				j := i + 1
				for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				start := j
				for j < len(s) && s[j] != ' ' && s[j] != '\t' {
					j++
				}
				r.targ = strings.Trim(s[start:j], `"'`)
				redirs = append(redirs, r)
				i = j - 1
				continue
			}
			haveWord = true
			cur.WriteByte(c)
		default:
			haveWord = true
			cur.WriteByte(c)
		}
	}
	flush()
	return words, redirs, nil
}

// expandWord substitutes $VAR / ${VAR} / $? / $# and reports whether globbing
// makes sense for the result.
func expandWord(w string) (string, bool) {
	var b strings.Builder
	glob := false
	for i := 0; i < len(w); i++ {
		c := w[i]
		if c == '$' && i+1 < len(w) && w[i+1] == '(' {
			depth := 0
			j := i + 1
			for ; j < len(w); j++ {
				if w[j] == '(' {
					depth++
				} else if w[j] == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if j < len(w) {
				b.WriteString(runCapture(w[i+2 : j]))
				i = j
				continue
			}
			b.WriteByte(c)
			continue
		}
		if c == '$' && i+1 < len(w) {
			j := i + 1
			if w[j] == '{' {
				k := strings.IndexByte(w[j:], '}')
				if k > 0 {
					name := w[j+1 : j+k]
					b.WriteString(os.Getenv(name))
					i = j + k
					continue
				}
			}
			if w[j] == '?' {
				b.WriteString(fmt.Sprint(shellLast))
				i = j
				continue
			}
			if w[j] == '#' {
				b.WriteString(fmt.Sprint(len(os.Args)))
				i = j
				continue
			}
			start := j
			for j < len(w) && (isAlnum(w[j]) || w[j] == '_') {
				j++
			}
			if j > start {
				b.WriteString(os.Getenv(w[start:j]))
				i = j - 1
				continue
			}
			b.WriteByte(c)
			continue
		}
		if c == '*' || c == '?' || c == '[' {
			glob = true
		}
		b.WriteByte(c)
	}
	return b.String(), glob
}

func isAlnum(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

var shellLast = 0

// selfPath is the absolute path of this binary.  /proc may not be mounted yet
// (early boot, chroot), so fall back to PATH and then to the installed name.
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

// runCapture runs a command substitution `$(...)` and returns its stdout with
// the trailing newlines removed.
func runCapture(src string) string {
	cmd, err := parseCommand(src)
	if err != nil || cmd == nil || len(cmd.argv) == 0 {
		return ""
	}
	c, err := buildCmd(cmd.argv)
	if err != nil {
		return ""
	}
	c.Env = os.Environ()
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}

// applyAssignments handles `FOO=bar` and `FOO=bar cmd ...`: it sets the
// variables and returns the remaining argv.
func applyAssignments(argv []string) []string {
	i := 0
	for i < len(argv) {
		w := argv[i]
		eq := strings.IndexByte(w, '=')
		if eq <= 0 || !validName(w[:eq]) {
			break
		}
		os.Setenv(w[:eq], w[eq+1:])
		i++
	}
	return argv[i:]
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
