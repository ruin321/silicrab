package main

// init: PID 1 inside a Silicrab container or the live image.

import (
	"fmt"
	"unsafe"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func cmdInit(args []string) int {
	// `sx init --mounts` only does the filesystem setup: handy to test the
	// mounts from a chroot without actually being PID 1.
	if len(args) > 0 && args[0] == "--mounts" {
		mountAll()
		return 0
	}
	// PID 1 has no controlling terminal when Droidspaces boots it, so every
	// failure path here must keep the process alive: otherwise the container
	// is torn down with "failed to boot correctly".
	say("silicrab init: starting")

	mountAll()

	if name := hostName(); name != "" {
		syscall.Sethostname([]byte(name))
		say("silicrab init: hostname " + name)
	}

	// The runtime gives us an interface and a DHCP server, not a configured
	// network: bring it up ourselves so https repositories work.
	ensureNetwork()

	os.Setenv("PATH", "/bin:/sbin:/usr/bin:/usr/sbin")
	os.Setenv("HOME", "/root")
	os.Setenv("TERM", "xterm")
	os.Setenv("SHELL", "/bin/sh")
	os.Setenv("PS1", "\\w # ")

	if _, err := os.Stat("/opt/silicrab/repo"); err == nil {
		// scrab is its own binary; calling `sx sync` would only fsync disks
		c := exec.Command("/bin/scrab", "sync")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			say("silicrab init: scrab sync failed: " + err.Error())
		}
	}

	// A framebuffer is the real console on a live medium: take it before the
	// isTTY shortcut below, or the greeting shell wins and the installer never
	// gets a chance to paint.
	// The installer can be steered from the kernel command line, so a machine
	// whose framebuffer path hangs still has a way in: sx.install=text runs the
	// text installer on the same panel, sx.install=off drops straight to the
	// shell.
	installMode := cmdlineValue("sx.install")

	_, installerErr := os.Stat("/sbin/silicrab-install")
	if installerErr != nil {
		say("silicrab init: no installer on this medium, going straight to the shell")
	}
	if installerErr == nil && canGraphical() && installMode != "off" {
		installerArgs := []string{"--gui"}
		if installMode == "text" {
			installerArgs = nil
			say("silicrab init: starting the text installer (sx.install=text)")
		} else {
			say("silicrab init: starting the graphical installer")
		}
		// The installer takes the panel itself (KD_GRAPHICS) once it has an
		// opened framebuffer, its glyphs and a keyboard. init must not do it
		// earlier: a half-started installer that dies after fbcon stopped
		// drawing is a frozen screen with nothing on it, which is exactly the
		// failure this line used to hide.
		c := exec.Command("/sbin/silicrab-install", installerArgs...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		err := c.Run()
		switch {
		case err == nil:
			say("silicrab init: installer finished")
		default:
			say("silicrab init: installer: " + err.Error())
			if ee, ok := err.(*exec.ExitError); ok {
				say("silicrab init: installer exit status " + strconv.Itoa(ee.ExitCode()))
			}
		}
		// Either the installer was quit or Live was chosen: from here on the
		// medium itself is the system, running out of RAM. Say so once, wrap
		// the prompt so it keeps saying so.
		say("silicrab init: live session: the whole system runs from RAM, " +
			"writes are lost on reboot")
		// The shell sources /etc/profile on start and that file sets PS1, so
		// the marker has to be written there as well or it never shows.
		os.Setenv("PS1", "[live] silicrab:\\w# ")
		_ = os.WriteFile("/etc/profile", []byte(
			"export PATH=/bin:/sbin:/usr/bin:/usr/sbin\n"+
				"export PS1='[live] silicrab:\\w# '\n"), 0o644)
	}

	// The kernel's own console is the default: at 1280x800 with fbcon's
	// TER16x32 font it is a large, readable 80x50 grid, and it is the one
	// place kernel messages and a panic dump show up. sx's own terminal is
	// better on a small panel (fits the grid, zoom, scrollback) but it paints
	// over the kernel log, so it is opt-in: `sx.console=sx` on the command
	// line, or the `console` applet from a shell.
	if cmdlineValue("sx.console") == "sx" && hasPanel() {
		if code := runFramebufferConsole(); code >= 0 {
			return code
		}
	}

	if isTTY(os.Stdin) {
		return runShell()
	}
	for _, dev := range []string{"/dev/tty0", "/dev/console", "/dev/tty1", "/dev/ttyS0", "/dev/tty"} {
		f, err := os.OpenFile(dev, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		say("silicrab init: console on " + dev)
		for fd := 0; fd < 3; fd++ {
			syscall.Dup3(int(f.Fd()), fd, 0)
		}
		syscall.Setsid()
		return runShell()
	}

	say("silicrab init: no console available, idling (PID 1)")
	for {
		time.Sleep(3600 * time.Second)
	}
}

// canGraphical reports whether a framebuffer and an input device exist: the
// graphical installer needs both, and without them the text UI is the honest
// fallback.
func canGraphical() bool {
	fb, err := os.OpenFile("/dev/fb0", os.O_RDWR, 0)
	if err != nil {
		say("silicrab init: no /dev/fb0 (" + err.Error() + "), text console it is")
		return false
	}
	fb.Close()
	matches, _ := filepath.Glob("/dev/input/event*")
	if len(matches) == 0 {
		say("silicrab init: no evdev input devices, text console it is")
		return false
	}
	say("silicrab init: framebuffer console ready")
	return true
}

// fbconBind attaches or detaches the framebuffer console driver. While the
// graphical installer owns the screen, vtcon's fbcon must not draw: its cursor
// blink paints a character cell on top of the installer every 400ms.
func fbconBind(bind bool) {
	// cursor blink off as well, for anything that rebinds behind our back
	_ = os.WriteFile("/sys/class/graphics/fbcon/cursor_blink", []byte("0"), 0644)
	ents, _ := filepath.Glob("/sys/class/vtconsole/vtcon*")
	val := []byte("0")
	if bind {
		val = []byte("1")
	}
	for _, e := range ents {
		name, err := os.ReadFile(e + "/name")
		if err != nil {
			continue
		}
		if !strings.Contains(strings.ToLower(string(name)), "frame buffer") {
			continue
		}
		if err := os.WriteFile(e+"/bind", val, 0644); err != nil {
			say("silicrab init: " + e + "/bind: " + err.Error())
		}
	}
}

func runShell() int {
	if b, err := os.ReadFile("/etc/motd"); err == nil {
		fmt.Fprint(os.Stdout, string(b))
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "/bin/sx"
	}
	c := exec.Command(exe, "sh")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	c.Env = os.Environ()
	_ = c.Run()
	// the shell exited: in a container PID 1 must not die, restart it
	say("silicrab init: shell exited, respawning")
	time.Sleep(time.Second)
	return runShell()
}

// cmdlineValue reads key=value from the kernel command line.
func cmdlineValue(key string) string {
	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ""
	}
	for _, f := range strings.Fields(string(b)) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

// hasPanel reports whether a framebuffer can be drawn on. It does not require
// evdev: the terminal reads keys from the VT, not from input devices.
func hasPanel() bool {
	f, err := os.OpenFile("/dev/fb0", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func mountAll() {
	type mnt struct{ dev, dir, fstype, opts string }
	list := []mnt{
		{"proc", "/proc", "proc", ""},
		{"sysfs", "/sys", "sysfs", ""},
		{"tmpfs", "/run", "tmpfs", ""},
		{"tmpfs", "/tmp", "tmpfs", ""},
	}
	for _, m := range list {
		os.MkdirAll(m.dir, 0755)
		if mountedAt(m.dir) {
			continue // the runtime already provided it (droidspaces mounts /proc, /sys, /run, /tmp)
		}
		if err := syscall.Mount(m.dev, m.dir, m.fstype, 0, m.opts); err != nil {
			say(fmt.Sprintf("silicrab init: mount %s: %v", m.dir, err))
		}
	}
	ensureDevNodes()
	// droidspaces already gives the container a private devpts
	// (newinstance,ptmxmode=0666) and binds /dev/pts/ptmx onto /dev/ptmx
	// before exec'ing us. Mounting another devpts on /dev/pts unconditionally
	// breaks exactly that pairing: /dev/ptmx keeps the old instance while
	// /dev/pts becomes a new one, the number ptmx hands out does not exist
	// there, and every openpty() in the container fails with ENOENT. So probe
	// first and only build a devpts if the one we were given does not work.
	ensurePty()
	os.MkdirAll("/dev/shm", 0755)
	_ = syscall.Mount("tmpfs", "/dev/shm", "tmpfs", 0, "mode=1777")
}

func ensureDevNodes() {
	if fi, err := os.Stat("/dev/null"); err != nil || fi.Mode()&os.ModeDevice == 0 {
		// /dev is empty. Mount the kernel's own devtmpfs first: it already holds
		// every device the kernel registered -- /dev/fb0, /dev/input/event*, the
		// disks -- while a hand-made tmpfs can only guess at them. Guessing is
		// exactly how the framebuffer went missing on the live medium: the screen
		// was a working efifb, and init still decided there was no console for it.
		if err := syscall.Mount("devtmpfs", "/dev", "devtmpfs", syscall.MS_NOSUID, "mode=0755"); err == nil {
			ensureFbNode()
			return
		} else {
			say(fmt.Sprintf("silicrab init: mount devtmpfs: %v", err))
		}
		// No devtmpfs (old kernel, or already replaced): make a small tmpfs and
		// populate it
		if err := syscall.Mount("tmpfs", "/dev", "tmpfs", syscall.MS_NOSUID|syscall.MS_STRICTATIME, "mode=755"); err != nil {
			say(fmt.Sprintf("silicrab init: mount /dev: %v", err))
		}
		os.MkdirAll("/dev/pts", 0755)
		syscall.Mount("devpts", "/dev/pts", "devpts", 0, "")
		nodes := []struct {
			name  string
			major uint32
			minor uint32
		}{
			{"null", 1, 3}, {"zero", 1, 5}, {"full", 1, 7},
			{"random", 1, 8}, {"urandom", 1, 9}, {"tty", 5, 0},
			{"console", 5, 1}, {"ptmx", 5, 2},
			// the virtual consoles: tty0 is whichever one the screen shows,
			// so a program can draw on the VGA display by writing to it
			{"tty0", 4, 0}, {"tty1", 4, 1}, {"ttyS0", 4, 64},
		}
		for _, n := range nodes {
			path := "/dev/" + n.name
			if err := syscall.Mknod(path, syscall.S_IFCHR|0666, int(mkdev(n.major, n.minor))); err != nil && err != syscall.EEXIST {
				say(fmt.Sprintf("silicrab init: mknod %s: %v", path, err))
				continue
			}
			os.Chmod(path, 0666)
		}
		// Block devices exist as oracle entries in sysfs but do not appear in
		// a fresh tmpfs /dev; without them mkfs and an installer have nothing
		// to open, even though /proc/partitions lists the disk.
		for _, b := range scanBlockNodes() {
			path := "/dev/" + b.name
			if err := syscall.Mknod(path, syscall.S_IFBLK|0600, int(mkdev(b.major, b.minor))); err != nil && err != syscall.EEXIST {
				say(fmt.Sprintf("silicrab init: mknod %s: %v", path, err))
			}
		}
		os.Symlink("/proc/self/fd", "/dev/fd")
		os.Symlink("/proc/self/fd/0", "/dev/stdin")
		os.Symlink("/proc/self/fd/1", "/dev/stdout")
		os.Symlink("/proc/self/fd/2", "/dev/stderr")
	}
	ensureFbNode()
}

// ensureFbNode puts /dev/fb0 back when /dev was assembled by hand. Major 29 is
// the framebuffer class and a machine has a single console framebuffer, so the
// node is derived from sysfs rather than invented.
func ensureFbNode() {
	if _, err := os.Stat("/dev/fb0"); err == nil {
		return
	}
	if _, err := os.Stat("/sys/class/graphics/fb0"); err != nil {
		return
	}
	if err := syscall.Mknod("/dev/fb0", syscall.S_IFCHR|0660, (29<<8)|0); err != nil {
		say(fmt.Sprintf("silicrab init: mknod /dev/fb0: %v", err))
	}
}

// scanBlockNodes reads the majors and minors of every disk and partition the
// kernel knows from sysfs, so /dev gets a node for each without anything being
// guessed.
func scanBlockNodes() []struct {
	name         string
	major, minor uint32
} {
	var out []struct {
		name         string
		major, minor uint32
	}
	disks, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil
	}
	add := func(name, nr string) {
		parts := strings.SplitN(strings.TrimSpace(nr), ":", 2)
		if len(parts) != 2 {
			return
		}
		mj, err1 := strconv.ParseUint(parts[0], 10, 32)
		mn, err2 := strconv.ParseUint(parts[1], 10, 32)
		if err1 != nil || err2 != nil {
			return
		}
		out = append(out, struct {
			name         string
			major, minor uint32
		}{name, uint32(mj), uint32(mn)})
	}
	for _, d := range disks {
		if b, err := os.ReadFile("/sys/block/" + d.Name() + "/dev"); err == nil {
			add(d.Name(), string(b))
		}
		subs, err := os.ReadDir("/sys/block/" + d.Name())
		if err != nil {
			continue
		}
		for _, sub := range subs {
			if b, err := os.ReadFile("/sys/block/" + d.Name() + "/" + sub.Name() + "/dev"); err == nil {
				add(sub.Name(), string(b))
			}
		}
	}
	return out
}

// ensurePtmx makes sure /dev/ptmx exists, which is what openpty() opens.
// ptyUsable does what openpty() does: open /dev/ptmx, unlock it, ask for a
// slave number, open that slave. A node that merely exists but cannot hand out
// a pty (ptmxmode 0000, wrong major/minor) fails here rather than in
// droidspaces' enter half a minute later.
func ptyUsable() error {
	const (
		tiocgptn   = 0x80045430 // _IOR('T', 0x30, int)
		tiocsptlck = 0x40045431 // _IOW('T', 0x31, int)
	)
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var zero, n int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tiocsptlck, uintptr(unsafe.Pointer(&zero))); e != 0 {
		return e
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tiocgptn, uintptr(unsafe.Pointer(&n))); e != 0 {
		return e
	}
	slave, err := syscall.Open(fmt.Sprintf("/dev/pts/%d", n), syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	syscall.Close(slave)
	return nil
}

// ensurePty leaves /dev/ptmx + /dev/pts in a state where openpty() works.
// If nothing usable is there, it mounts a private devpts instance and points
// /dev/ptmx at that instance's ptmx (symlink, or a bind over whatever was at
// /dev/ptmx if it cannot be unlinked).
func ensurePty() {
	os.MkdirAll("/dev/pts", 0755)
	if err := ptyUsable(); err == nil {
		say("silicrab init: /dev/ptmx ready, pty logins work")
		return
	} else {
		say(fmt.Sprintf("silicrab init: /dev/ptmx not usable (%v), setting up devpts", err))
	}
	if err := syscall.Mount("devpts", "/dev/pts", "devpts", 0, "newinstance,gid=5,mode=0620,ptmxmode=0666"); err != nil && err != syscall.EBUSY {
		say(fmt.Sprintf("silicrab init: mount /dev/pts: %v", err))
	}
	pointPtmx()
	if err := ptyUsable(); err == nil {
		say("silicrab init: /dev/ptmx ready, pty logins work")
	} else {
		say(fmt.Sprintf("silicrab init: no usable /dev/ptmx: %v (droidspaces enter will fail)", err))
	}
}

// pointPtmx makes /dev/ptmx name the ptmx of the devpts currently at /dev/pts.
func pointPtmx() {
	const target = "/dev/pts/ptmx"
	if _, err := os.Stat(target); err != nil {
		say(fmt.Sprintf("silicrab init: %s: %v", target, err))
	}
	os.Remove("/dev/ptmx")
	if _, err := os.Lstat("/dev/ptmx"); err == nil {
		// could not unlink it (it is a mount point): stack a bind on top
		if e := syscall.Mount(target, "/dev/ptmx", "", syscall.MS_BIND, ""); e != nil {
			say(fmt.Sprintf("silicrab init: bind %s -> /dev/ptmx: %v", target, e))
		}
		return
	}
	if err := os.Symlink("pts/ptmx", "/dev/ptmx"); err != nil {
		if e := syscall.Mount(target, "/dev/ptmx", "", syscall.MS_BIND, ""); e != nil {
			say(fmt.Sprintf("silicrab init: ptmx: %v", e))
		}
	}
}

// mountedAt reports whether something is already mounted on dir, so init does
// not stack a second proc/tmpfs over what the container runtime provided.
func mountedAt(dir string) bool {
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == dir {
			return true
		}
	}
	return false
}

func mkdev(major, minor uint32) uint64 {
	return uint64(major&0xfff)<<8 | uint64(minor&0xff) | uint64(minor&^0xff)<<12
}

func hostName() string {
	for _, p := range []string{"/etc/hostname", "/etc/scrab/hostname"} {
		b, err := os.ReadFile(p)
		if err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	return ""
}

// every line init says also goes to /boot.log at the root of the rootfs. The
// container console is not reachable from Android (and `droidspaces run` needs
// a pty, which is exactly what may be broken), so this file is the only way to
// read a boot that went wrong: cat /data/local/tmp/sx2/boot.log from Termux.
var bootLogPath = "/boot.log"

func say(msg string) {
	line := ":: " + msg
	fmt.Fprintln(os.Stdout, line)
	// While fbcon is unbound the VT console is a dummy and stdout goes
	// nowhere, so mirror onto the serial port: that is the only channel a
	// frozen screen still leaves open.
	if f, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0); err == nil {
		fmt.Fprintf(f, "\r\n%s\r\n", line)
		f.Close()
	}
	if f, err := os.OpenFile(bootLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		fmt.Fprintf(f, "%s %s\n", time.Now().Format("15:04:05.000"), line)
		f.Close()
	}
}
