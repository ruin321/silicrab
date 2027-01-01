package main

// A framebuffer canvas: draw straight into /dev/fb0 with no libc, no font
// stack and no compositor. Text comes from fonts.bin (grayscale coverage, so
// edges are smooth), shapes use a signed distance field so rounded corners are
// anti-aliased too.

import (
	_ "embed"
	"encoding/binary"
	"math"
	"os"
	"syscall"
	"unsafe"
)

//go:embed fonts.bin
var fontBin []byte

const (
	fbioGetVScreenInfo = 0x4600
	fbioGetFScreenInfo = 0x4602
)

type fbBitfield struct {
	Offset, Length, MsbRight uint32
}

type fbVarScreenInfo struct {
	Xres, Yres, XresV, YresV, Xoffset, Yoffset uint32
	BitsPerPixel, Grayscale                    uint32
	Red, Green, Blue, Transp                   fbBitfield
	Nonstd, Activate                           uint32
	Height, Width, AccelFlags                  uint32
	Pixclock                                   uint32
	LeftMargin, RightMargin                    uint32
	UpperMargin, LowerMargin                   uint32
	HsyncLen, VsyncLen, Sync                   uint32
	Vmode, Rotate, Colorspace                   uint32
	Reserved                                   [4]uint32
}

type fbFixScreenInfo struct {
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

type Color struct{ R, G, B byte }

var (
	colBg1   = Color{0x0b, 0x0f, 0x14}
	colBg2   = Color{0x12, 0x1a, 0x22}
	colCard  = Color{0x16, 0x1d, 0x26}
	colLine  = Color{0x25, 0x30, 0x3c}
	colInk   = Color{0xf2, 0xf6, 0xfa}
	colBody  = Color{0x93, 0xa1, 0xb2}
	colDim   = Color{0x5c, 0x69, 0x78}
	colBrand = Color{0x2d, 0xd4, 0xbf}
	colAccent = Color{0x1f, 0x6f, 0xeb}
	colWarn  = Color{0xf8, 0x71, 0x71}
	colOk    = Color{0x34, 0xd3, 0x99}
)

type Canvas struct {
	f      *os.File
	W, H   int
	stride int
	pix    []byte
	bpp    int
	red    fbBitfield
	green  fbBitfield
	blue   fbBitfield
}

func openCanvas(path string) (*Canvas, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	var v fbVarScreenInfo
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbioGetVScreenInfo, uintptr(unsafe.Pointer(&v))); e != 0 {
		f.Close()
		return nil, e
	}
	var fx fbFixScreenInfo
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbioGetFScreenInfo, uintptr(unsafe.Pointer(&fx))); e != 0 {
		f.Close()
		return nil, e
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
	return &Canvas{f: f, W: int(v.Xres), H: int(v.Yres), stride: stride, pix: pix,
		bpp: int(v.BitsPerPixel), red: v.Red, green: v.Green, blue: v.Blue}, nil
}

func (c *Canvas) Close() {
	if c.pix != nil {
		syscall.Munmap(c.pix)
	}
	if c.f != nil {
		c.f.Close()
	}
}

func (c *Canvas) pack(col Color) uint32 {
	return uint32(col.R)>>(8-c.red.Length)<<c.red.Offset |
		uint32(col.G)>>(8-c.green.Length)<<c.green.Offset |
		uint32(col.B)>>(8-c.blue.Length)<<c.blue.Offset
}

// Present copies the whole canvas onto dst in one pass. Drawing straight into
// the framebuffer exposes every intermediate state -- a gradient being laid down
// row by row, a card being repainted -- and the eye reads that as the screen
// flickering. Painting into RAM and copying once makes a repaint atomic.
func (c *Canvas) Present(dst *Canvas) {
	if c == dst || dst == nil {
		return
	}
	same := c.bpp == dst.bpp && c.red == dst.red && c.green == dst.green && c.blue == dst.blue
	if same && c.bpp == 32 {
		for y := 0; y < c.H && y < dst.H; y++ {
			copy(dst.pix[y*dst.stride:y*dst.stride+c.W*4], c.pix[y*c.stride:y*c.stride+c.W*4])
		}
		return
	}
	for y := 0; y < c.H && y < dst.H; y++ {
		for x := 0; x < c.W && x < dst.W; x++ {
			dst.set(x, y, c.at(x, y))
		}
	}
}

// at reads the pixel back as 8-bit components so blending has something to mix.
func (c *Canvas) at(x, y int) Color {
	if x < 0 || y < 0 || x >= c.W || y >= c.H {
		return Color{}
	}
	if c.bpp == 16 {
		p := binary.LittleEndian.Uint16(c.pix[y*c.stride+x*2:])
		return Color{
			R: byte((p >> c.red.Offset & ((1 << c.red.Length) - 1)) << (8 - c.red.Length)),
			G: byte((p >> c.green.Offset & ((1 << c.green.Length) - 1)) << (8 - c.green.Length)),
			B: byte((p >> c.blue.Offset & ((1 << c.blue.Length) - 1)) << (8 - c.blue.Length)),
		}
	}
	p := binary.LittleEndian.Uint32(c.pix[y*c.stride+x*4:])
	return Color{
		R: byte(p >> c.red.Offset & ((1 << c.red.Length) - 1) << (8 - c.red.Length)),
		G: byte(p >> c.green.Offset & ((1 << c.green.Length) - 1) << (8 - c.green.Length)),
		B: byte(p >> c.blue.Offset & ((1 << c.blue.Length) - 1) << (8 - c.blue.Length)),
	}
}

func (c *Canvas) set(x, y int, col Color) {
	if x < 0 || y < 0 || x >= c.W || y >= c.H {
		return
	}
	if c.bpp == 16 {
		binary.LittleEndian.PutUint16(c.pix[y*c.stride+x*2:], uint16(c.pack(col)))
		return
	}
	binary.LittleEndian.PutUint32(c.pix[y*c.stride+x*4:], c.pack(col))
}

// blend mixes col over the existing pixel at coverage a (0..255).
func (c *Canvas) blend(x, y int, col Color, a uint32) {
	if a == 0 {
		return
	}
	if a >= 255 {
		c.set(x, y, col)
		return
	}
	bg := c.at(x, y)
	mix := func(fg, bg byte) byte {
		return byte((uint32(fg)*a + uint32(bg)*(255-a)) / 255)
	}
	c.set(x, y, Color{mix(col.R, bg.R), mix(col.G, bg.G), mix(col.B, bg.B)})
}

func (c *Canvas) Fill(x, y, w, h int, col Color) {
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			c.set(i, j, col)
		}
	}
}

func (c *Canvas) VGrad(x, y, w, h int, top, bottom Color) {
	for j := 0; j < h; j++ {
		t := float64(j) / float64(maxInt(h-1, 1))
		col := Color{
			R: byte(float64(top.R) + (float64(bottom.R)-float64(top.R))*t),
			G: byte(float64(top.G) + (float64(bottom.G)-float64(top.G))*t),
			B: byte(float64(top.B) + (float64(bottom.B)-float64(top.B))*t),
		}
		for i := x; i < x+w; i++ {
			c.set(i, y+j, col)
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func sdRoundRect(px, py, x, y, w, h, r float64) float64 {
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	qx := math.Abs(px-(x+w/2)) - (w/2 - r)
	qy := math.Abs(py-(y+h/2)) - (h/2 - r)
	ax, ay := math.Max(qx, 0), math.Max(qy, 0)
	return math.Sqrt(ax*ax+ay*ay) + math.Min(math.Max(qx, qy), 0) - r
}

// RoundRect fills an anti-aliased rounded rectangle.
func (c *Canvas) RoundRect(x, y, w, h, r int, col Color) {
	c.RoundRectA(x, y, w, h, r, col, 255)
}

func (c *Canvas) RoundRectA(x, y, w, h, r int, col Color, alpha uint32) {
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			d := sdRoundRect(float64(i)+0.5, float64(j)+0.5, float64(x), float64(y), float64(w), float64(h), float64(r))
			cov := 0.5 - d
			if cov <= 0 {
				continue
			}
			if cov > 1 {
				cov = 1
			}
			c.blend(i, j, col, uint32(cov*float64(alpha)))
		}
	}
}

// StrokeRect draws a 1px anti-aliased rounded outline.
func (c *Canvas) StrokeRect(x, y, w, h, r int, col Color) {
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			d := sdRoundRect(float64(i)+0.5, float64(j)+0.5, float64(x), float64(y), float64(w), float64(h), float64(r))
			d = math.Abs(d)
			cov := 0.5 - (d - 0.5)
			if cov <= 0 {
				continue
			}
			if cov > 1 {
				cov = 1
			}
			if d > 1.0 {
				continue
			}
			c.blend(i, j, col, uint32(cov*255))
		}
	}
}

func (c *Canvas) HLine(x, y, w int, col Color) { c.Fill(x, y, w, 1, col) }

// ---- glyphs ----

type glyphSet struct {
	w, h, asc int
	adv       []uint16
	bm        []byte
}

var glyphs [3]glyphSet

func initFonts() bool {
	if len(fontBin) < 8 || string(fontBin[:4]) != "SFON" {
		return false
	}
	nset := int(fontBin[5])
	off := 6
	for s := 0; s < nset && s < 3; s++ {
		w := int(binary.LittleEndian.Uint16(fontBin[off:]))
		h := int(binary.LittleEndian.Uint16(fontBin[off+2:]))
		asc := int(binary.LittleEndian.Uint16(fontBin[off+4:]))
		n := int(binary.LittleEndian.Uint16(fontBin[off+6:]))
		off += 8
		adv := make([]uint16, n)
		for i := 0; i < n; i++ {
			adv[i] = binary.LittleEndian.Uint16(fontBin[off+2*i:])
		}
		off += 2 * n
		sz := w * h * n
		if off+sz > len(fontBin) {
			return false
		}
		glyphs[s] = glyphSet{w: w, h: h, asc: asc, adv: adv, bm: fontBin[off : off+sz]}
		off += sz
	}
	return true
}

func (g *glyphSet) glyph(ch byte) (adv int, bm []byte) {
	if ch < 32 || ch > 126 {
		ch = '?'
	}
	i := int(ch) - 32
	if i >= len(g.adv) {
		ch = '?'
		i = int(ch) - 32
	}
	return int(g.adv[i]), g.bm[i*g.w*g.h : (i+1)*g.w*g.h]
}

// TextWidth measures a single line.
func TextWidth(size int, s string) int {
	g := &glyphs[size]
	w := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= 32 && s[i] <= 126 {
			w += int(g.adv[int(s[i])-32])
		}
	}
	return w
}

// Text draws at the glyph cell top-left; returns the advance width. \n starts
// a new line one line-height down.
func (c *Canvas) Text(x, y int, size int, s string, col Color) int {
	g := &glyphs[size]
	cx, cy := x, y
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\n' {
			cx = x
			cy += g.h
			continue
		}
		adv, bm := g.glyph(ch)
		for j := 0; j < g.h; j++ {
			for k := 0; k < g.w; k++ {
				cov := bm[j*g.w+k]
				if cov != 0 {
					c.blend(cx+k, cy+j, col, uint32(cov))
				}
			}
		}
		cx += adv
	}
	return cx - x
}

func (c *Canvas) LineHeight(size int) int { return glyphs[size].h }

// FitText draws text clipped to maxw, appending "..." when it does not fit.
func (c *Canvas) FitText(x, y int, size int, s string, col Color, maxw int) {
	if TextWidth(size, s) <= maxw {
		c.Text(x, y, size, s, col)
		return
	}
	ell := "..."
	for len(s) > 0 && TextWidth(size, s+ell) > maxw {
		s = s[:len(s)-1]
	}
	c.Text(x, y, size, s+ell, col)
}
