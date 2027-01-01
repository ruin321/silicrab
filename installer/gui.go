package main

// The graphical installer: framebuffer output, /dev/input evdev in. Same four
// steps as the text installer, painted instead of typed.

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	pageWelcome = iota
	pageTarget
	pageDisk
	pageConfirm
	pageUpdate
	pageSettings
	pageSummary
	pageInstall
	pageDone
	pageLive
)

const (
	sizeSmall = 0
	sizeBody  = 1
	sizeDisp  = 2
)

type keyEvent struct {
	code  uint16
	shift bool
}

type guiApp struct {
	cv    *Canvas // what pages are painted into: a RAM back buffer
	fb    *Canvas // the real framebuffer, only ever written by Present
	kb    *os.File
	page  int
	sel   int
	disks []Disk
	cfg   installConfig

	useDisk int  // index into disks
	toCont  bool // target: container instead of disk
	// existing[i] says disks[i] already carries a Silicrab root; updateMode
	// records what the user picked for the disk being installed to.
	existing    []ExistingRoot
	hasExisting []bool
	updateMode  bool

	host  string
	pass  string
	focus int // 0 hostname, 1 password

	logLines   []string
	pct        int
	installing bool
	installCh  chan installEvent
	instErr    error

	blink int
	quit  bool
}

type installEvent struct {
	pct  int
	line string
	err  error
}

// ---- input ----

var keymap = map[uint16]byte{
	2: '1', 3: '2', 4: '3', 5: '4', 6: '5', 7: '6', 8: '7', 9: '8', 10: '9', 11: '0',
	12: '-', 13: '=', 16: 'q', 17: 'w', 18: 'e', 19: 'r', 20: 't', 21: 'y', 22: 'u',
	23: 'i', 24: 'o', 25: 'p', 26: '[', 27: ']', 30: 'a', 31: 's', 32: 'd', 33: 'f',
	34: 'g', 35: 'h', 36: 'j', 37: 'k', 38: 'l', 39: ';', 40: '\'', 43: '\\', 44: 'z',
	45: 'x', 46: 'c', 47: 'v', 48: 'b', 49: 'n', 50: 'm', 51: ',', 52: '.', 53: '/',
	57: ' ', 86: '<',
}

func readKeys(f *os.File, out chan<- keyEvent) {
	buf := make([]byte, 24)
	var shift bool
	for {
		n, err := f.Read(buf)
		if err != nil || n < 24 {
			return
		}
		typ := uint16(buf[16]) | uint16(buf[17])<<8
		code := uint16(buf[18]) | uint16(buf[19])<<8
		val := int32(uint32(buf[20]) | uint32(buf[21])<<8 | uint32(buf[22])<<16 | uint32(buf[23])<<24)
		if typ != 1 { // EV_KEY
			continue
		}
		switch code {
		case 42, 54: // shift
			shift = val != 0
			continue
		}
		if val != 1 {
			continue
		}
		out <- keyEvent{code: code, shift: shift}
	}
}

func openKeyboard() *os.File {
	for i := 0; i < 12; i++ {
		p := fmt.Sprintf("/dev/input/event%d", i)
		f, err := os.OpenFile(p, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		name := make([]byte, 64)
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(0x80404506), uintptr(unsafe.Pointer(&name[0])))
		if e == 0 {
			s := strings.ToLower(strings.TrimRight(string(name), "\x00"))
			if strings.Contains(s, "keyboard") || strings.Contains(s, "kbd") {
				return f
			}
		}
		f.Close()
	}
	return nil
}

// ---- drawing ----

func (g *guiApp) layout() (cardX, cardY, cardW, cardH int) {
	side := 264
	cardX = 40 + side
	cardY = 64
	cardW = g.cv.W - cardX - 40
	cardH = g.cv.H - cardY - 150
	return
}

func (g *guiApp) chrome(title, subtitle, footer string) {
	cv := g.cv
	cv.VGrad(0, 0, cv.W, cv.H, colBg1, colBg2)

	// sidebar
	cv.Fill(0, 0, 264, cv.H, Color{0x0d, 0x11, 0x17})
	cv.Fill(263, 0, 1, cv.H, colLine)
	cv.RoundRect(40, 46, 34, 34, 9, colBrand)
	cv.Text(48, 48, sizeBody, "Si", Color{0x07, 0x11, 0x13})
	cv.Text(40, 96, sizeBody, "Silicrab", colInk)
	cv.Text(40, 118, sizeSmall, "Linux 0.1  SiC", colDim)

	steps := []string{"Target", "Disk", "Settings", "Summary"}
	cur := g.stepIndex()
	for i, s := range steps {
		y := 190 + i*44
		dot := colDim
		txt := colDim
		if i == cur {
			dot = colBrand
			txt = colInk
		} else if i < cur {
			dot = Color{0x2f, 0x6f, 0x5f}
			txt = colBody
		}
		cv.RoundRect(40, y+5, 9, 9, 5, dot)
		cv.Text(60, y, sizeBody, s, txt)
		if i == cur {
			cv.RoundRect(28, y+2, 3, 15, 2, colBrand)
		}
	}
	cv.Text(40, cv.H-40, sizeSmall, "Silicrab Linux 0.1", colDim)

	x, y, w, h := g.layout()
	cv.RoundRect(x, y, w, h, 16, colCard)
	cv.StrokeRect(x, y, w, h, 16, colLine)
	cv.Text(x+40, y+34, sizeDisp, title, colInk)
	if subtitle != "" {
		// A subtitle that runs off the card looks like a bug, not a design: wrap
		// it instead of letting it be cut at the screen edge.
		g.wrapped(x+40, y+34+cv.LineHeight(sizeDisp)+2, sizeBody, subtitle, colBody, w-80, 2)
	}
	if footer != "" {
		cv.Text(x+40, y+h-46, sizeSmall, footer, colDim)
	}
}

// wrapped draws s broken at spaces inside maxw and returns how many lines it
// used, so a long line never leaves the card.
func (g *guiApp) wrapped(x, y, size int, s string, col Color, maxw, maxLines int) int {
	cv := g.cv
	lh := cv.LineHeight(size) + 6
	line, n := "", 0
	for _, word := range strings.Fields(s) {
		try := word
		if line != "" {
			try = line + " " + word
		}
		if TextWidth(size, try) > maxw && line != "" {
			cv.Text(x, y+n*lh, size, line, col)
			n++
			if n >= maxLines {
				return n
			}
			line = word
			continue
		}
		line = try
	}
	if line != "" && n < maxLines {
		cv.Text(x, y+n*lh, size, line, col)
		n++
	}
	return n
}

func (g *guiApp) stepIndex() int {
	switch g.page {
	case pageWelcome, pageTarget, pageLive:
		return 0
	case pageDisk, pageConfirm:
		return 1
	case pageSettings:
		return 2
	case pageSummary, pageInstall, pageDone:
		return 3
	}
	return 0
}

type item struct {
	label string
	desc  string
}

func (g *guiApp) cx() int { x, _, _, _ := g.layout(); return x + 40 }
func (g *guiApp) cw() int { _, _, w, _ := g.layout(); return w - 80 }

func (g *guiApp) list(items []item, sel int) {
	_, cy, _, _ := g.layout()
	g.listAt(items, sel, cy+146)
}

func (g *guiApp) listAt(items []item, sel int, y int) {
	x, w := g.cx(), g.cw()
	for i, it := range items {
		iy := y + i*78
		if i == sel {
			g.cv.RoundRectA(x-12, iy-12, w+24, 70, 12, colAccent, 46)
			g.cv.RoundRect(x-12, iy-12, 4, 70, 2, colAccent)
			g.cv.Text(x, iy, sizeBody, it.label, colInk)
		} else {
			g.cv.Text(x, iy, sizeBody, it.label, colBody)
		}
		if it.desc != "" {
			g.cv.Text(x, iy+28, sizeSmall, it.desc, colDim)
		}
	}
}

func (g *guiApp) button(x, y int, label string, primary bool) {
	w := TextWidth(sizeBody, label) + 44
	if primary {
		g.cv.RoundRect(x-w, y, w, 40, 10, colAccent)
		g.cv.Text(x-w+22, y+8, sizeBody, label, colInk)
	} else {
		g.cv.StrokeRect(x-w, y, w, 40, 10, colLine)
		g.cv.Text(x-w+22, y+8, sizeBody, label, colBody)
	}
}

// draw paints the current page and puts it on the panel in one copy.
func (g *guiApp) draw() {
	g.paint()
	if g.fb != nil {
		g.cv.Present(g.fb)
	}
}

func (g *guiApp) paint() {
	cv := g.cv
	switch g.page {
	case pageWelcome:
		g.chrome("Install Silicrab Linux", "A self-built system: our own shell, our own package manager, our own ext2.", "")
		_, cy, _, _ := g.layout()
		lines := []string{
			"This installs Silicrab onto a disk, or into a directory",
			"for a container.",
			"",
			"Everything on the chosen disk is erased: the partition",
			"table is rewritten, ext2 is formatted with our own mkfs,",
			"the rootfs is unpacked, GRUB is dropped in.",
			"",
			"No Ubuntu base, no busybox. The userland that lands",
			"there is the one built for this project.",
		}
		for i, l := range lines {
			cv.FitText(g.cx(), cy+146+i*28, sizeBody, l, colBody, g.cw())
		}
		g.button(cv.W-80, cy+g.layout3()-56, "Continue  >", true)

	case pageTarget:
		g.chrome("Install target", "Where should the system go?", "enter select   esc back")
		g.list([]item{
			{"Disk", "whole disk: MBR + GRUB, boots when done"},
			{"Container", "unpack a rootfs directory for Droidspaces"},
			{"Live", "use this medium as the system; nothing is saved"},
			{"Quit", "leave the installer"},
		}, g.sel)

	case pageDisk:
		g.chrome("Select a disk", "A disk with Silicrab on it can be updated instead of erased.", "enter select   esc back")
		items := make([]item, 0, len(g.disks)+1)
		for i, d := range g.disks {
			usb := ""
			if d.Removable {
				usb = "  removable"
			}
			note := ""
			if i < len(g.hasExisting) && g.hasExisting[i] {
				note = "  silicrab"
			}
			items = append(items, item{d.Dev, humanSize(d.Size) + "   " + d.Model + usb + note})
		}
		if len(g.disks) == 0 {
			// Nothing to choose from: a one-item list would put a highlight bar
			// around "Back" and call it a disk. Say what is wrong instead.
			_, cy, _, _ := g.layout()
			lh := cv.LineHeight(sizeBody) + 6
			y := cy + 146
			cv.Text(g.cx(), y, sizeBody, "No disk to install on.", colInk)
			y += lh * 2
			y += lh * g.wrapped(g.cx(), y, sizeBody,
				"This machine reports no block device under /sys/block. The disk stack is "+
					"built into the kernel, so this normally means nothing is attached to it.",
				colBody, g.cw(), 3)
			y += lh
			g.wrapped(g.cx(), y, sizeBody,
				"Attach a disk and boot this medium again, or go back and install into a "+
					"container directory instead.",
				colBody, g.cw(), 2)
			g.button(cv.W-80, cy+g.layout3()-56, "< Back", false)
			return
		}
		items = append(items, item{"Back", ""})
		g.list(items, g.sel)

	case pageConfirm:
		d := g.disk()
		g.chrome("Confirm", "This cannot be undone.", "enter erase   esc back")
		_, cy, _, _ := g.layout()
		cv.Text(g.cx(), cy+124, sizeDisp, "Erase "+d.Dev+" ?", colWarn)
		cv.Text(g.cx(), cy+124+cv.LineHeight(sizeDisp)+12, sizeBody,
			fmt.Sprintf("%s, %d sectors, model %s.", humanSize(d.Size), d.Sectors, d.Model), colBody)
		cv.Text(g.cx(), cy+124+cv.LineHeight(sizeDisp)+48, sizeSmall,
			"The partition table is rewritten from sector zero.", colDim)
		g.listAt([]item{{"Erase and install", "write the system now"}, {"Cancel", "go back"}}, g.sel, cy+270)

	case pageUpdate:
		e := g.existingOf(g.useDisk)
		g.chrome("Silicrab is already here", "Update it, or start over?", "enter select   esc back")
		_, cy, _, _ := g.layout()
		name := e.Ver
		if name == "" {
			name = "Silicrab Linux"
		}
		cv.Text(g.cx(), cy+124, sizeBody, name+" on "+e.Part, colInk)
		cv.Text(g.cx(), cy+124+cv.LineHeight(sizeBody)+10, sizeSmall,
			"Found by the ext2 label \"silicrab\"; nothing was changed yet.", colDim)
		g.listAt([]item{
			{"Update it", "refresh the system files, keep your files and packages"},
			{"Erase and install", "partition table rewritten, everything is lost"},
			{"Cancel", "go back"},
		}, g.sel, cy+240)

	case pageSettings:
		g.chrome("System settings", "Name the machine and decide about the root password.", "tab next   enter continue")
		_, cy, _, _ := g.layout()
		g.field(g.cx(), cy+150, "Hostname", g.host, g.focus == 0)
		g.field(g.cx(), cy+150+86, "root password  (empty = none)", strings.Repeat("*", len(g.pass)), g.focus == 1)
		g.button(cv.W-80, cy+g.layout3()-56, "Continue  >", true)

	case pageSummary:
		d := g.disk()
		if g.updateMode {
			g.chrome("Ready to update", "Check this, then write it.", "enter install   esc back")
		} else {
			g.chrome("Ready to install", "Check this, then write it.", "enter install   esc back")
		}
		_, cy, _, _ := g.layout()
		rows := [][2]string{
			{"Target disk", d.Dev + "  " + humanSize(d.Size)},
			{"Partition", partName(d.Dev, 1) + ", type 0x83, active"},
			{"Filesystem", "ext2, 4096-byte blocks, Silicrab mkfs"},
			{"Bootloader", "GRUB from this image, core.img in a gap"},
			{"Hostname", g.host},
			{"root password", map[bool]string{true: "none", false: "set"}[g.pass == ""]},
		}
		if g.updateMode {
			rows = [][2]string{
				{"Target disk", d.Dev + "  " + humanSize(d.Size)},
				{"Mode", "update in place, nothing is erased"},
				{"Keeps", "/home, /root, packages, repo config"},
				{"Replaces", "system files, kernel, GRUB entry"},
				{"Hostname", g.host},
				{"root password", map[bool]string{true: "none", false: "set"}[g.pass == ""]},
			}
		}
		for i, r := range rows {
			y := cy + 150 + i*38
			cv.Text(g.cx(), y, sizeSmall, r[0], colDim)
			cv.Text(g.cx()+170, y, sizeBody, r[1], colBody)
		}
		label := "Write to disk"
		if g.updateMode {
			label = "Update this disk"
		}
		g.button(cv.W-80, cy+g.layout3()-56, label, true)

	case pageInstall:
		if g.updateMode {
			g.chrome("Updating", "Refreshing the system on disk, your files stay.", "")
		} else {
			g.chrome("Installing", "Writing the system to disk.", "")
		}
		_, cy, _, _ := g.layout()
		bw := g.cw() - 100
		cv.RoundRect(g.cx(), cy+160, bw, 16, 8, Color{0x20, 0x28, 0x33})
		if g.pct > 0 {
			cv.RoundRect(g.cx(), cy+160, bw*g.pct/100, 16, 8, colBrand)
		}
		cv.Text(g.cx(), cy+190, sizeSmall, fmt.Sprintf("%d%%", g.pct), colBody)
		n := len(g.logLines)
		for i := 0; i < 12 && i < n; i++ {
			cv.FitText(g.cx(), cy+226+i*26, sizeSmall, g.logLines[n-1-i], colDim, g.cx()+g.cw())
		}
		if g.instErr != nil {
			cv.Text(g.cx(), cy+560, sizeBody, "failed: "+g.instErr.Error(), colWarn)
		}

	case pageDone:
		g.chrome("Installed", "The disk is bootable.", "")
		_, cy, _, _ := g.layout()
		cv.RoundRect(g.cx(), cy+150, 44, 44, 12, colOk)
		g.tick(g.cx()+11, cy+160, 22, Color{0x06, 0x14, 0x10})
		what := "Silicrab Linux is on "
		if g.updateMode {
			what = "Silicrab Linux is updated on "
		}
		cv.Text(g.cx()+60, cy+156, sizeBody, what+g.disk().Dev, colInk)
		cv.Text(g.cx(), cy+220, sizeBody, "Remove the medium and boot the machine; GRUB starts it.", colBody)
		cv.Text(g.cx(), cy+254, sizeSmall, "hostname  "+g.host+"    login  root", colDim)
		g.button(g.cv.W-80, cy+g.layout3()-56, "Power off", true)

	case pageLive:
		g.chrome("Live system", "Work on this medium without installing anything.", "enter start   esc back")
		_, cy, _, _ := g.layout()
		lines := []string{
			"You get the running system itself: the whole userland",
			"is in RAM, writable, so scrab installs packages, files",
			"can be edited and everything behaves as if it were on",
			"a disk.",
			"",
			"Because it lives in RAM, a power-off or reboot discards",
			"all of it. That is the point: nothing on any disk is",
			"touched, and the next boot starts from the same image.",
			"",
			"Use it to try a fix or drive scrab without installing.",
			"",
			"RAM is the disk: use -m 2048 for big installs.",
		}
		for i, l := range lines {
			col := colBody
			if i >= 5 && i <= 7 {
				col = colInk
			}
			cv.FitText(g.cx(), cy+118+i*28, sizeBody, l, col, g.cw())
		}
		g.button(cv.W-80, cy+g.layout3()-56, "Start live session", true)
	}
}

func (g *guiApp) layout3() int {
	_, _, _, h := g.layout()
	return h
}

func (g *guiApp) field(x, y int, label, value string, active bool) {
	w := 520
	g.cv.Text(x, y, sizeSmall, label, colDim)
	bg := Color{0x0f, 0x15, 0x1c}
	g.cv.RoundRect(x, y+22, w, 40, 9, bg)
	if active {
		g.cv.StrokeRect(x, y+22, w, 40, 9, colBrand)
	} else {
		g.cv.StrokeRect(x, y+22, w, 40, 9, colLine)
	}
	if value == "" && !active {
		g.cv.Text(x+14, y+30, sizeBody, "(none)", colDim)
	} else {
		g.cv.Text(x+14, y+30, sizeBody, value, colInk)
	}
	if active && g.blink%2 == 0 {
		cx := x + 14 + TextWidth(sizeBody, value)
		g.cv.RoundRect(cx+1, y+32, 2, 22, 1, colBrand)
	}
}

// detectInstalls looks for a Silicrab root on every disk once, when the target
// list is built. Reading a superblock is a 1 KiB read, so this costs nothing and
// the disk list can say which disks are updatable instead of only "erase".
func (g *guiApp) detectInstalls() {
	g.existing = make([]ExistingRoot, len(g.disks))
	g.hasExisting = make([]bool, len(g.disks))
	for i, d := range g.disks {
		if e, ok := findExistingRoot(d); ok {
			g.existing[i] = e
			g.hasExisting[i] = true
		}
	}
}

// existingOf is the detected install on disk i, zero when there is none.
func (g *guiApp) existingOf(i int) ExistingRoot {
	if i >= 0 && i < len(g.existing) {
		return g.existing[i]
	}
	return ExistingRoot{}
}

// hasInstallOn reports whether disk i already carries Silicrab.
func (g *guiApp) hasInstallOn(i int) bool {
	return i >= 0 && i < len(g.hasExisting) && g.hasExisting[i]
}

func (g *guiApp) disk() Disk {
	if g.useDisk < len(g.disks) {
		return g.disks[g.useDisk]
	}
	return Disk{Dev: "/dev/sda"}
}

// ---- flow ----

func (g *guiApp) key(k keyEvent) {
	switch k.code {
	case 1: // esc
		g.back()
		return
	case 103, 108: // up / down
		if g.page == pageSettings {
			g.focus = 1 - g.focus
			return
		}
		// the down handler used to decrement and then increment again, so the
		// cursor never moved once it was past the first item
		if k.code == 103 {
			if g.sel > 0 {
				g.sel--
			}
		} else {
			g.sel++
		}
		g.clampSel()
	case 28: // enter
		g.enter()
	case 14: // backspace
		if g.page == pageSettings {
			if g.focus == 0 && len(g.host) > 0 {
				g.host = g.host[:len(g.host)-1]
			}
			if g.focus == 1 && len(g.pass) > 0 {
				g.pass = g.pass[:len(g.pass)-1]
			}
		}
	case 15: // tab
		if g.page == pageSettings {
			g.focus = 1 - g.focus
		}
	default:
		if g.page == pageSettings {
			if b, ok := keymap[k.code]; ok {
				ch := b
				if k.shift {
					ch = upper(b)
				}
				if g.focus == 0 && (b == '-' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')) && len(g.host) < 40 {
					g.host += string(ch)
				}
				if g.focus == 1 && len(g.pass) < 40 {
					g.pass += string(ch)
				}
			}
		}
	}
}

func upper(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - 32
	}
	return b
}

func (g *guiApp) clampSel() {
	n := 0
	switch g.page {
	case pageTarget:
		n = 4
	case pageDisk:
		n = len(g.disks) + 1
	case pageConfirm:
		n = 2
	case pageUpdate:
		n = 3
	}
	if n > 0 && g.sel >= n {
		g.sel = n - 1
	}
	if g.sel < 0 {
		g.sel = 0
	}
}

func (g *guiApp) back() {
	switch g.page {
	case pageTarget:
		g.page = pageWelcome
	case pageDisk:
		g.page = pageTarget
	case pageConfirm:
		g.page = pageDisk
	case pageUpdate:
		g.page = pageDisk
	case pageSettings:
		if g.updateMode {
			g.page = pageUpdate
			return
		}
		g.page = pageDisk
	case pageSummary:
		g.page = pageSettings
	case pageLive:
		g.page = pageTarget
	}
	g.sel = 0
}

func (g *guiApp) enter() {
	switch g.page {
	case pageWelcome:
		g.page = pageTarget
		g.sel = 0
	case pageTarget:
		switch g.sel {
		case 0:
			g.page = pageDisk
			g.sel = 0
		case 1:
			g.toCont = true
			g.startInstall()
		case 2:
			g.page = pageLive
			g.sel = 0
		case 3:
			g.quit = true
		}
	case pageDisk:
		if g.sel < len(g.disks) {
			g.useDisk = g.sel
			g.updateMode = false
			if g.hasInstallOn(g.useDisk) {
				g.page = pageUpdate
				g.sel = 0
				return
			}
			g.page = pageConfirm
			g.sel = 1 // land on Cancel, as the text installer does
		} else {
			g.page = pageTarget
		}
	case pageConfirm:
		if g.sel == 0 {
			g.page = pageSettings
			g.sel = 0
		} else {
			g.page = pageDisk
		}
	case pageUpdate:
		switch g.sel {
		case 0:
			g.updateMode = true
			g.page = pageSettings
			g.sel = 0
		case 1:
			g.updateMode = false
			g.page = pageConfirm
			g.sel = 1
		default:
			g.page = pageDisk
			g.sel = 0
		}
	case pageSettings:
		if strings.TrimSpace(g.host) == "" {
			g.host = "silicrab"
		}
		g.page = pageSummary
		g.sel = 0
	case pageSummary:
		g.startInstall()
	case pageDone, pageLive:
		g.quit = true
	case pageInstall:
		if g.instErr != nil {
			g.page = pageSummary
		}
	}
}

func (g *guiApp) startInstall() {
	if g.installing {
		return
	}
	g.installing = true
	g.page = pageInstall
	g.pct = 3
	g.logLines = []string{"starting"}
	g.installCh = make(chan installEvent, 64)
	cfg := g.cfg
	cfg.Hostname = g.host
	cfg.RootPass = g.pass
	dev := g.disk().Dev
	go func() {
		log := func(ok bool, line string) {
			select {
			case g.installCh <- installEvent{line: line}:
			default:
			}
		}
		var err error
		switch {
		case g.toCont:
			err = installToContainer("/root/container", cfg, log)
		case g.updateMode:
			err = installToDiskKeep(dev, cfg, log)
		default:
			err = installToDisk(dev, cfg, log)
		}
		g.installCh <- installEvent{pct: 100, err: err}
	}()
}

// step prints progress on stderr, which is the console: when this hangs on a
// machine we do not have, the last line on screen says where.
func step(format string, a ...any) {
	line := fmt.Sprintf("gui: "+format, a...)
	fmt.Fprintln(os.Stderr, line)
	// The panel is the only console until we take it over, and after that it
	// is gone: mirror onto the serial port so a freeze anywhere leaves a trace.
	if f, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0); err == nil {
		fmt.Fprintf(f, "\r\n%s\r\n", line)
		f.Close()
	}
}

// VT_IOCTL numbers the installer needs to own the panel (same values as sx's
// fbterm).
const (
	kdSetMode = 0x4B3A
)

func guiMain(cfg installConfig) int {
	step("opening the framebuffer")
	cv, err := openCanvas("/dev/fb0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "gui: no framebuffer: %v\n", err)
		return -1
	}
	defer cv.Close()
	step("framebuffer %dx%d %dbpp", cv.W, cv.H, cv.bpp)
	if !initFonts() {
		step("glyph atlas missing")
		return -1
	}
	step("scanning input devices")
	kb := openKeyboard()

	// Take the panel over the way sx does it: KD_GRAPHICS on the active VT,
	// which makes the kernel console stop drawing. Unbinding vtcon's fbcon
	// (echo 0 > /sys/class/vtconsole/vtcon0/bind) does the same job but can
	// block on some framebuffer drivers, and a blocked init is a frozen
	// machine with no message.
	if tty, err := os.OpenFile("/dev/tty0", os.O_RDWR, 0); err == nil {
		// KDSETMODE takes the mode as the ioctl value itself: passing a
		// pointer makes the kernel see a huge number and answer EINVAL.
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), kdSetMode, uintptr(1)); e != 0 {
			step("KD_GRAPHICS failed: %v", e)
		} else {
			step("console in KD_GRAPHICS")
		}
		defer func() {
			syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), kdSetMode, uintptr(0))
			tty.Close()
		}()
	} else {
		step("/dev/tty0: %v (fbcon may keep drawing)", err)
	}
	if kb == nil {
		fmt.Fprintf(os.Stderr, "gui: no keyboard device\n")
		return -1
	}
	defer kb.Close()
	step("first frame")

	// Everything is painted into a RAM canvas and copied to the panel once per
	// frame: a repaint then happens all at once instead of being watched.
	back := memCanvas(cv.W, cv.H)
	g := &guiApp{cv: back, fb: cv, kb: kb, cfg: cfg, host: cfg.Hostname, disks: listDisks()}
	g.detectInstalls()
	if g.host == "" {
		g.host = "silicrab"
	}
	fmt.Printf("gui: fb %dx%d, %d keyboard-less devices scanned\n", cv.W, cv.H, 0)

	keys := make(chan keyEvent, 16)
	go readKeys(kb, keys)
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()

	g.draw()
	dirty := false
	for !g.quit {
		select {
		case k := <-keys:
			g.key(k)
			dirty = true
		case e := <-g.chan2():
			if e.line != "" {
				g.logLines = append(g.logLines, e.line)
				if len(g.logLines) > 200 {
					g.logLines = g.logLines[len(g.logLines)-100:]
				}
			}
			if e.pct > 0 && e.pct >= g.pct {
				g.pct = e.pct
			}
			if e.pct == 100 {
				g.installing = false
				if e.err != nil {
					g.instErr = e.err
				} else {
					g.page = pageDone
				}
				close(g.installCh)
				g.installCh = nil
			}
			dirty = true
		case <-tick.C:
			g.blink++
			if g.page == pageSettings || g.page == pageInstall {
				dirty = true
			}
		}
		if dirty {
			g.draw()
			dirty = false
		}
	}
	if g.page != pageDone {
		// "Quit -- leave the installer" is not "the install finished": the caller
		// used to treat both as a successful run and powered the machine off, so
		// leaving the installer killed the live medium instead of dropping to the
		// shell (where the framebuffer terminal lives).
		return 1
	}
	return 0
}

// chan2 never blocks: nil channels in select are simply ignored.
func (g *guiApp) chan2() <-chan installEvent { return g.installCh }

// ---- offscreen rendering (local design check, no framebuffer needed) ----

func memCanvas(w, h int) *Canvas {
	stride := w * 4
	return &Canvas{W: w, H: h, stride: stride, pix: make([]byte, stride*h), bpp: 32,
		red:   fbBitfield{Offset: 16, Length: 8},
		green: fbBitfield{Offset: 8, Length: 8},
		blue:  fbBitfield{Offset: 0, Length: 8}}
}

func (c *Canvas) SavePPM(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintf(f, "P6\n%d %d\n255\n", c.W, c.H)
	row := make([]byte, c.W*3)
	for y := 0; y < c.H; y++ {
		for x := 0; x < c.W; x++ {
			col := c.at(x, y)
			row[x*3], row[x*3+1], row[x*3+2] = col.R, col.G, col.B
		}
		if _, err := f.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// renderPage paints one page of the flow into a memory canvas, so the look can
// be checked without a kernel, a VGA card or a reboot.
func renderPage(name string, w, h int) *Canvas {
	if !initFonts() {
		return nil
	}
	cv := memCanvas(w, h)
	g := &guiApp{cv: cv, host: "silicrab", disks: []Disk{
		{Dev: "/dev/sda", Size: 512 << 20, Model: "QEMU HARDDISK", Sectors: 1048576},
		{Dev: "/dev/sdb", Size: 16 << 30, Model: "USB 2.0 Flash", Sectors: 33554432, Removable: true},
	}}
	switch name {
	case "welcome":
		g.page = pageWelcome
	case "target":
		g.page, g.sel = pageTarget, 0
	case "disk":
		g.page, g.sel = pageDisk, 0
		g.existing = []ExistingRoot{{Part: "/dev/sda1", Label: "silicrab", Ver: "Silicrab Linux 0.1 \"SiC\""}, {}}
		g.hasExisting = []bool{true, false}
	case "disk-empty":
		g.page, g.sel, g.disks = pageDisk, 0, nil
	case "confirm":
		g.page, g.sel = pageConfirm, 0
	case "update":
		g.page, g.sel, g.useDisk = pageUpdate, 0, 0
		g.existing = []ExistingRoot{{Part: "/dev/sda1", Label: "silicrab", Ver: "Silicrab Linux 0.1 \"SiC\""}}
		g.hasExisting = []bool{true}
	case "summary-update":
		g.page, g.sel, g.useDisk, g.updateMode = pageSummary, 0, 0, true
		g.existing = []ExistingRoot{{Part: "/dev/sda1", Label: "silicrab"}}
		g.hasExisting = []bool{true}
	case "settings":
		g.page, g.sel = pageSettings, 0
	case "summary":
		g.page, g.sel = pageSummary, 0
	case "install":
		g.page, g.pct = pageInstall, 62
		g.logLines = []string{"partition table written", "formatted /dev/sda1 as ext2",
			"unpacking rootfs 41%", "GRUB core.img written"}
	case "done":
		g.page = pageDone
	}
	g.draw()
	return cv
}

// tick draws a check mark with two thick strokes, so it does not depend on a
// glyph existing in the atlas.
func (g *guiApp) tick(x, y, size int, col Color) {
	segs := [][4]float64{{0.16, 0.54, 0.42, 0.80}, {0.42, 0.80, 0.84, 0.22}}
	for _, s := range segs {
		x0, y0 := float64(x)+s[0]*float64(size), float64(y)+s[1]*float64(size)
		x1, y1 := float64(x)+s[2]*float64(size), float64(y)+s[3]*float64(size)
		steps := size * 2
		for i := 0; i <= steps; i++ {
			t := float64(i) / float64(steps)
			px := int(x0 + (x1-x0)*t)
			py := int(y0 + (y1-y0)*t)
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					g.cv.blend(px+dx, py+dy, col, 230)
				}
			}
		}
	}
}
