package main

// init: PID 1 inside a Silicrab container or the live image.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func cmdInit(args []string) int {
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

	if isTTY(os.Stdin) {
		return runShell()
	}
	for _, dev := range []string{"/dev/console", "/dev/tty1", "/dev/ttyS0", "/dev/tty"} {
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

func mountAll() {
	type mnt struct{ dev, dir, fstype string }
	list := []mnt{
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
		{"devpts", "/dev/pts", "devpts"},
		{"tmpfs", "/run", "tmpfs"},
		{"tmpfs", "/tmp", "tmpfs"},
	}
	for _, m := range list {
		os.MkdirAll(m.dir, 0755)
		if err := syscall.Mount(m.dev, m.dir, m.fstype, 0, ""); err != nil {
			say(fmt.Sprintf("silicrab init: mount %s: %v", m.dir, err))
		}
	}
	ensureDevNodes()
}

func ensureDevNodes() {
	if fi, err := os.Stat("/dev/null"); err != nil || fi.Mode()&os.ModeDevice == 0 {
		// /dev is probably an empty dir: make a small tmpfs and populate it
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
		}
		for _, n := range nodes {
			path := "/dev/" + n.name
			syscall.Mknod(path, syscall.S_IFCHR|0666, int(mkdev(n.major, n.minor)))
			os.Chmod(path, 0666)
		}
		os.Symlink("/proc/self/fd", "/dev/fd")
		os.Symlink("/proc/self/fd/0", "/dev/stdin")
		os.Symlink("/proc/self/fd/1", "/dev/stdout")
		os.Symlink("/proc/self/fd/2", "/dev/stderr")
	}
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

func say(msg string) {
	fmt.Fprintln(os.Stdout, ":: "+msg)
}
