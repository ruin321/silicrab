package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// The installer owns the whole screen: it is the first thing a user sees after
// the live image boots, so it has to look deliberate. Everything here is plain
// ANSI - no curses, no ncurses, no terminfo database in the rootfs.

const (
	esc = "\x1b"
	// Silicrab's palette: carbon black background, silicon-grey text, one warm
	// accent for whatever needs attention.
	reset  = esc + "[0m"
	dim    = esc + "[2m"
	bold   = esc + "[1m"
	accent = esc + "[38;5;180m" // SiC amber
	green  = esc + "[38;5;114m"
	red    = esc + "[38;5;174m"
	bar    = esc + "[48;5;236m"
)

var out = os.Stdout

func w(s string) { out.WriteString(s) }

type Screen struct {
	cols, rows int
	drawn      int // how many body lines are on screen; used to clear the body
	bodyStart  int // screen row where the content area begins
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
	if s.cols > 76 {
		return 76
	}
	return s.cols - 2
}

// frame draws the fixed chrome: a header band with the product name and a
// footer with the one key the current page responds to.
func (s *Screen) frame(title, step, footer string) {
	w(esc + "[H")
	width := s.width()
	w(bar + bold + "  Silicrab Linux " + accent + "0.1 \"SiC\"" + reset + bar + dim)
	pad := width - 22 - len(stripANSI(title)) - len(stripANSI(step))
	if pad < 1 {
		pad = 1
	}
	w(strings.Repeat(" ", pad) + step + reset)
	w(esc + "[K\r\n")
	w(reset + "\r\n")
	if title != "" {
		w("  " + bold + title + reset + "\r\n\r\n")
	}
	s.drawn = 0
}

func (s *Screen) foot(text string) {
	w(esc + "[H") // not used: footer is drawn inline at the bottom instead
}

// body prints one indented line of page content.
func (s *Screen) body(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	for _, l := range strings.Split(line, "\n") {
		w("  " + l + reset + esc + "[K\r\n")
		s.drawn++
	}
}

func (s *Screen) blank() {
	w(esc + "[K\r\n")
	s.drawn++
}

// box draws a framed block of text, sized to the widest line.
func (s *Screen) box(lines []string, colour string) {
	inner := 0
	for _, l := range lines {
		if n := len([]rune(stripANSI(l))); n > inner {
			inner = n
		}
	}
	if inner > s.width()-4 {
		inner = s.width() - 4
	}
	w("  " + colour + "╭" + strings.Repeat("─", inner+2) + "╮" + reset + "\r\n")
	for _, l := range lines {
		n := len([]rune(stripANSI(l)))
		w("  " + colour + "│" + reset + " " + l + strings.Repeat(" ", inner-n+1) + colour + "│" + reset + "\r\n")
		s.drawn++
	}
	w("  " + colour + "╰" + strings.Repeat("─", inner+2) + "╯" + reset + "\r\n")
	s.drawn += 2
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

// menu shows a list, moves with arrows/j-k, returns the chosen index.
func (s *Screen) menu(items []string, sel int) int {
	first := s.drawn
	top := first + 2 // screen rows used so far + the two frame lines
	for {
		w(esc + fmt.Sprintf("[%d;1H", top))
		for i, it := range items {
			w(esc + "[K")
			if i == sel {
				w("  " + accent + "▸ " + bold + it + reset + esc + "[K\r\n")
			} else {
				w("   " + dim + it + reset + esc + "[K\r\n")
			}
		}
		w(esc + "[K")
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
	w("  " + bold + label + reset + "\r\n")
	w("  " + dim)
	if def != "" {
		w("[" + def + "] ")
	}
	w(reset + accent + "› " + reset)
	var buf []rune
	render := func() {
		w(esc + "[K\r" + "  " + dim)
		if def != "" {
			w("[" + def + "] ")
		}
		w(reset + accent + "› " + reset)
		if mask {
			w(strings.Repeat("*", len(buf)))
		} else {
			w(string(buf))
		}
	}
	render()
	for {
		k := readKey()
		switch {
		case k == keyEnter:
			val := string(buf)
			if val == "" {
				val = def
			}
			w(reset + "\r\n")
			return val, true
		case k == keyEsc || k == keyCtrlC:
			w(reset + "\r\n")
			return "", false
		case k == keyBackspace || k == keyCtrlH:
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
				render()
			}
		case k == keyCtrlU:
			buf = nil
			render()
		case k == keyCtrlW:
			for len(buf) > 0 && buf[len(buf)-1] == ' ' {
				buf = buf[:len(buf)-1]
			}
			for len(buf) > 0 && buf[len(buf)-1] != ' ' {
				buf = buf[:len(buf)-1]
			}
			render()
		case k > 0 && k < 0x110000:
			if r := rune(k); r >= 32 {
				buf = append(buf, r)
				render()
			}
		}
	}
}

// progress is a labelled bar updated in place.
func (s *Screen) progress(label string, pct int) {
	width := s.width() - 8
	if width < 20 {
		width = 20
	}
	fill := pct * width / 100
	w(esc + "[K" + "  " + fmt.Sprintf("%-22s", label) + accent + strings.Repeat("█", fill) + dim + strings.Repeat("░", width-fill) + reset + fmt.Sprintf(" %3d%%", pct) + "\r\n")
}

// step prints a one-line log entry that stays on screen.
func (s *Screen) step(ok bool, msg string) {
	mark := green + "  ✓" + reset
	if !ok {
		mark = red + "  ✗" + reset
	}
	w(mark + " " + msg + reset + "\r\n")
	s.drawn++
	s.logLines = append(s.logLines, msg)
}

func (s *Screen) wait(msg string) {
	w("\r\n  " + dim + msg + reset)
	readKey()
}

func (s *Screen) close() {
	w(esc + "[?25h" + esc + "[2J" + esc + "[H")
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
	keyEnter = '\r'
	keyEsc   = 0x1b
	keyCtrlC = 0x03
	keyCtrlH = 0x08
	keyCtrlP = 0x10
	keyCtrlN = 0x0e
	keyCtrlU = 0x15
	keyCtrlW = 0x17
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
	if c != 0x1b {
		return c
	}
	// escape: could be a bare Esc, or CSI / SS3 sequence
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
		// xterm sends ESC [ 1 ~ for Home, 3~ Delete, 4~ End, 5~ PgUp, 6~ PgDn
		c4 := readByte()
		if c4 != '~' {
			return keyEsc
		}
		switch c3 {
		case '1', '7':
			return keyHome
		case '2':
			return keyEsc // Insert: ignore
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
