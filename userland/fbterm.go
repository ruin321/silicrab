package main

// A framebuffer terminal for the console.
//
// Why this exists: after the installer hands the panel back, the shell used to
// run on the kernel's fbcon text console, which is a fixed grid of a fixed
// font -- 8x16 or TER16x32, 80 columns whatever the panel is, no zoom, and every
// glyph a 1-bit bitmap. On a 1024x768 panel that reads as cramped and blurry at
// the same time, and there is no way to make it fit.
//
// So sx draws its own terminal: DejaVu Sans Mono + Noto CJK coverage maps baked
// into font.bin, alpha blended into a back buffer, the grid recomputed from the
// real panel size (so it fits whatever GRUB configured), F11/F12 to zoom, and
// Shift+PgUp/PgDn for scrollback. The shell itself runs on a pty, so the line
// editor keeps working unchanged: it asks TIOCGWINSZ and gets our grid.
//
// The kernel console is put in KD_GRAPHICS mode while we own the panel, so kernel
// messages (and a panic dump) do not appear here. F10 hands the panel back to
// fbcon for good and lets init drop to the kernel console shell; the GRUB menu's
// "no framebuffer" and "serial console only" entries do the same from the start.

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

//go:embed font.bin
var fontPacked []byte

const (
	kdsetmode   = 0x4B3A
	kdGraphics  = 0x01
	kdText      = 0x00
	fbioGetVars = 0x4600
	fbioGetFix  = 0x4602
	tiocgptn    = 0x80045430
	tiocsptlck  = 0x40045431
	tiocswinsz  = 0x5414
	vtActivate  = 0x5606
)

type bitfield struct{ Offset, Length, MsbRight uint32 }

type fbVarScreen struct {
	Xres, Yres, XresV, YresV, Xoffset, Yoffset uint32
	BitsPerPixel, Grayscale                    uint32
	Red, Green, Blue, Transp                   bitfield
	Nonstd, Activate                           uint32
	Height, Width, AccelFlags                  uint32
	Pixclock                                   uint32
	LeftMargin, RightMargin                    uint32
	UpperMargin, LowerMargin                   uint32
	HsyncLen, VsyncLen, Sync                   uint32
	Vmode, Rotate, Colorspace                   uint32
	Reserved                                   [4]uint32
}

type fbFixScreen struct {
	ID        [16]byte
	SmemStart uint64
	SmemLen   uint32
	Type      uint32
	TypeAux   uint32
	Visual    uint32
	Xpanstep  uint16
	Ypanstep  uint16
	Ywrapstep uint16
	_         uint16
	LineLen   uint32
	MmioStart uint64
	MmioLen   uint32
	Accel     uint32
	Caps      uint16
	Reserved  [2]uint16
}

// ioctlVal issues an ioctl whose argument is a plain value, not a pointer.
func ioctlVal(fd int, req uintptr, v uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, v); e != 0 {
		return e
	}
	return nil
}

func ioctlPtr(fd int, req uintptr, p unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(p)); e != 0 {
		return e
	}
	return nil
}

// ---- framebuffer ----

type framebuf struct {
	f                    *os.File
	W, H, stride, bpp    int
	pix                  []byte
	buf                  []uint32 // back buffer, 0x00RRGGBB
	red, green, blue     bitfield
}

func openFramebuf(path string) (*framebuf, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	var v fbVarScreen
	if err := ioctlPtr(int(f.Fd()), fbioGetVars, unsafe.Pointer(&v)); err != nil {
		f.Close()
		return nil, err
	}
	var fx fbFixScreen
	if err := ioctlPtr(int(f.Fd()), fbioGetFix, unsafe.Pointer(&fx)); err != nil {
		f.Close()
		return nil, err
	}
	if v.BitsPerPixel != 32 && v.BitsPerPixel != 16 {
		f.Close()
		return nil, syscall.EINVAL
	}
	stride := int(fx.LineLen)
	size := stride * int(v.YresV)
	if size < stride*int(v.Yres) {
		size = stride * int(v.Yres)
	}
	pix, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, err
	}
	fb := &framebuf{f: f, W: int(v.Xres), H: int(v.Yres), stride: stride, bpp: int(v.BitsPerPixel),
		pix: pix, red: v.Red, green: v.Green, blue: v.Blue}
	fb.buf = make([]uint32, fb.W*fb.H)
	return fb, nil
}

// refit re-reads the panel geometry and remaps the framebuffer if it changed.
// A mode switch under us (fbcon bounce, another driver taking over) would
// otherwise leave the terminal drawing into a stale mapping.
func (fb *framebuf) refit() bool {
	var v fbVarScreen
	if err := ioctlPtr(int(fb.f.Fd()), fbioGetVars, unsafe.Pointer(&v)); err != nil {
		return false
	}
	var fx fbFixScreen
	if err := ioctlPtr(int(fb.f.Fd()), fbioGetFix, unsafe.Pointer(&fx)); err != nil {
		return false
	}
	w, h, stride := int(v.Xres), int(v.Yres), int(fx.LineLen)
	if w == fb.W && h == fb.H && stride == fb.stride && int(v.BitsPerPixel) == fb.bpp {
		return false
	}
	if v.BitsPerPixel != 32 && v.BitsPerPixel != 16 {
		return false
	}
	size := stride * int(v.YresV)
	if size < stride*h {
		size = stride * h
	}
	pix, err := syscall.Mmap(int(fb.f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return false
	}
	_ = syscall.Munmap(fb.pix)
	fb.pix = pix
	fb.W, fb.H, fb.stride, fb.bpp = w, h, stride, int(v.BitsPerPixel)
	fb.red, fb.green, fb.blue = v.Red, v.Green, v.Blue
	fb.buf = make([]uint32, w*h)
	return true
}

func (fb *framebuf) pack(c uint32) uint32 {
	r := (c >> 16) & 0xff
	g := (c >> 8) & 0xff
	b := c & 0xff
	if fb.bpp == 16 {
		return (r>>(8-fb.red.Length))<<fb.red.Offset&(1<<fb.red.Length-1) |
			(g>>(8-fb.green.Length))<<fb.green.Offset&((1<<fb.green.Length-1)<<fb.green.Offset) |
			(b>>(8-fb.blue.Length))<<fb.blue.Offset&((1<<fb.blue.Length-1)<<fb.blue.Offset)
	}
	return (r>>(8-fb.red.Length))<<fb.red.Offset |
		(g>>(8-fb.green.Length))<<fb.green.Offset |
		(b>>(8-fb.blue.Length))<<fb.blue.Offset
}

// flush copies the given rows of the back buffer to the device.
func (fb *framebuf) flush(rows []int) {
	for _, y := range rows {
		if y < 0 || y >= fb.H {
			continue
		}
		if fb.bpp == 32 {
			for x := 0; x < fb.W; x++ {
				binary.LittleEndian.PutUint32(fb.pix[y*fb.stride+x*4:], fb.pack(fb.buf[y*fb.W+x]))
			}
			continue
		}
		for x := 0; x < fb.W; x++ {
			binary.LittleEndian.PutUint16(fb.pix[y*fb.stride+x*2:], uint16(fb.pack(fb.buf[y*fb.W+x])))
		}
	}
}

func (fb *framebuf) fill(x, y, w, h int, c uint32) {
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	if x+w > fb.W {
		w = fb.W - x
	}
	if y+h > fb.H {
		h = fb.H - y
	}
	for j := y; j < y+h; j++ {
		row := fb.buf[j*fb.W:]
		for i := x; i < x+w; i++ {
			row[i] = c
		}
	}
}

// blend puts one coverage-map pixel of colour c over the buffer.
func (fb *framebuf) blend(x, y int, c uint32, a uint32) {
	if a == 0 || x < 0 || y < 0 || x >= fb.W || y >= fb.H {
		return
	}
	i := y*fb.W + x
	if a >= 255 {
		fb.buf[i] = c
		return
	}
	bg := fb.buf[i]
	cr := (c >> 16) & 0xff
	cg := (c >> 8) & 0xff
	cb := c & 0xff
	br := (bg >> 16) & 0xff
	bg_ := (bg >> 8) & 0xff
	bb := bg & 0xff
	r := (cr*a + br*(255-a)) / 255
	g := (cg*a + bg_*(255-a)) / 255
	b := (cb*a + bb*(255-a)) / 255
	fb.buf[i] = r<<16 | g<<8 | b
}

// ---- font atlas ----

type glyphSet struct {
	adv, cellH, asc int
	latinIdx        map[rune]int
	latinBM         []byte
	wideIdx         map[rune]int
	wideBM          []byte
	wideW           int
}

func (g *glyphSet) latin(r rune) ([]byte, bool) {
	i, ok := g.latinIdx[r]
	if !ok {
		return nil, false
	}
	n := g.adv * g.cellH
	return g.latinBM[i*n : (i+1)*n], true
}

func (g *glyphSet) wide(r rune) ([]byte, bool) {
	i, ok := g.wideIdx[r]
	if !ok {
		return nil, false
	}
	n := g.wideW * g.cellH
	return g.wideBM[i*n : (i+1)*n], true
}

var fontSets []glyphSet

func loadFont(data []byte) error {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(raw) < 2 || raw[0] != 1 {
		return fmt.Errorf("font.bin: unknown version")
	}
	n := int(raw[1])
	off := 2
	for s := 0; s < n; s++ {
		if off+12 > len(raw) {
			return fmt.Errorf("font.bin: truncated set header")
		}
		g := glyphSet{}
		g.adv = int(binary.LittleEndian.Uint16(raw[off:]))
		g.cellH = int(binary.LittleEndian.Uint16(raw[off+2:]))
		g.asc = int(binary.LittleEndian.Uint16(raw[off+4:]))
		_ = binary.LittleEndian.Uint16(raw[off+6:]) // reserved (same as adv)
		nLatin := int(binary.LittleEndian.Uint16(raw[off+8:]))
		nWide := int(binary.LittleEndian.Uint16(raw[off+10:]))
		off += 12
		runes := make([]rune, nWide)
		for i := 0; i < nWide; i++ {
			runes[i] = rune(binary.LittleEndian.Uint32(raw[off:]))
			off += 4
		}
		g.wideW = 2 * g.adv
		latinBytes := nLatin * g.adv * g.cellH
		if off+latinBytes > len(raw) {
			return fmt.Errorf("font.bin: truncated latin block")
		}
		g.latinBM = raw[off : off+latinBytes]
		off += latinBytes
		wideBytes := nWide * g.wideW * g.cellH
		if off+wideBytes > len(raw) {
			return fmt.Errorf("font.bin: truncated wide block")
		}
		g.wideBM = raw[off : off+wideBytes]
		off += wideBytes
		g.latinIdx = make(map[rune]int, nLatin)
		// rebuild the ordering the baker used: 32..255 plus extras, sorted
		latinRunes := make([]rune, 0, nLatin)
		for r := rune(32); r < 256; r++ {
			latinRunes = append(latinRunes, r)
		}
		extras := extraGlyphs()
		latinRunes = append(latinRunes, extras...)
		sortRunes(latinRunes)
		if len(latinRunes) > nLatin {
			latinRunes = latinRunes[:nLatin]
		}
		for i, r := range latinRunes {
			g.latinIdx[r] = i
		}
		g.wideIdx = make(map[rune]int, nWide)
		for i, r := range runes {
			g.wideIdx[r] = i
		}
		fontSets = append(fontSets, g)
	}
	return nil
}

func sortRunes(rs []rune) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && rs[j] < rs[j-1]; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

// extraGlyphs mirrors the EXTRA list in mkfont.py.
func extraGlyphs() []rune {
	var out []rune
	for i := 0; i < 0x30; i++ {
		out = append(out, 0x2500+rune(i))
	}
	for i := 0; i < 0x20; i++ {
		out = append(out, 0x2550+rune(i))
	}
	for i := 0; i < 0x20; i++ {
		out = append(out, 0x2580+rune(i))
	}
	for i := 0; i < 0x10; i++ {
		out = append(out, 0x2190+rune(i))
	}
	out = append(out, 0x2022, 0x2026, 0x2713, 0x2717, 0x00b7, 0x00d7, 0x00b1)
	return out
}

// ---- colours ----

var palette = [256]uint32{
	0x000000, 0xcd3131, 0x0dbc79, 0xe5e510, 0x2472c8, 0xbc3fbc, 0x11a8cd, 0xe5e5e5,
	0x666666, 0xf14c4c, 0x23d18b, 0xf5f543, 0x3b8eea, 0xd670d6, 0x29b8db, 0xffffff,
}

func init() {
	// the 256-colour cube, for programs that ask for it
	steps := []uint32{0, 95, 135, 175, 215, 255}
	for r := 0; r < 6; r++ {
		for g := 0; g < 6; g++ {
			for b := 0; b < 6; b++ {
				palette[16+r*36+g*6+b] = steps[r]<<16 | steps[g]<<8 | steps[b]
			}
		}
	}
	for i := 0; i < 24; i++ {
		v := uint32(8 + i*10)
		palette[232+i] = v<<16 | v<<8 | v
	}
}

const (
	colBg   = uint32(0x0d1117)
	colFg   = uint32(0xd7dde6)
)

// ---- cells ----

type cell struct {
	r    rune
	fg   uint32
	bg   uint32
	wide bool // first half of a double-width glyph
	cont bool // second half
}

// ---- terminal ----

type fterm struct {
	fb     *framebuf
	tty    *os.File
	pty    *os.File
	fi     int // font size index
	cols   int
	rows   int
	grid   []cell
	alt    []cell
	inAlt  bool
	cy, cx int
	wrap   bool
	fg, bg uint32
	top    int // scroll region, inclusive, 0-based
	bot    int
	savedX int
	savedY int
	sb     [][]cell // scrollback, oldest first
	sbOff  int      // lines scrolled back from the live screen
	dirty  []bool
	cursor bool // blinking block cursor
	leave  bool // F10: give the panel back to the kernel console for good
	kb     *term
	mu     sync.Mutex
}

func newFTerm(fb *framebuf, tty *os.File) *fterm {
	t := &fterm{fb: fb, tty: tty, fg: colFg, bg: colBg, cursor: true}
	// Fit the panel instead of guessing, and err on the readable side: the
	// biggest size that still leaves a sane terminal (>=64 columns, >=20 rows).
	// A 1024x768 panel then gets 24px / 68x25 rather than a 14px 113-column
	// hairline; F11 is the way to trade size back for columns.
	t.resize(t.bestSize())
	return t
}

func (t *fterm) font() *glyphSet { return &fontSets[t.fi] }

// resize recomputes the grid for the current font and panel, keeping the tail of
// what was on screen.
// bestSize picks the largest font that keeps a usable grid on this panel.
func (t *fterm) bestSize() int {
	best := 0
	for i := len(fontSets) - 1; i >= 0; i-- {
		g := &fontSets[i]
		if g.adv == 0 || g.cellH == 0 {
			continue
		}
		if t.fb.W/g.adv >= 64 && t.fb.H/g.cellH >= 20 {
			return i
		}
	}
	return best
}

func (t *fterm) resize(fi int) {
	if fi < 0 {
		fi = 0
	}
	if fi >= len(fontSets) {
		fi = len(fontSets) - 1
	}
	t.fi = fi
	g := t.font()
	cols := t.fb.W / g.adv
	rows := t.fb.H / g.cellH
	if cols < 20 {
		cols = 20
	}
	if rows < 6 {
		rows = 6
	}
	old := t.grid
	oldCols, oldRows := t.cols, t.rows
	t.cols, t.rows = cols, rows
	t.grid = make([]cell, cols*rows)
	for i := range t.grid {
		t.grid[i] = cell{r: ' ', fg: t.fg, bg: t.bg}
	}
	if oldCols > 0 && oldRows > 0 {
		keep := rows
		if oldRows < keep {
			keep = oldRows
		}
		for r := 0; r < keep; r++ {
			src := old[(oldRows-keep+r)*oldCols:]
			dst := t.grid[r*cols:]
			n := oldCols
			if n > cols {
				n = cols
			}
			copy(dst[:n], src[:n])
		}
		if oldRows > keep {
			// lines that no longer fit move into the scrollback
			for r := 0; r < oldRows-keep; r++ {
				t.pushScrollback(old[r*oldCols : (r+1)*oldCols])
			}
		}
		t.cy = clampInt(t.cy-(oldRows-keep), 0, rows-1)
	}
	t.top, t.bot = 0, rows-1
	t.cx = clampInt(t.cx, 0, cols-1)
	t.cy = clampInt(t.cy, 0, rows-1)
	if t.pty != nil {
		t.setWinSize()
	}
	t.markAll()
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (t *fterm) setWinSize() {
	var ws winsize
	ws.rows = uint16(t.rows)
	ws.cols = uint16(t.cols)
	ws.xpixel = uint16(t.fb.W)
	ws.ypixel = uint16(t.fb.H)
	ioctlPtr(int(t.pty.Fd()), tiocswinsz, unsafe.Pointer(&ws))
}

func (t *fterm) markAll() {
	t.dirty = make([]bool, t.rows)
	for i := range t.dirty {
		t.dirty[i] = true
	}
}

func (t *fterm) markRow(y int) {
	if y >= 0 && y < len(t.dirty) {
		t.dirty[y] = true
	}
}

func (t *fterm) pushScrollback(line []cell) {
	cp := make([]cell, len(line))
	copy(cp, line)
	t.sb = append(t.sb, cp)
	if len(t.sb) > 2000 {
		t.sb = t.sb[len(t.sb)-2000:]
	}
}

func (t *fterm) line(y int) []cell { return t.grid[y*t.cols : (y+1)*t.cols] }

func (t *fterm) clearRegion(y int) {
	row := t.line(y)
	for i := range row {
		row[i] = cell{r: ' ', fg: t.fg, bg: t.bg}
	}
	t.markRow(y)
}

func (t *fterm) scrollUp(top, bot, n int) {
	if n <= 0 || top > bot {
		return
	}
	if n > bot-top+1 {
		n = bot - top + 1
	}
	if top == 0 && !t.inAlt {
		// keep the lines that leave the screen
		for i := 0; i < n; i++ {
			t.pushScrollback(t.line(top + i))
		}
	}
	copy(t.grid[top*t.cols:], t.grid[(top+n)*t.cols:(bot+1)*t.cols])
	for y := bot - n + 1; y <= bot; y++ {
		t.clearRegion(y)
	}
	for y := top; y <= bot; y++ {
		t.markRow(y)
	}
}

func (t *fterm) scrollDown(top, bot, n int) {
	if n <= 0 || top > bot {
		return
	}
	if n > bot-top+1 {
		n = bot - top + 1
	}
	copy(t.grid[(top+n)*t.cols:], t.grid[top*t.cols:(bot-n+1)*t.cols])
	for y := top; y < top+n; y++ {
		t.clearRegion(y)
	}
	for y := top; y <= bot; y++ {
		t.markRow(y)
	}
}

func (t *fterm) newline() {
	if t.cy == t.bot {
		t.scrollUp(t.top, t.bot, 1)
		return
	}
	if t.cy < t.rows-1 {
		t.cy++
	}
}

func (t *fterm) putRune(r rune) {
	if t.wrap {
		t.cx = 0
		t.newline()
		t.wrap = false
	}
	w := runeWidth(r)
	if w == 0 {
		return
	}
	if w == 2 && t.cx == t.cols-1 {
		t.cx = 0
		t.newline()
	}
	row := t.line(t.cy)
	row[t.cx] = cell{r: r, fg: t.fg, bg: t.bg, wide: w == 2}
	if w == 2 && t.cx+1 < t.cols {
		row[t.cx+1] = cell{r: r, fg: t.fg, bg: t.bg, cont: true}
	}
	t.markRow(t.cy)
	t.cx += w
	if t.cx >= t.cols {
		t.cx = t.cols - 1
		t.wrap = true
	}
}

// ---- escape sequences ----

func (t *fterm) feed(data []byte) {
	// The parser is fed byte at a time and keeps its state across reads: an
	// escape sequence can be split by the pty reader at any point.
	for _, b := range data {
		t.byteIn(b)
	}
}

var pstate int
var pbuf []byte
var pparams []int
var pprivate bool

func (t *fterm) byteIn(b byte) {
	switch pstate {
	case 0:
		switch {
		case b == 0x1b:
			pstate, pbuf, pparams, pprivate = 1, nil, nil, false
		case b == '\r':
			t.cx, t.wrap = 0, false
		case b == '\n' || b == 0x0b || b == 0x0c:
			t.newline()
			t.wrap = false
		case b == 0x08:
			if t.cx > 0 {
				t.cx--
			}
			t.wrap = false
		case b == '\t':
			nx := ((t.cx / 8) + 1) * 8
			for t.cx < nx && t.cx < t.cols-1 {
				t.putRune(' ')
			}
		case b == 0x07:
			// bell: no sound on a bare framebuffer
		case b == 0x0e || b == 0x0f:
			// charset shifts, ignored
		case b < 0x20:
			// other control characters are ignored
		default:
			// UTF-8, possibly split across reads
			pending = append(pending, b)
			r, size := utf8.DecodeRune(pending)
			if r == utf8.RuneError && size <= 1 && len(pending) < 4 && !utf8.FullRune(pending) {
				return
			}
			pending = pending[:0]
			t.putRune(r)
		}
	case 1: // after ESC
		switch b {
		case '[':
			pstate, pbuf, pparams, pprivate = 2, nil, nil, false
		case ']':
			pstate, pbuf = 3, nil
		case '(', ')', '*', '+':
			pstate = 4 // charset designator: eat one byte
		case '=', '>':
			pstate = 0
		case 'M':
			// reverse index
			if t.cy == t.top {
				t.scrollDown(t.top, t.bot, 1)
			} else if t.cy > 0 {
				t.cy--
			}
			pstate = 0
		case 'D':
			t.newline()
			pstate = 0
		case 'E':
			t.cx = 0
			t.newline()
			pstate = 0
		default:
			pstate = 0
		}
	case 2: // CSI
		switch {
		case b >= '0' && b <= '9':
			pbuf = append(pbuf, b)
		case b == ';' || b == ':':
			pparams = append(pparams, atoiBytes(pbuf))
			pbuf = nil
		case b == '?':
			pprivate = true
		case b >= 0x40 && b <= 0x7e:
			if pbuf != nil || len(pparams) == 0 {
				pparams = append(pparams, atoiBytes(pbuf))
			}
			t.csi(b, pparams, pprivate)
			pstate, pbuf = 0, nil
		case b >= 0x20 && b <= 0x2f:
			// intermediate bytes: ignore
		default:
			pstate = 0
		}
	case 3: // OSC, ended by BEL or ST
		if b == 0x07 {
			pstate = 0
		}
		if b == 0x1b {
			pstate = 5
		}
	case 5: // ST after ESC in OSC
		pstate = 0
	case 4:
		pstate = 0
	}
}

var pending []byte

func atoiBytes(b []byte) int {
	n := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func param(ps []int, i, def int) int {
	if i < len(ps) {
		if ps[i] == 0 && def > 0 {
			return def
		}
		return ps[i]
	}
	return def
}

func (t *fterm) csi(final byte, ps []int, priv bool) {
	switch final {
	case 'A':
		t.cy = clampInt(t.cy-param(ps, 0, 1), t.top, t.bot)
		t.wrap = false
	case 'B':
		t.cy = clampInt(t.cy+param(ps, 0, 1), t.top, t.bot)
		t.wrap = false
	case 'C':
		t.cx = clampInt(t.cx+param(ps, 0, 1), 0, t.cols-1)
		t.wrap = false
	case 'D':
		t.cx = clampInt(t.cx-param(ps, 0, 1), 0, t.cols-1)
		t.wrap = false
	case 'E':
		t.cx = 0
		t.cy = clampInt(t.cy+param(ps, 0, 1), t.top, t.bot)
	case 'F':
		t.cx = 0
		t.cy = clampInt(t.cy-param(ps, 0, 1), t.top, t.bot)
	case 'G', '`':
		t.cx = clampInt(param(ps, 0, 1)-1, 0, t.cols-1)
	case 'd':
		t.cy = clampInt(param(ps, 0, 1)-1, t.top, t.bot)
	case 'H', 'f':
		t.cy = clampInt(param(ps, 0, 1)-1, 0, t.rows-1)
		t.cx = clampInt(param(ps, 1, 1)-1, 0, t.cols-1)
		t.wrap = false
	case 'J':
		switch param(ps, 0, 0) {
		case 0:
			for x := t.cx; x < t.cols; x++ {
				t.line(t.cy)[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
			}
			for y := t.cy + 1; y < t.rows; y++ {
				t.clearRegion(y)
			}
			t.markRow(t.cy)
		case 1:
			for y := 0; y < t.cy; y++ {
				t.clearRegion(y)
			}
			row := t.line(t.cy)
			for x := 0; x <= t.cx && x < t.cols; x++ {
				row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
			}
			t.markRow(t.cy)
		case 2, 3:
			for y := 0; y < t.rows; y++ {
				t.clearRegion(y)
			}
			if param(ps, 0, 0) == 3 {
				t.sb = nil
			}
		}
	case 'K':
		row := t.line(t.cy)
		switch param(ps, 0, 0) {
		case 0:
			for x := t.cx; x < t.cols; x++ {
				row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
			}
		case 1:
			for x := 0; x <= t.cx && x < t.cols; x++ {
				row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
			}
		case 2:
			t.clearRegion(t.cy)
		}
		t.markRow(t.cy)
	case 'L':
		t.scrollDown(t.cy, t.bot, param(ps, 0, 1))
	case 'M':
		t.scrollUp(t.cy, t.bot, param(ps, 0, 1))
	case 'P':
		n := param(ps, 0, 1)
		row := t.line(t.cy)
		copy(row[t.cx:], row[clampInt(t.cx+n, 0, t.cols):])
		for x := t.cols - n; x < t.cols; x++ {
			if x >= 0 {
				row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
			}
		}
		t.markRow(t.cy)
	case '@':
		n := param(ps, 0, 1)
		row := t.line(t.cy)
		copy(row[clampInt(t.cx+n, 0, t.cols):], row[t.cx:])
		for x := t.cx; x < t.cx+n && x < t.cols; x++ {
			row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
		}
		t.markRow(t.cy)
	case 'X':
		n := param(ps, 0, 1)
		row := t.line(t.cy)
		for x := t.cx; x < t.cx+n && x < t.cols; x++ {
			row[x] = cell{r: ' ', fg: t.fg, bg: t.bg}
		}
		t.markRow(t.cy)
	case 'S':
		t.scrollUp(t.top, t.bot, param(ps, 0, 1))
	case 'T':
		t.scrollDown(t.top, t.bot, param(ps, 0, 1))
	case 'r':
		top := param(ps, 0, 1) - 1
		bot := param(ps, 1, t.rows) - 1
		if top < 0 {
			top = 0
		}
		if bot >= t.rows {
			bot = t.rows - 1
		}
		if top < bot {
			t.top, t.bot = top, bot
			t.cx, t.cy = 0, 0
		}
	case 'm':
		t.sgr(ps)
	case 's':
		t.savedX, t.savedY = t.cx, t.cy
	case 'u':
		t.cx, t.cy = t.savedX, t.savedY
	case 'h', 'l':
		on := final == 'h'
		if priv {
			for _, p := range ps {
				switch p {
				case 25:
					t.cursor = on
				case 1049, 1047, 47:
					t.altScreen(on)
				case 7:
					// autowrap: always on here, the flag only stops the pending wrap
					if !on {
						t.wrap = false
					}
				}
			}
		}
	}
}

func (t *fterm) altScreen(on bool) {
	if on == t.inAlt {
		return
	}
	if on {
		t.alt = t.grid
		t.grid = make([]cell, t.cols*t.rows)
		for i := range t.grid {
			t.grid[i] = cell{r: ' ', fg: t.fg, bg: t.bg}
		}
	} else {
		t.grid = t.alt
		t.alt = nil
	}
	t.inAlt = on
	t.markAll()
}

func (t *fterm) sgr(ps []int) {
	if len(ps) == 0 {
		ps = []int{0}
	}
	for i := 0; i < len(ps); i++ {
		p := ps[i]
		switch {
		case p == 0:
			t.fg, t.bg = colFg, colBg
		case p == 1:
			// bold: brighten an 8-colour foreground
			idx := colourIndex(t.fg)
			if idx >= 0 && idx < 8 {
				t.fg = palette[idx+8]
			}
		case p == 2 || p == 4 || p == 5 || p == 7 || p == 22 || p == 24 || p == 25:
			// dim/underline/blink/reverse: only reverse is worth honouring
			if p == 7 {
				t.fg, t.bg = t.bg, t.fg
			}
		case p >= 30 && p <= 37:
			t.fg = palette[p-30]
		case p == 39:
			t.fg = colFg
		case p >= 40 && p <= 47:
			t.bg = palette[p-40]
		case p == 49:
			t.bg = colBg
		case p >= 90 && p <= 97:
			t.fg = palette[p-90+8]
		case p >= 100 && p <= 107:
			t.bg = palette[p-100+8]
		case p == 38 || p == 48:
			isFg := p == 38
			if i+1 < len(ps) && ps[i+1] == 5 && i+2 < len(ps) {
				c := palette[ps[i+2]&0xff]
				if isFg {
					t.fg = c
				} else {
					t.bg = c
				}
				i += 2
			} else if i+1 < len(ps) && ps[i+1] == 2 && i+4 < len(ps) {
				c := uint32(ps[i+2]&0xff)<<16 | uint32(ps[i+3]&0xff)<<8 | uint32(ps[i+4]&0xff)
				if isFg {
					t.fg = c
				} else {
					t.bg = c
				}
				i += 4
			}
		}
	}
}

func colourIndex(c uint32) int {
	for i := 0; i < 16; i++ {
		if palette[i] == c {
			return i
		}
	}
	return -1
}

// ---- drawing ----

func (t *fterm) draw() {
	g := t.font()
	cellW, cellH := g.adv, g.cellH
	t.fb.fill(0, 0, t.fb.W, t.fb.H, colBg)

	rows := t.rows
	view := t.grid
	off := 0
	if t.sbOff > 0 {
		// scrolled back: the screen shows scrollback lines above the live grid
		off = t.sbOff
		if off > len(t.sb) {
			off = len(t.sb)
		}
		view = make([]cell, (off+t.rows)*t.cols)
		for i := 0; i < off; i++ {
			copy(view[i*t.cols:(i+1)*t.cols], t.sb[len(t.sb)-off+i])
		}
		copy(view[off*t.cols:], t.grid)
		rows = off + t.rows
	}
	var painted []int
	for y := 0; y < rows; y++ {
		lineY := y - off
		if t.sbOff == 0 && !t.dirty[y] {
			continue
		}
		painted = append(painted, y)
		src := view[y*t.cols:]
		py := y * cellH
		for x := 0; x < t.cols; x++ {
			c := src[x]
			px := x * cellW
			if c.cont {
				continue
			}
			bg := c.bg
			if c.r == 0 {
				bg = colBg
			}
			if bg != colBg {
				t.fb.fill(px, py, cellW, cellH, bg)
			}
			if c.r == ' ' || c.r == 0 {
				continue
			}
			if c.wide {
				if bm, ok := g.wide(c.r); ok {
					t.blit(bm, g.wideW, cellH, px, py, c.fg)
				} else {
					t.hollow(px, py, g.wideW, cellH, c.fg)
				}
				continue
			}
			if bm, ok := g.latin(c.r); ok {
				t.blit(bm, cellW, cellH, px, py, c.fg)
			} else {
				t.hollow(px, py, cellW, cellH, c.fg)
			}
		}
		if lineY == t.cy && t.sbOff == 0 && t.cursor {
			cx := t.cx * cellW
			t.fb.fill(cx, py, cellW, cellH, uint32(0x2dd4bf))
			c := t.grid[t.cy*t.cols+t.cx]
			if c.r != ' ' && c.r != 0 && !c.cont {
				if c.wide {
					if bm, ok := g.wide(c.r); ok {
						t.blit(bm, g.wideW, cellH, cx, py, colBg)
					}
				} else if bm, ok := g.latin(c.r); ok {
					t.blit(bm, cellW, cellH, cx, py, colBg)
				}
			}
		}
	}
	for _, y := range painted {
		for j := 0; j < cellH; j++ {
			t.fb.flush([]int{y*cellH + j})
		}
	}
	t.dirty = make([]bool, t.rows)
}

func (t *fterm) blit(bm []byte, w, h, px, py int, colour uint32) {
	for j := 0; j < h; j++ {
		src := bm[j*w : (j+1)*w]
		if py+j < 0 || py+j >= t.fb.H {
			continue
		}
		for i := 0; i < w; i++ {
			cov := src[i]
			if cov == 0 {
				continue
			}
			x := px + i
			if x < 0 || x >= t.fb.W {
				continue
			}
			t.fb.blend(x, py+j, colour, uint32(cov))
		}
	}
}

// hollow draws a box for a glyph the atlas does not carry, so a missing
// character is visible as one instead of silently changing the line.
func (t *fterm) hollow(px, py, w, h int, colour uint32) {
	t.fb.fill(px+2, py+2, w-4, 1, colour)
	t.fb.fill(px+2, py+h-3, w-4, 1, colour)
	t.fb.fill(px+2, py+2, 1, h-4, colour)
	t.fb.fill(px+w-3, py+2, 1, h-4, colour)
}

// ---- pty ----

func openPty() (*os.File, *os.File, error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var zero int32
	if err := ioctlPtr(int(m.Fd()), tiocsptlck, unsafe.Pointer(&zero)); err != nil {
		m.Close()
		return nil, nil, fmt.Errorf("unlockpt: %w", err)
	}
	var n uint32
	if err := ioctlPtr(int(m.Fd()), tiocgptn, unsafe.Pointer(&n)); err != nil {
		m.Close()
		return nil, nil, fmt.Errorf("ptsname: %w", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, slave, nil
}

// ---- the console host ----

// runFramebufferConsole hosts the shell on a pty and draws it on the panel.
// Returns when the panel or the terminal is no longer usable, so init can fall
// back to the kernel console.
func runFramebufferConsole() int {
	ttyFile, err := os.OpenFile("/dev/tty0", os.O_RDWR, 0)
	if err != nil {
		say("console: /dev/tty0: " + err.Error())
		return -1
	}
	fb, err := openFramebuf("/dev/fb0")
	if err != nil {
		say("console: /dev/fb0: " + err.Error())
		return -1
	}
	if err := loadFont(fontPacked); err != nil {
		say("console: font: " + err.Error())
		return -1
	}
	if len(fontSets) == 0 {
		say("console: font.bin has no sets")
		return -1
	}
	// Take the panel away from fbcon: it must not repaint characters over us.
	// KDSETMODE carries the mode in the ioctl argument itself, so pass the
	// value; passing a pointer makes the kernel see a huge number and answer
	// EINVAL, which is how fbcon kept painting a cursor cell over the panel.
	if err := ioctlVal(int(ttyFile.Fd()), kdsetmode, kdGraphics); err != nil {
		say("console: KD_GRAPHICS: " + err.Error())
	}
	say(fmt.Sprintf("console: %dx%d framebuffer terminal, %d fonts, %d glyphs in the widest set",
		fb.W, fb.H, len(fontSets), len(fontSets[0].wideIdx)))

	t := newFTerm(fb, ttyFile)
	kb := newTerm(ttyFile, ttyFile)
	t.kb = kb
	if err := kb.setRaw(); err != nil {
		say("console: raw mode: " + err.Error())
	}
	defer func() {
		_ = ioctlVal(int(ttyFile.Fd()), kdsetmode, kdText)
		kb.restore()
	}()

	for {
		if code := t.run(); code >= 0 {
			return code
		} else if code == -2 {
			return -1
		}
		// the shell exited: init would respawn it, do the same here so the
		// panel keeps the terminal instead of dropping back to fbcon
	}
}

// run starts one shell on a pty and pumps it until it exits.
func (t *fterm) run() int {
	master, slave, err := openPty()
	if err != nil {
		say("console: pty: " + err.Error())
		return 1
	}
	t.pty = master
	t.setWinSize()

	exe, err := os.Executable()
	if err != nil {
		exe = "/bin/sx"
	}
	cmd := exec.Command(exe, "sh")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		say("console: spawn shell: " + err.Error())
		master.Close()
		slave.Close()
		return 1
	}
	slave.Close()
	defer master.Close()

	// the greeting is ours to draw: the banner used to come from runShell before
	// the exec, and pushing it through the pty would make the shell echo it back
	if b, err := os.ReadFile("/etc/motd"); err == nil {
		// the pty would have translated NL to CR NL for the shell's output; this
		// file is fed straight into the parser, so do that translation here or
		// every line starts where the previous one ended
		t.feed([]byte(strings.ReplaceAll(string(b), "\n", "\r\n")))
	}

	out := make(chan []byte, 64)
	go func() {
		for {
			buf := make([]byte, 8192)
			n, err := master.Read(buf)
			if n > 0 {
				out <- buf[:n]
			}
			if err != nil {
				close(out)
				return
			}
		}
	}()
	keys := make(chan []byte, 64)
	go func() {
		for {
			if t.leave {
				close(keys)
				return
			}
			buf := make([]byte, 256)
			n, err := t.tty.Read(buf)
			if n > 0 {
				keys <- buf[:n]
			}
			if err != nil {
				close(keys)
				return
			}
		}
	}()

	blink := time.NewTicker(500 * time.Millisecond)
	defer blink.Stop()

	t.markAll()
	t.draw()
	var keyPending []byte

	// paint on every wake-up, but coalesce bursts: a `cat` of a big file arrives
	// in many 8 KiB reads and repainting per read would be slower than the reads
	paint := time.NewTicker(8 * time.Millisecond)
	defer paint.Stop()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	dirty := true

	for {
			if t.leave {
			// Hand the panel back for real: KD_TEXT plus a rebind, then tell init
			// to stop using this terminal. fbcon repaints from its own buffer, so
			// kernel messages (a panic dump included) become readable again.
			_ = ioctlVal(int(t.tty.Fd()), kdsetmode, kdText)
			// give the tty back in cooked mode, or the console shell that takes
			// over would be reading raw bytes and echo nothing
			t.kb.restore()
			fbconBind(false)
			fbconBind(true)
			return -2
		}
		select {
		case data, ok := <-out:
			if !ok {
				cmd.Wait()
				fmt.Fprintf(os.Stderr, "console: shell exited\n")
				return 0
			}
			t.feed(data)
			dirty = true
		case data, ok := <-keys:
			if !ok {
				return 1
			}
			keyPending = append(keyPending, data...)
			keyPending = t.handleKeys(keyPending)
			dirty = true
		case <-paint.C:
			if dirty {
				t.draw()
				dirty = false
			}
		case <-check.C:
			// the panel can change size under us (mode switch, fbcon bounce)
			if t.fb.refit() {
				t.resize(t.bestSize()) // re-fit the grid to the new panel
				t.markAll()
				dirty = true
			}
		case <-blink.C:
			t.cursor = !t.cursor
			dirty = true
		}
	}
}

// handleKeys forwards everything to the shell except the keys that belong to the
// terminal itself: F11/F12 zoom, F8 re-fits the grid to the panel, Shift+PgUp/PgDn
// walk the scrollback, and F10 leaves the terminal for the kernel console.
func (t *fterm) handleKeys(b []byte) []byte {
	type binding struct {
		seq  string
		act  func()
	}
	binds := []binding{
		{"\x1b[23~", func() { t.resize(t.fi - 1) }},               // F11
		{"\x1b[24~", func() { t.resize(t.fi + 1) }},               // F12
		{"\x1b[5;2~", func() { t.scrollBack(t.rows / 2) }},        // Shift+PgUp
		{"\x1b[6;2~", func() { t.scrollBack(-t.rows / 2) }},       // Shift+PgDn
		{"\x1b[19~", func() { t.bestFit() }},                     // F8: back to the fitted size
		{"\x1b[21~", func() { t.leave = true }},                  // F10: kernel console
	}
	for {
		matched := false
		for _, bd := range binds {
			if len(b) >= len(bd.seq) && string(b[:len(bd.seq)]) == bd.seq {
				bd.act()
				b = b[len(bd.seq):]
				matched = true
			}
		}
		if !matched {
			break
		}
	}
	if len(b) == 0 {
		return nil
	}
	// a partial sequence at the end has to wait for more bytes
	for _, bd := range binds {
		if len(b) < len(bd.seq) && strings.HasPrefix(bd.seq, string(b)) {
			return b
		}
	}
	if len(b) > 0 {
		if t.sbOff != 0 {
			t.sbOff = 0
			t.markAll()
		}
		t.pty.Write(b)
	}
	return nil
}

// bestFit re-fits the font to the panel.
func (t *fterm) bestFit() { t.resize(t.bestSize()) }

func (t *fterm) scrollBack(n int) {
	t.sbOff += n
	if t.sbOff < 0 {
		t.sbOff = 0
	}
	if t.sbOff > len(t.sb) {
		t.sbOff = len(t.sb)
	}
	t.markAll()
}
