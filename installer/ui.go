package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// The installer owns the whole screen: it is the first thing a user sees after
// the live image boots, so it has to look deliberate.
//
// Everything here is plain ANSI plus CP437 bytes, and that is a hard constraint
// rather than a preference. The console is a VGA text mode screen: its font is
// the 8x16 CP437 set, so a Unicode box character has no glyph and comes out as a
// block, and a Chinese character comes out as two blocks. The frame, the bar and
// the arrows therefore use single bytes that map to real glyphs (0xC9 is the
// top-left double corner, 0xDB a solid block), and all text is ASCII. Colours are
// the 16 the console can actually show; 256-colour SGR is ignored there.

const (
	esc = "\x1b"

	// Silicrab's palette: silicon-grey text, one warm accent for whatever needs
	// attention, and reverse video for bands - which is how installers have
	// marked a title bar since DOS.
	reset  = esc + "[0m"
	bold   = esc + "[1m"
	accent = esc + "[1;33m" // bright amber
	green  = esc + "[1;32m"
	red    = esc + "[1;31m"
	cyan   = esc + "[1;36m"
	white  = esc + "[1;37m"
	grey   = esc + "[0;37m"
	rev    = esc + "[7m" // reverse video: a band
)

// CP437 glyphs, written as raw bytes because that is what the console decodes.
const (
	gTL  = "\xc9" // double top-left corner
	gTR  = "\xbb"
	gBL  = "\xc8"
	gBR  = "\xbc"
	gHZ  = "\xcd" // double horizontal
	gVT  = "\xba" // double vertical
	gBlk = "\xdb" // solid block
	gShd = "\xb0" // light shade
	gArr = "\x10" // arrow right
	gOK  = "\xfb" // check mark
	gBad = "\xfe" // solid square, used for failures
)

var out = os.Stdout

func w(s string) { out.WriteString(s) }

// Screen is a fixed frame with a content area inside it. Every drawing call
// positions itself absolutely, so nothing scrolls: a scrolled text screen would
// push the frame off the top and ruin the only thing that makes this look like
// an installer.
type Screen struct {
	cols, rows int
	cur        int // current content row
	top, bot   int // first and last usable content row
	logLines   []string
}

func newScreen() *Screen {
	s := &Screen{}
	s.measure()
	w(esc + "[?25l" + esc + "[2J" + esc + "[H") // hide cursor, clear
	return s
}

func (s *Screen) measure() {
	var ws struct{ r, c, x, y uint16 }
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(1), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws))); errno == 0 {
		s.cols, s.rows = int(ws.c), int(ws.r)
	}
	if s.cols < 40 {
		s.cols = 80
	}
	if s.rows < 12 {
		s.rows = 24
	}
}

func (s *Screen) width() int {
	if s.cols > 78 {
		return 78
	}
	return s.cols - 2
}

// at moves the cursor to a 1-based screen position.
func (s *Screen) at(row, col int) {
	w(fmt.Sprintf("%s[%d;%dH", esc, row, col))
}

// frame paints the chrome: a title band across the top holding the product name
// and the step, a double-line box around the content, and a reverse-video status
// band at the bottom holding the keys the page responds to.
func (s *Screen) frame(title, step, footer string) {
	w(esc + "[2J")
	inner := s.width()
	s.top, s.bot = 3, s.rows-3
	if s.bot < s.top+4 {
		s.bot = s.top + 4
	}

	// title band: reverse video, full width
	left := " Silicrab Linux 0.1 \"SiC\" "
	pad := s.cols - len(left) - len(step) - 2
	if pad < 1 {
		pad = 1
	}
	s.at(1, 1)
	w(rev + bold + left + strings.Repeat(gHZ, pad) + " " + step + " " + reset)

	// box around the content
	s.at(2, 1)
	w(cyan + gTL + strings.Repeat(gHZ, inner) + gTR + reset)
	for row := s.top; row <= s.bot; row++ {
		s.at(row, 1)
		w(cyan + gVT + reset)
		s.at(row, inner+2)
		w(cyan + gVT + reset)
	}
	s.at(s.bot+1, 1)
	w(cyan + gBL + strings.Repeat(gHZ, inner) + gBR + reset)

	if title != "" {
		s.cur = s.top
		s.at(s.cur, 3)
		w(white + title + reset)
		s.cur++
	}

	// status band at the very bottom
	s.at(s.rows, 1)
	if footer == "" {
		footer = "Enter  continue    Esc  back"
	}
	text := " " + footer + " "
	if len(text) > s.cols {
		text = text[:s.cols]
	}
	w(rev + text + strings.Repeat(" ", max(0, s.cols-len(text))) + reset)
	s.cur = s.top + 3
}

// label writes a line of text at the current content row.
func (s *Screen) label(col int, format string, a ...any) {
	if s.cur > s.bot {
		return
	}
	s.at(s.cur, col)
	w(esc + "[K" + fmt.Sprintf(format, a...) + reset)
	s.cur++
}

// body is label at column 3, the usual content indent.
func (s *Screen) body(format string, a ...any) {
	for _, l := range strings.Split(fmt.Sprintf(format, a...), "\n") {
		s.label(3, "%s", l)
	}
}

func (s *Screen) blank() { s.cur++ }

// box draws a framed block inside the content area, sized to its widest line.
func (s *Screen) box(lines []string, colour string) {
	inner := 0
	for _, l := range lines {
		if n := len(stripANSI(l)); n > inner {
			inner = n
		}
	}
	if inner > s.width()-6 {
		inner = s.width() - 6
	}
	s.at(s.cur, 3)
	w(colour + gTL + strings.Repeat(gHZ, inner+2) + gTR + reset)
	s.cur++
	for _, l := range lines {
		if s.cur > s.bot {
			return
		}
		n := len(stripANSI(l))
		s.at(s.cur, 3)
		w(colour + gVT + reset + " " + l + strings.Repeat(" ", max(0, inner-n+1)) + colour + gVT + reset)
		s.cur++
	}
	if s.cur > s.bot {
		return
	}
	s.at(s.cur, 3)
	w(colour + gBL + strings.Repeat(gHZ, inner+2) + gBR + reset)
	s.cur++
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// menu shows a list, moves with arrows/j-k, returns the chosen index. The
// selected row is reverse video across the content width: readable from across a
// room, and it needs no glyph the font lacks.
func (s *Screen) menu(items []string, sel int) int {
	first := s.cur
	for {
		for i, it := range items {
			row := first + i
			if row > s.bot {
				break
			}
			s.at(row, 3)
			line := stripANSI(it)
			pad := s.width() - len(line) - 2
			if pad < 0 {
				pad = 0
			}
			if i == sel {
				w(rev + bold + " " + gArr + " " + line + strings.Repeat(" ", pad) + reset)
			} else {
				w(esc + "[K" + "   " + grey + line + reset)
			}
		}
		switch k := readKey(); k {
		case keyUp, keyCtrlP:
			if sel > 0 {
				sel--
			}
		case keyDown, keyCtrlN:
			if sel < len(items)-1 {
				sel++
			}
		case keyHome:
			sel = 0
		case keyEnd:
			sel = len(items) - 1
		case keyEnter:
			return sel
		case keyEsc:
			return -1
		}
	}
}

// input reads a line with an optional default and optional masking.
func (s *Screen) input(label, def string, mask bool) (string, bool) {
	return s.inputAt(s.cur, label, def, mask)
}

// inputAt paints a field at an absolute row, so a page can show a whole form at
// once instead of one field after another on a moving cursor.
func (s *Screen) inputAt(row int, label, def string, mask bool) (string, bool) {
	if row > s.bot-2 {
		return "", false
	}
	draw := func(buf []rune) {
		s.at(row, 3)
		w(esc + "[K" + white + label + reset)
		s.at(row+1, 3)
		w(esc + "[K" + cyan + "> " + reset)
		if def != "" && len(buf) == 0 {
			w(grey + "[" + def + "]" + reset)
		} else if mask {
			w(accent + strings.Repeat("*", len(buf)) + reset)
		} else {
			w(accent + string(buf) + reset)
		}
		s.at(row+1, 5+len(buf))
	}
	var buf []rune
	draw(buf)
	s.cur = row + 3
	for {
		k := readKey()
		switch {
		case k == keyEnter:
			val := string(buf)
			if val == "" {
				val = def
			}
			return val, true
		case k == keyEsc || k == keyCtrlC:
			return "", false
		case k == keyBackspace || k == keyCtrlH:
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
				draw(buf)
			}
		case k == keyCtrlU:
			buf = nil
			draw(buf)
		case k == keyCtrlW:
			for len(buf) > 0 && buf[len(buf)-1] == ' ' {
				buf = buf[:len(buf)-1]
			}
			for len(buf) > 0 && buf[len(buf)-1] != ' ' {
				buf = buf[:len(buf)-1]
			}
			draw(buf)
		case k > 0 && k < 0x110000:
			if r := rune(k); r >= 32 && r < 127 {
				buf = append(buf, r)
				draw(buf)
			}
		}
	}
}

// progress draws a labelled bar in place. The fill is CP437's solid block over
// its light shade, which is what a text-mode installer has always used.
func (s *Screen) progress(label string, pct int) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	width := s.width() - 32
	if width < 10 {
		width = 10
	}
	fill := pct * width / 100
	s.at(s.bot, 3)
	w(esc + "[K" + white + fmt.Sprintf("%-20s", label) + reset +
		accent + strings.Repeat(gBlk, fill) + grey + strings.Repeat(gShd, width-fill) +
		reset + fmt.Sprintf(" %3d%%", pct))
}

// step prints a one-line log entry that stays on screen.
func (s *Screen) step(ok bool, msg string) {
	if s.cur > s.bot {
		return
	}
	mark := green + "  " + gOK + " "
	if !ok {
		mark = red + "  " + gBad + " "
	}
	s.at(s.cur, 1)
	w(esc + "[K" + mark + reset + " " + msg + reset)
	s.cur++
	s.logLines = append(s.logLines, msg)
}

func (s *Screen) wait(msg string) {
	if s.cur > s.bot-1 {
		return
	}
	s.at(s.cur+1, 3)
	w(grey + msg + reset)
	readKey()
}

func (s *Screen) close() {
	w(esc + "[?25h" + esc + "[2J" + esc + "[H")
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// --- key decoding -----------------------------------------------------------

const (
	keyUp = 0x100000 + iota
	keyDown
	keyLeft
	keyRight
	keyHome
	keyEnd
	keyDelete
	keyPgUp
	keyPgDn
	keyEnter     = '\r'
	keyEsc       = 0x1b
	keyCtrlC     = 0x03
	keyCtrlH     = 0x08
	keyCtrlP     = 0x10
	keyCtrlN     = 0x0e
	keyCtrlU     = 0x15
	keyCtrlW     = 0x17
	keyBackspace = 0x7f
)

// rawMode puts the terminal into byte-at-a-time mode and restores it on exit.
func rawMode() func() {
	var old syscall.Termios
	if _, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(0), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&old)), 0, 0, 0); errno != 0 {
		return func() {}
	}
	raw := old
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Iflag &^= syscall.IXON | syscall.ICRNL
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	syscall.Syscall6(syscall.SYS_IOCTL, uintptr(0), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&raw)), 0, 0, 0)
	return func() {
		syscall.Syscall6(syscall.SYS_IOCTL, uintptr(0), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&old)), 0, 0, 0)
	}
}

var pending []byte

func readByte() int {
	if len(pending) > 0 {
		b := pending[0]
		pending = pending[1:]
		return int(b)
	}
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if n == 1 {
			return int(b[0])
		}
		if err != nil {
			return -1
		}
	}
}

func readKey() int {
	c := readByte()
	if c < 0 {
		return keyEsc
	}
	if c == 0x0a {
		// A boot console can hand over LF where a terminal sends CR; treat both
		// as Enter, otherwise a menu driven from the VGA console ignores it.
		return keyEnter
	}
	if c != 0x1b {
		return c
	}
	c2 := readByte()
	if c2 < 0 {
		return keyEsc
	}
	if c2 != '[' && c2 != 'O' {
		pending = append([]byte{byte(c2)}, pending...)
		return keyEsc
	}
	c3 := readByte()
	if c3 < 0 {
		return keyEsc
	}
	switch c3 {
	case 'A':
		return keyUp
	case 'B':
		return keyDown
	case 'C':
		return keyRight
	case 'D':
		return keyLeft
	case 'H':
		return keyHome
	case 'F':
		return keyEnd
	case '1', '2', '3', '4', '5', '6', '7', '8':
		c4 := readByte()
		if c4 != '~' {
			return keyEsc
		}
		switch c3 {
		case '1', '7':
			return keyHome
		case '2':
			return keyEsc
		case '3':
			return keyDelete
		case '4', '8':
			return keyEnd
		case '5':
			return keyPgUp
		case '6':
			return keyPgDn
		}
	}
	return keyEsc
}
