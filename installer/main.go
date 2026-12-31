package main

import (
	"bufio"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"syscall"
)

// silicrab-install is the guided installer that ships inside the live image.
// It can also run unattended (`--auto`) for CI, which is how the project
// proves that an install produces a bootable disk instead of only claiming it.

var (
	flagAuto      = flag.String("auto", "", "install to this disk without asking (/dev/sda)")
	flagContainer = flag.String("container", "", "install a container rootfs into this directory")
	flagHostname  = flag.String("hostname", "silicrab", "hostname for the installed system")
	flagPassword  = flag.String("password", "", "root password (empty = no password)")
	flagYes       = flag.Bool("yes", false, "skip the final confirmation")
	flagSource    = flag.String("source", payloadDir, "directory holding rootfs.tar.xz, bzImage, boot.img, core.img")
)

func main() {
	flag.Parse()

	src := *flagSource
	rootfs := filepath.Join(src, "rootfs.tar.xz")
	if _, err := os.Stat(rootfs); err != nil {
		fmt.Fprintf(os.Stderr, "silicrab-install: no rootfs at %s\n", rootfs)
		os.Exit(1)
	}

	icfg := installConfig{
		Hostname: *flagHostname,
		RootPass: *flagPassword,
		Rootfs:   rootfs,
		Kernel:   filepath.Join(src, "bzImage"),
		BootImg:  filepath.Join(src, "boot.img"),
		CoreImg:  filepath.Join(src, "core.img"),
	}

	if *flagAuto != "" {
		if err := installToDisk(*flagAuto, icfg, nil); err != nil {
			fmt.Fprintf(os.Stderr, "silicrab-install: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf(":: install finished: %s (hostname %s)\n", *flagAuto, icfg.Hostname)
		return
	}
	if *flagContainer != "" {
		if err := installToContainer(*flagContainer, icfg, nil); err != nil {
			fmt.Fprintf(os.Stderr, "silicrab-install: %v\n", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(interactive(icfg))
}

// Source is kept so the flag default has a name in one place.
func Source() string { return payloadDir }

// --- guided flow ------------------------------------------------------------

func interactive(cfg installConfig) int {
	restore := rawMode()
	defer restore()
	s := newScreen()
	defer s.close()

	// Welcome
	s.frame("", "welcome", "")
	s.body("%sSilicrab Linux %s0.1 \"SiC\"%s installer", accent, bold, reset)
	s.blank()
	s.wrap("This installs a self-built Silicrab system onto a disk or into a container " +
		"directory. Everything on the chosen disk is erased; the installer writes " +
		"the partition table, formats ext2 with our own mkfs, unpacks the rootfs " +
		"and drops in GRUB.")
	s.blank()
	s.box([]string{
		dim + "rootfs  " + reset + filepath.Base(cfg.Rootfs),
		dim + "kernel  " + reset + filepath.Base(cfg.Kernel),
		dim + "boot    " + reset + "GRUB (shipped in this image)",
	}, dim)
	s.blank()
	s.body(dim + "Enter 继续   Esc 退出" + reset)
	switch readKey() {
	case keyEsc:
		return 1
	}

	for {
		s.clearBody()
		s.frame("安装目标", "step 1/4", "")
		s.body("把系统装到哪里？")
		s.blank()
		s.menuStart()
		pick := s.menu([]string{
			"磁盘  —  整盘安装，写入 MBR + GRUB，装完可直接启动",
			"容器  —  解包成 Droidspaces 用的 rootfs 目录",
			"退出",
		}, 0)
		switch pick {
		case 0:
			if code := diskFlow(s, cfg); code != -2 {
				if code == 0 {
					s.clearBody()
					s.frame("安装完成", "done", "")
					s.body("%s安装完成。%s", green, reset)
					s.blank()
					for _, l := range s.logLines {
						s.body("%s✓%s %s", green, reset, l)
					}
					s.blank()
					s.body("取出安装介质并重启，系统会从硬盘启动。")
					s.blank()
					s.body(dim + "Enter 关机" + reset)
					readKey()
					powerOff()
					return 0
				}
				return code
			}
		case 1:
			if code := containerFlow(s, cfg); code != -2 {
				if code == 0 {
					s.clearBody()
					s.frame("安装完成", "done", "")
					s.body("%srootfs 已就绪。%s", green, reset)
					s.blank()
					for _, l := range s.logLines {
						s.body("%s✓%s %s", green, reset, l)
					}
					s.blank()
					s.powerOffHint()
					s.body(dim + "Enter 关机" + reset)
					readKey()
					powerOff()
					return 0
				}
				return code
			}
		default:
			return 0
		}
	}
}

func (s *Screen) powerOffHint() {}

// wrap prints a paragraph, re-flowed to the screen width.
func (s *Screen) wrap(text string) {
	width := s.width() - 4
	words := strings.Fields(text)
	line := ""
	for _, w := range words {
		if len(line)+len(w)+1 > width {
			s.body("%s", line)
			line = w
			continue
		}
		if line == "" {
			line = w
		} else {
			line += " " + w
		}
	}
	if line != "" {
		s.body("%s", line)
	}
}

func (s *Screen) clearBody() {
	// Move to the first body row and wipe everything below it.
	s.bodyStart = s.drawn + 3
	_ = s.bodyStart
	w("\x1b[3;1H\x1b[J")
	s.drawn = 0
}

func (s *Screen) menuStart() { s.blank() }

// --- disk flow --------------------------------------------------------------

func diskFlow(s *Screen, cfg installConfig) int {
	disks := listDisks()
	if len(disks) == 0 {
		s.clearBody()
		s.frame("没有找到磁盘", "step 2/4", "")
		s.body("%s未检测到可用磁盘。%s", red, reset)
		s.blank()
		s.body("如果是虚拟机，请确认已挂载一块硬盘；如果是真机，确认 SATA/NVMe 控制器已加载。")
		s.blank()
		s.body(dim + "Enter 返回" + reset)
		readKey()
		return -2
	}

	items := make([]string, 0, len(disks)+1)
	for _, d := range disks {
		model := d.Model
		if model == "" {
			model = "磁盘"
		}
		if d.Removable {
			model += " (可移动)"
		}
		items = append(items, fmt.Sprintf("%-12s %8s  %s", d.Dev, humanSize(d.Size), model))
	}
	items = append(items, dim+"返回")

	s.clearBody()
	s.frame("选择磁盘", "step 2/4", "")
	s.body("整盘将被格式化，盘上数据全部丢失。")
	s.blank()
	idx := s.menu(items, 0)
	if idx < 0 || idx == len(disks) {
		return -2
	}
	d := disks[idx]

	s.clearBody()
	s.frame("确认", "step 2/4", "")
	s.body("%s即将擦除 %s（%s）%s", red, d.Dev, humanSize(d.Size), reset)
	s.blank()
	if has, detail := readMBR(d.Dev); has {
		s.body("%s该盘已有分区表：%s", red, reset)
		for _, l := range strings.Split(detail, "\n") {
			s.body("  %s", l)
		}
		s.blank()
	} else {
		s.body(dim + "该盘当前没有可识别的分区表。" + reset)
	}
	s.body("确认继续？")
	s.blank()
	s.menuStart()
	if s.menu([]string{"取消", "擦除并安装"}, 0) != 1 {
		return -2
	}

	s.clearBody()
	s.frame("系统设置", "step 3/4", "")
	host, _ := s.input("主机名", *flagHostname, false)
	pass, _ := s.input("root 密码（留空 = 空密码）", "", true)

	s.clearBody()
	s.frame("摘要", "step 4/4", "")
	s.body("目标磁盘   %s%s  %s", bold, d.Dev, humanSize(d.Size))
	s.body("分区       %s1  从扇区 %d 到末尾，类型 0x83", d.Dev, partStartLBA)
	s.body("文件系统   ext2（Silicrab mkfs.ext2，块 4096）")
	s.body("引导       GRUB（来自本安装介质）")
	s.body("主机名     %s", host)
	if pass == "" {
		s.body("root 密码  空（登录不需密码）")
	} else {
		s.body("root 密码  %s", strings.Repeat("*", len(pass)))
	}
	s.blank()
	s.body("%s点『开始安装』后不可撤销。%s", red, reset)
	s.blank()
	s.menuStart()
	if s.menu([]string{"返回", "开始安装"}, 0) != 1 {
		return -2
	}

	cfg.Hostname, cfg.RootPass = host, pass

	s.clearBody()
	s.frame("正在安装", "step 4/4", "")
	s.body("目标 %s，请稍候……", d.Dev)
	s.blank()

	if err := installToDisk(d.Dev, cfg, func(ok bool, msg string) { s.step(ok, msg) }); err != nil {
		s.blank()
		s.body("%s安装失败：%v%s", red, err, reset)
		s.blank()
		s.body(dim + "Enter 返回" + reset)
		readKey()
		return -2
	}
	return 0
}

// installToDisk does the real work; log receives progress lines.
func installToDisk(dev string, cfg installConfig, log func(bool, string)) error {
	say := func(ok bool, msg string) {
		if log != nil {
			log(ok, msg)
			return
		}
		mark := "::"
		if !ok {
			mark = "!!"
		}
		fmt.Printf("%s %s\n", mark, msg)
	}
	fail := func(msg string, err error) error {
		if log == nil {
			return fmt.Errorf("%s: %v", msg, err)
		}
		say(false, msg+": "+err.Error())
		return fmt.Errorf("%s: %v", msg, err)
	}

	d := Disk{Dev: dev}
	d.Sectors = readIntFile(filepath.Join("/sys/class/block", filepath.Base(dev), "size"))
	if d.Sectors == 0 {
		return fmt.Errorf("%s: not a block device", dev)
	}

	// 1. partition table + GRUB stage 1
	bootCode, err := os.ReadFile(cfg.BootImg)
	if err != nil {
		return fail("reading boot.img", err)
	}
	parts := []partEntry{{
		bootable: 0x80,
		typ:      partTypeLinux,
		startLBA: partStartLBA,
		sectors:  uint32(d.Sectors - partStartLBA),
	}}
	if err := writeMBR(dev, bootCode, parts); err != nil {
		return fail("writing partition table", err)
	}
	say(true, "partition table written (1 partition, sector "+fmt.Sprint(partStartLBA)+")")

	// 2. GRUB core.img goes into the gap before the first partition
	core, err := os.ReadFile(cfg.CoreImg)
	if err != nil {
		return fail("reading core.img", err)
	}
	pad := len(core) % 512
	if pad != 0 {
		core = append(core, make([]byte, 512-pad)...)
	}
	if int64(len(core)/512) > partStartLBA-1 {
		return fmt.Errorf("core.img is %d sectors, does not fit before sector %d", len(core)/512, partStartLBA)
	}
	f, err := os.OpenFile(dev, os.O_WRONLY, 0)
	if err != nil {
		return fail("opening "+dev, err)
	}
	if _, err := f.WriteAt(core, 512); err != nil {
		f.Close()
		return fail("writing core.img", err)
	}
	f.Sync()
	f.Close()
	say(true, fmt.Sprintf("GRUB core.img written (%d sectors at LBA 1)", len(core)/512))

	// 3. format the partition with our own mkfs. The table was just written,
	// so the kernel has to re-read it, which is asynchronous: ask for the
	// re-read, wait until sysfs lists the partition, then make /dev entry for
	// it. mkfs opens the partition by name and would otherwise fail with "no
	// such file or directory" while /proc/partitions already shows it.
	part := partName(dev, 1)
	refreshPartitions(dev)
	if err := waitBlockNode(part, 5*time.Second); err != nil {
		return err
	}
	if err := ensureDeviceNode(part); err != nil {
		return err
	}
	mkfs := findTool("mkfs.ext2", "mke2fs")
	if mkfs == "" {
		return fmt.Errorf("mkfs.ext2 not found in the live image")
	}
	out, err := run(mkfs, "-q", "-L", "silicrab", part)
	if err != nil {
		return fail("mkfs.ext2 "+part+" ("+strings.TrimSpace(out)+")", err)
	}
	say(true, "formatted "+part+" as ext2")

	uuid, err := fsUUID(part)
	if err != nil {
		return fail("reading filesystem UUID", err)
	}

	// 4. mount and unpack
	mnt := "/mnt/silicrab-install"
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return fail("creating "+mnt, err)
	}
	if err := syscall.Mount(part, mnt, "ext2", 0, ""); err != nil {
		return fail("mounting "+part, err)
	}
	defer syscall.Unmount(mnt, 0)
	say(true, "mounted at "+mnt)

	prog := func(name string, pct int) {}
	_ = prog
	if err := extractRootfs(cfg.Rootfs, mnt, nil); err != nil {
		return fail("unpacking rootfs", err)
	}
	say(true, "rootfs unpacked")

	// 5. configure
	finishInstall(mnt, cfg, true, "UUID="+uuid, say)

	syscall.Sync()
	if err := syscall.Unmount(mnt, 0); err != nil {
		return fail("unmounting "+mnt, err)
	}
	say(true, "flushed and unmounted")
	return nil
}

// partName maps a disk to its first partition name, handling both the
// /dev/sda1 style and the /dev/nvme0n1p1 style.
func partName(dev string, n int) string {
	b := filepath.Base(dev)
	if strings.HasPrefix(b, "nvme") || strings.HasPrefix(b, "mmcblk") || strings.HasPrefix(b, "loop") {
		return dev + "p" + fmt.Sprint(n)
	}
	return dev + fmt.Sprint(n)
}

// waitBlockNode blocks until sysfs lists <dev>, which is how long the kernel
// takes to finish re-reading a partition table. Without the wait, the node is
// made from a sysfs entry that is not there yet.
func waitBlockNode(dev string, d time.Duration) error {
	name := filepath.Base(dev)
	deadline := time.Now().Add(d)
	for {
		if _, err := os.ReadFile("/sys/class/block/" + name + "/dev"); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the kernel never listed %s after re-reading the table; /dev holds: %s", dev, listDev())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// refreshPartitions asks the kernel to re-read a disk's partition table.
func refreshPartitions(dev string) {
	f, err := os.Open(dev)
	if err != nil {
		return
	}
	defer f.Close()
	const BLKRRPART = 0x125f
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), BLKRRPART, 0)
}

// --- container flow ---------------------------------------------------------

func containerFlow(s *Screen, cfg installConfig) int {
	s.clearBody()
	s.frame("容器安装", "step 2/4", "")
	s.body("解包成一个可直接交给 Droidspaces 的 rootfs 目录。")
	s.blank()
	dir, ok := s.input("目标目录", "/root/silicrab-rootfs", false)
	if !ok {
		return -2
	}
	host, _ := s.input("主机名", *flagHostname, false)
	cfg.Hostname = host

	s.clearBody()
	s.frame("正在安装", "step 3/4", "")
	s.body("目标 %s", dir)
	s.blank()
	if err := installToContainer(dir, cfg, func(ok bool, msg string) { s.step(ok, msg) }); err != nil {
		s.blank()
		s.body("%s安装失败：%v%s", red, err, reset)
		s.blank()
		s.body(dim + "Enter 返回" + reset)
		readKey()
		return -2
	}
	return 0
}

func installToContainer(dir string, cfg installConfig, log func(bool, string)) error {
	say := func(ok bool, msg string) {
		if log != nil {
			log(ok, msg)
			return
		}
		fmt.Printf(":: %s\n", msg)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// A container rootfs is a whole filesystem: refuse to dump it into a
	// non-empty directory that does not already look like one of ours.
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		if _, err := os.Stat(filepath.Join(dir, "bin/sx")); err != nil {
			return fmt.Errorf("%s is not empty and does not look like a Silicrab rootfs", dir)
		}
	}
	if err := extractRootfs(cfg.Rootfs, dir, nil); err != nil {
		return fmt.Errorf("unpacking rootfs: %w", err)
	}
	say(true, "rootfs unpacked into "+dir)
	finishInstall(dir, cfg, false, "", say)
	return nil
}

// --- misc ------------------------------------------------------------------

func powerOff() {
	// Try the polite route first, then fall back to the reboot syscall.
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err == nil {
		return
	}
	// Without CAP_SYS_BOOT the installer just returns to the live shell.
	fmt.Println("poweroff failed; exiting to the live shell")
}

var _ = bufio.NewReader
var _ = io.EOF
var _ = binary.LittleEndian
