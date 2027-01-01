package main

// system applets: mount, umount, ps, kill, df, du

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func cmdMount(args []string) int {
	if len(args) == 0 {
		return listMounts()
	}
	if args[0] == "-t" && len(args) >= 4 {
		fstype, dev, dir := args[1], args[2], args[3]
		if err := syscall.Mount(dev, dir, fstype, 0, ""); err != nil {
			fmt.Fprintf(os.Stderr, "mount: %s on %s: %v\n", dev, dir, err)
			return 1
		}
		return 0
	}
	if len(args) == 2 {
		dev, dir := args[0], args[1]
		if err := syscall.Mount(dev, dir, "auto", 0, ""); err != nil {
			fmt.Fprintf(os.Stderr, "mount: %s on %s: %v\n", dev, dir, err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: mount [-t type] device dir | mount")
	return 1
}

func listMounts() int {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mount: %v\n", err)
		return 1
	}
	defer f.Close()
	b, _ := readAllLineText(f), 0
	fmt.Print(b)
	return 0
}

func cmdUmount(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: umount dir")
		return 1
	}
	if err := syscall.Unmount(args[0], 0); err != nil {
		fmt.Fprintf(os.Stderr, "umount: %v\n", err)
		return 1
	}
	return 0
}

type procEntry struct {
	pid, ppid int
	name      string
	state     string
}

func cmdPs(args []string) int {
	entries, err := readProcs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ps: %v\n", err)
		return 1
	}
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	fmt.Fprintf(w, "%6s %6s %5s %s\n", "PID", "PPID", "STAT", "COMMAND")
	for _, e := range entries {
		fmt.Fprintf(w, "%6d %6d %5s %s\n", e.pid, e.ppid, e.state, e.name)
	}
	return 0
}

func readProcs() ([]procEntry, error) {
	d, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var out []procEntry
	for _, n := range names {
		pid, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", n, "stat"))
		if err != nil {
			continue
		}
		s := string(data)
		// pid (comm) state ppid ...
		open := strings.IndexByte(s, '(')
		closeIdx := strings.LastIndexByte(s, ')')
		if open < 0 || closeIdx < 0 {
			continue
		}
		comm := s[open+1 : closeIdx]
		fields := strings.Fields(s[closeIdx+1:])
		e := procEntry{pid: pid, name: comm}
		if len(fields) > 0 {
			e.state = fields[0]
		}
		if len(fields) > 1 {
			e.ppid, _ = strconv.Atoi(fields[1])
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pid < out[j].pid })
	return out, nil
}

func cmdKill(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kill [-SIG] pid...")
		return 1
	}
	sig := syscall.SIGTERM
	var pids []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			if n, err := strconv.Atoi(a[1:]); err == nil {
				sig = syscall.Signal(n)
			} else {
				switch strings.ToUpper(strings.TrimPrefix(a, "-")) {
				case "KILL", "9":
					sig = syscall.SIGKILL
				case "HUP":
					sig = syscall.SIGHUP
				case "INT":
					sig = syscall.SIGINT
				case "TERM":
					sig = syscall.SIGTERM
				default:
					fmt.Fprintf(os.Stderr, "kill: unknown signal %q\n", a)
					return 1
				}
			}
			continue
		}
		pids = append(pids, a)
	}
	code := 0
	for _, p := range pids {
		pid, err := strconv.Atoi(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "kill: bad pid %q\n", p)
			code = 1
			continue
		}
		if err := syscall.Kill(pid, sig); err != nil {
			fmt.Fprintf(os.Stderr, "kill: %s: %v\n", p, err)
			code = 1
		}
	}
	return code
}

func cmdDf(args []string) int {
	var st syscall.Statfs_t
	fmt.Printf("%-20s %10s %10s %10s %5s %s\n", "FILESYSTEM", "1K-BLOCKS", "USED", "AVAIL", "USE%", "MOUNTED ON")
	targets := args
	if len(targets) == 0 {
		targets = []string{"/"}
	}
	for _, t := range targets {
		if err := syscall.Statfs(t, &st); err != nil {
			fmt.Fprintf(os.Stderr, "df: %s: %v\n", t, err)
			continue
		}
		bs := uint64(st.Bsize)
		total := st.Blocks * bs / 1024
		free := st.Bavail * bs / 1024
		used := total - (st.Bfree * bs / 1024)
		pct := 0
		if total > 0 {
			pct = int(used * 100 / total)
		}
		fmt.Printf("%-20s %10d %10d %10d %4d%% %s\n", deviceOf(t), total, used, free, pct, t)
	}
	return 0
}

func deviceOf(path string) string {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return "-"
	}
	defer f.Close()
	abs, _ := filepath.Abs(path)
	bestDev, bestPoint := "-", ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		mp := strings.ReplaceAll(fields[1], "\\040", " ")
		if strings.HasPrefix(abs, mp) && len(mp) > len(bestPoint) {
			bestPoint, bestDev = mp, fields[0]
		}
	}
	return bestDev
}

func cmdDu(args []string) int {
	summary, human := false, false
	var paths []string
	for _, a := range args {
		switch a {
		case "-s":
			summary = true
		case "-h":
			human = true
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	for _, p := range paths {
		var total int64
		if summary {
			total = walkSize(p)
			fmt.Printf("%s\t%s\n", sizeString(total, human), p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "du: %v\n", err)
			continue
		}
		for _, e := range entries {
			full := filepath.Join(p, e.Name())
			fmt.Printf("%s\t%s\n", sizeString(walkSize(full), human), full)
		}
	}
	return 0
}

func walkSize(p string) int64 {
	var total int64
	filepath.Walk(p, func(_ string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		total += fi.Size()
		return nil
	})
	return total
}

// poweroff / reboot / halt: Linux reboot(2) with the magic numbers.
func doReboot(cmd int) int {
	syscall.Sync()
	if err := syscall.Reboot(cmd); err != nil {
		fmt.Fprintf(os.Stderr, "reboot: %v\n", err)
		return 1
	}
	return 0
}

// console: hand the panel to sx's own framebuffer terminal. Run it from the
// kernel console when a small panel needs a grid that fits (F11/F12 zoom,
// Shift+PgUp scrollback); F10 gives the panel back to fbcon.
func cmdConsole(args []string) int {
	if code := runFramebufferConsole(); code >= 0 {
		return code
	}
	fmt.Fprintln(os.Stderr, "console: no usable framebuffer, staying on the kernel console")
	return 1
}

func cmdPoweroff(args []string) int { return doReboot(syscall.LINUX_REBOOT_CMD_POWER_OFF) }
func cmdReboot(args []string) int   { return doReboot(syscall.LINUX_REBOOT_CMD_RESTART) }
func cmdHalt(args []string) int     { return doReboot(syscall.LINUX_REBOOT_CMD_HALT) }
