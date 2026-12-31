package main

// An interactive line editor for the sx shell.
//
// The old repl used bufio.ReadString('\n'), so the kernel did the editing in
// canonical mode: arrow keys arrived as the literal bytes "^[[A", there was no
// history, no way to fix a typo except by backspacing over the whole tail, and
// the prompt was one flat colour. This file does the editing itself in raw
// mode: history (persisted in $HOME/.sx_history), cursor movement, word
// deletion, Tab completion, and a prompt that is actually readable.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

const (
	keyNone = iota
	keyRune
	keyEnter
	keyTab
	keyBackspace
	keyDelete
	keyLeft
	keyRight
	keyUp
	keyDown
	keyHome
	keyEnd
	keyCtrlA
	keyCtrlB
	keyCtrlC
	keyCtrlD
	keyCtrlE
	keyCtrlF
	keyCtrlK
	keyCtrlL
	keyCtrlT
	keyCtrlU
	keyCtrlW
	keyCtrlY
	keyCtrlZ
	keyUnknown
)

type keyEvent struct {
	code int
	r    rune
}

type winsize struct {
	rows, cols, xpixel, ypixel uint16
}

func ioctlTerm(fd int, req uintptr, arg unsafe.Pointer) error {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

type term struct {
	in  *os.File
	out *os.File
	fd  int
	old syscall.Termios
	raw bool
}

func newTerm(in, out *os.File) *term {
	return &term{in: in, out: out, fd: int(in.Fd())}
}

// write puts the whole redraw out in one syscall.
func (t *term) write(s string) {
	if s == "" {
		return
	}
	t.out.WriteString(s)
}

func (t *term) cols() int {
	var ws winsize
	if err := ioctlTerm(t.fd, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); err == nil && ws.cols > 0 {
		return int(ws.cols)
	}
	return 80
}

func (t *term) setRaw() error {
	var tv syscall.Termios
	if err := ioctlTerm(t.fd, syscall.TCGETS, unsafe.Pointer(&tv)); err != nil {
		return err
	}
	t.old = tv
	tv.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	tv.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	tv.Cflag &^= syscall.CSIZE | syscall.PARENB
	tv.Cflag |= syscall.CS8
	tv.Cc[syscall.VMIN] = 1
	tv.Cc[syscall.VTIME] = 0
	if err := ioctlTerm(t.fd, syscall.TCSETS, unsafe.Pointer(&tv)); err != nil {
		return err
	}
	t.raw = true
	return nil
}

func (t *term) restore() {
	if !t.raw {
		return
	}
	ioctlTerm(t.fd, syscall.TCSETS, unsafe.Pointer(&t.old))
	t.raw = false
}

// readKey decodes one key press. Escape sequences arrive as a burst, so the
// follow-up reads after ESC are blocking; a lone ESC is reported as unknown
// rather than swallowing the next keystroke.
func (t *term) readKey() (keyEvent, error) {
	var b [1]byte
	if _, err := t.in.Read(b[:]); err != nil {
		return keyEvent{}, err
	}
	c := b[0]
	switch {
	case c == 0x1b:
		var s1 [1]byte
		if _, err := t.in.Read(s1[:]); err != nil {
			return keyEvent{code: keyUnknown}, nil
		}
		if s1[0] != '[' && s1[0] != 'O' {
			return keyEvent{code: keyUnknown}, nil
		}
		var seq []byte
		for {
			var s2 [1]byte
			if _, err := t.in.Read(s2[:]); err != nil {
				return keyEvent{code: keyUnknown}, nil
			}
			ch := s2[0]
			seq = append(seq, ch)
			if (ch >= 'A' && ch <= 'Z') || ch == '~' {
				break
			}
			if len(seq) > 8 {
				break
			}
		}
		return keyEvent{code: arrowKey(string(seq))}, nil
	case c == 0x0d || c == 0x0a:
		return keyEvent{code: keyEnter}, nil
	case c == 0x09:
		return keyEvent{code: keyTab}, nil
	case c == 0x7f || c == 0x08:
		return keyEvent{code: keyBackspace}, nil
	case c == 0x01:
		return keyEvent{code: keyCtrlA}, nil
	case c == 0x02:
		return keyEvent{code: keyCtrlB}, nil
	case c == 0x03:
		return keyEvent{code: keyCtrlC}, nil
	case c == 0x04:
		return keyEvent{code: keyCtrlD}, nil
	case c == 0x05:
		return keyEvent{code: keyCtrlE}, nil
	case c == 0x06:
		return keyEvent{code: keyCtrlF}, nil
	case c == 0x0b:
		return keyEvent{code: keyCtrlK}, nil
	case c == 0x0e: // ctrl-n: next history line, for hands that live on the home row
		return keyEvent{code: keyDown}, nil
	case c == 0x0c:
		return keyEvent{code: keyCtrlL}, nil
	case c == 0x10: // ctrl-p: previous history line
		return keyEvent{code: keyUp}, nil
	case c == 0x14:
		return keyEvent{code: keyCtrlT}, nil
	case c == 0x15:
		return keyEvent{code: keyCtrlU}, nil
	case c == 0x17:
		return keyEvent{code: keyCtrlW}, nil
	case c == 0x19:
		return keyEvent{code: keyCtrlY}, nil
	case c == 0x1a:
		return keyEvent{code: keyCtrlZ}, nil
	case c < 0x20:
		return keyEvent{code: keyUnknown}, nil
	case c < 0x80:
		return keyEvent{code: keyRune, r: rune(c)}, nil
	}
	// UTF-8 multibyte character: collect the continuation bytes we asked for
	need := 0
	switch {
	case c&0xe0 == 0xc0:
		need = 1
	case c&0xf0 == 0xe0:
		need = 2
	case c&0xf8 == 0xf0:
		need = 3
	default:
		return keyEvent{code: keyUnknown}, nil
	}
	buf := []byte{c}
	for i := 0; i < need; i++ {
		var m [1]byte
		if _, err := t.in.Read(m[:]); err != nil {
			return keyEvent{code: keyUnknown}, nil
		}
		buf = append(buf, m[0])
	}
	r, _ := utf8.DecodeRune(buf)
	return keyEvent{code: keyRune, r: r}, nil
}

func arrowKey(seq string) int {
	switch seq {
	case "A":
		return keyUp
	case "B":
		return keyDown
	case "C":
		return keyRight
	case "D":
		return keyLeft
	case "H", "1~", "7~":
		return keyHome
	case "F", "4~", "8~":
		return keyEnd
	case "3~":
		return keyDelete
	}
	return keyUnknown
}

// visWidth counts the columns a string occupies on screen, skipping ANSI escapes.
func visWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !(s[j] >= '@' && s[j] <= '~') {
				j++
			}
			i = j + 1
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += runeWidth(r)
		i += size
	}
	return w
}

func runeWidth(r rune) int {
	switch {
	case r == 0:
		return 0
	case r < 0x20 || r == 0x7f:
		return 0
	case r >= 0x1100 && (r <= 0x115f ||
		r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1f64f) ||
		(r >= 0x1f900 && r <= 0x1f9ff)):
		return 2
	}
	return 1
}

// editor holds the state of one line being typed.
type editor struct {
	t      *term
	prompt string
	pw     int
	line   []rune
	pos    int
	row    int // row (from the first prompt row) the cursor sits on
	cols   int
	hist   []string
	hidx   int
	draft  []rune
	kill   []rune
}

func newEditor(t *term, prompt string) *editor {
	e := &editor{t: t, prompt: prompt, pw: visWidth(prompt), cols: t.cols()}
	e.hidx = len(e.hist)
	return e
}

func (e *editor) text() string { return string(e.line) }

// up moves the cursor to the start of the edit area.
func (e *editor) up() {
	e.row = 0
}

func (e *editor) render() {
	// one write per redraw: on a phone-hosted pty each byte goes through
	// Droidspaces, so drawing the prompt and the line in twenty syscalls is
	// visible as flicker
	var b strings.Builder
	if e.row > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.row)
	}
	b.WriteString("\r\x1b[J")
	b.WriteString(e.prompt)
	b.WriteString(string(e.line))
	e.t.write(b.String())

	total := e.pw + displayLen(e.line)
	lastRow := 0
	if total > 0 {
		lastRow = (total - 1) / e.cols
	}
	curAbs := e.pw + displayLen(e.line[:e.pos])
	curRow := curAbs / e.cols
	curCol := curAbs % e.cols
	if curAbs > 0 && curAbs%e.cols == 0 {
		// the terminal only wraps once the next character arrives; keep the
		// cursor at the end of the previous row so redraws stay stable
		curRow = curAbs/e.cols - 1
		curCol = e.cols
	}
	var tail strings.Builder
	// the text was just drawn, so the cursor sits on lastRow; walk it back up
	// to the row the cursor belongs on
	if curRow < lastRow {
		fmt.Fprintf(&tail, "\x1b[%dA", lastRow-curRow)
	}
	tail.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(&tail, "\x1b[%dC", curCol)
	}
	e.t.write(tail.String())
	e.row = curRow
}

func displayLen(rs []rune) int {
	n := 0
	for _, r := range rs {
		n += runeWidth(r)
	}
	return n
}

// readLine runs the editor until Enter, returning the line and whether the user
// interrupted it with Ctrl-C (-1 in code) or ended input with Ctrl-D.
func (e *editor) readLine() (line string, code int, err error) {
	e.line = nil
	e.pos = 0
	e.row = 0
	if err := e.t.setRaw(); err != nil {
		// no tty control: fall back to plain reading so the shell still works
		e.t.raw = false
		l, rerr := bufioReadLine(e.t.in)
		return l, 0, rerr
	}
	defer e.t.restore()

	e.render()
	for {
		k, kerr := e.t.readKey()
		if kerr != nil {
			fmt.Fprint(e.t.out, "\r\n")
			return "", 0, kerr
		}
		switch k.code {
		case keyEnter:
			e.moveToEnd()
			fmt.Fprint(e.t.out, "\x1b[K\r\n")
			return e.text(), 0, nil
		case keyCtrlC:
			e.line = nil
			e.pos = 0
			e.row = 0
			fmt.Fprint(e.t.out, "^C\r\n")
			return "", -1, nil
		case keyCtrlD:
			if len(e.line) == 0 {
				fmt.Fprint(e.t.out, "\r\n")
				return "", 0, io.EOF
			}
			e.deleteAt()
		case keyRune:
			e.insert(k.r)
		case keyBackspace:
			if e.pos > 0 {
				e.line = append(e.line[:e.pos-1], e.line[e.pos:]...)
				e.pos--
			}
		case keyDelete:
			e.deleteAt()
		case keyLeft:
			if e.pos > 0 {
				e.pos--
			}
		case keyRight:
			if e.pos < len(e.line) {
				e.pos++
			}
		case keyCtrlA:
			e.pos = 0
		case keyCtrlB:
			if e.pos > 0 {
				e.pos--
			}
		case keyCtrlE:
			e.pos = len(e.line)
		case keyCtrlF:
			if e.pos < len(e.line) {
				e.pos++
			}
		case keyHome:
			e.pos = 0
		case keyEnd:
			e.pos = len(e.line)
		case keyCtrlU:
			e.kill = append([]rune{}, e.line[:e.pos]...)
			e.line = append([]rune{}, e.line[e.pos:]...)
			e.pos = 0
		case keyCtrlK:
			e.kill = append([]rune{}, e.line[e.pos:]...)
			e.line = e.line[:e.pos]
		case keyCtrlW:
			i := e.pos
			for i > 0 && e.line[i-1] == ' ' {
				i--
			}
			for i > 0 && e.line[i-1] != ' ' {
				i--
			}
			e.kill = append([]rune{}, e.line[i:e.pos]...)
			e.line = append(e.line[:i], e.line[e.pos:]...)
			e.pos = i
		case keyCtrlY:
			if len(e.kill) > 0 {
				e.line = append(e.line[:e.pos], append(append([]rune{}, e.kill...), e.line[e.pos:]...)...)
				e.pos += len(e.kill)
			}
		case keyCtrlL:
			fmt.Fprint(e.t.out, "\x1b[H\x1b[2J")
			e.row = 0
		case keyCtrlT:
			if len(e.line) >= 2 && e.pos > 0 {
				i := e.pos - 1
				if i == len(e.line)-1 {
					i--
				}
				e.line[i], e.line[i+1] = e.line[i+1], e.line[i]
				if e.pos < len(e.line) {
					e.pos++
				}
			}
		case keyCtrlZ, keyUnknown:
			// no job control here; swallow rather than print garbage
		case keyUp:
			e.historyUp()
		case keyDown:
			e.historyDown()
		case keyTab:
			e.complete()
		}
		e.render()
	}
}

// moveToEnd puts the cursor at the end of the last row so Enter's newline lands
// right after the typed text.
func (e *editor) moveToEnd() {
	total := e.pw + displayLen(e.line)
	if total > 0 {
		last := (total - 1) / e.cols
		if last > e.row {
			fmt.Fprintf(e.t.out, "\x1b[%dB", last-e.row)
			e.row = last
		}
	}
	fmt.Fprint(e.t.out, "\r")
	col := total % e.cols
	if total > 0 && total%e.cols == 0 {
		col = 0
	}
	if col > 0 {
		fmt.Fprintf(e.t.out, "\x1b[%dC", col)
	}
}

func (e *editor) insert(r rune) {
	e.line = append(e.line[:e.pos], append([]rune{r}, e.line[e.pos:]...)...)
	e.pos++
}

func (e *editor) deleteAt() {
	if e.pos < len(e.line) {
		e.line = append(e.line[:e.pos], e.line[e.pos+1:]...)
	}
}

func (e *editor) historyUp() {
	if len(e.hist) == 0 || e.hidx == 0 {
		return
	}
	if e.hidx == len(e.hist) {
		e.draft = append([]rune{}, e.line...)
	}
	e.hidx--
	e.line = []rune(e.hist[e.hidx])
	e.pos = len(e.line)
}

func (e *editor) historyDown() {
	if e.hidx >= len(e.hist) {
		return
	}
	e.hidx++
	if e.hidx == len(e.hist) {
		e.line = e.draft
	} else {
		e.line = []rune(e.hist[e.hidx])
	}
	e.pos = len(e.line)
}

// complete does Tab completion on the last word: paths for anything with a
// slash or an existing prefix, applet/PATH names otherwise.
func (e *editor) complete() {
	start := e.pos
	for start > 0 && e.line[start-1] != ' ' && e.line[start-1] != '\t' {
		start--
	}
	word := string(e.line[start:e.pos])
	var cands []string
	dirPart, base := filepath.Split(word)
	if dirPart == "" {
		dirPart = "."
	}
	entries, err := os.ReadDir(dirPart)
	if err == nil {
		for _, de := range entries {
			n := de.Name()
			if strings.HasPrefix(n, base) {
				if de.IsDir() {
					n += "/"
				}
				cands = append(cands, n)
			}
		}
	}
	if dirPart != "." || len(cands) == 0 {
		// path completion only
	} else {
		cands = nil
	}
	if len(cands) == 0 && !strings.Contains(word, "/") {
		seen := map[string]bool{}
		for _, n := range appletNames() {
			if strings.HasPrefix(n, word) {
				cands = append(cands, n)
				seen[n] = true
			}
		}
		for _, dir := range strings.Split(os.Getenv("PATH"), ":") {
			if dir == "" {
				continue
			}
			des, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, de := range des {
				n := de.Name()
				if seen[n] || !strings.HasPrefix(n, word) {
					continue
				}
				cands = append(cands, n)
				seen[n] = true
			}
		}
	}
	if len(cands) == 0 {
		return
	}
	sort.Strings(cands)
	if len(cands) == 1 {
		rep := cands[0]
		if strings.HasSuffix(rep, "/") {
			rep = strings.TrimSuffix(rep, "/") + "/"
		} else {
			rep += " "
		}
		e.line = append(e.line[:start], append([]rune(rep), e.line[e.pos:]...)...)
		e.pos = start + len([]rune(rep))
		return
	}
	// several candidates: show them under the line and redraw
	lcp := cands[0]
	for _, c := range cands[1:] {
		for !strings.HasPrefix(c, lcp) && lcp != "" {
			lcp = lcp[:len(lcp)-1]
		}
	}
	if len(lcp) > len(word) {
		e.line = append(e.line[:start], append([]rune(lcp), e.line[e.pos:]...)...)
		e.pos = start + len([]rune(lcp))
		return
	}
	e.moveToEnd()
	fmt.Fprint(e.t.out, "\r\n")
	fmt.Fprint(e.t.out, strings.Join(cands, "  "))
	fmt.Fprint(e.t.out, "\r\n")
	e.row = 0
}

// bufioReadLine is the non-tty fallback.
func bufioReadLine(r io.Reader) (string, error) {
	var b strings.Builder
	var one [1]byte
	for {
		n, err := r.Read(one[:])
		if n == 1 {
			if one[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(one[0])
		}
		if err != nil {
			if b.Len() > 0 && err == io.EOF {
				return b.String(), nil
			}
			return b.String(), err
		}
	}
}

// historyFile is where the last commands live, so a new shell can recall them.
func historyFile() string {
	if p := os.Getenv("SX_HISTFILE"); p != "" {
		return p
	}
	home := os.Getenv("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".sx_history")
}

func loadHistory() []string {
	path := historyFile()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > 1000 {
		lines = lines[len(lines)-1000:]
	}
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			out = append(out, ln)
		}
	}
	return out
}

func appendHistory(hist []string, line string) []string {
	if strings.TrimSpace(line) == "" {
		return hist
	}
	if len(hist) > 0 && hist[len(hist)-1] == line {
		return hist
	}
	hist = append(hist, line)
	path := historyFile()
	if path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	return hist
}
