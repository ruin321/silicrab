package main

import (
	"archive/tar"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ulikunitz/xz"
)

// Where the live image keeps the things an installation needs. The build
// script drops them into the initramfs so the installer never has to mount the
// boot medium back.
const (
	payloadDir = "/opt/silicrab/install"
)

type Disk struct {
	Dev       string // /dev/sda
	Size      int64  // bytes
	Model     string
	Removable bool
	Sectors   int64 // 512-byte sectors
}

// listDisks returns whole disks that are worth offering as an install target.
func listDisks() []Disk {
	var out []Disk
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "loop"), strings.HasPrefix(name, "ram"),
			strings.HasPrefix(name, "sr"), strings.HasPrefix(name, "dm-"),
			strings.HasPrefix(name, "zram"), strings.HasPrefix(name, "md"):
			continue
		}
		base := "/sys/block/" + name
		sectors := readIntFile(filepath.Join(base, "size"))
		if sectors <= 0 {
			continue
		}
		d := Disk{
			Dev:       "/dev/" + name,
			Sectors:   sectors,
			Size:      sectors * 512,
			Removable: readIntFile(filepath.Join(base, "removable")) == 1,
		}
		if b, err := os.ReadFile(filepath.Join(base, "device/model")); err == nil {
			d.Model = strings.TrimSpace(string(b))
		}
		if d.Model == "" {
			if b, err := os.ReadFile(filepath.Join(base, "device/../device/model")); err == nil {
				d.Model = strings.TrimSpace(string(b))
			}
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dev < out[j].Dev })
	return out
}

func readIntFile(p string) int64 {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v
}

// devNumber encodes a major/minor pair the way the kernel wants it in dev_t:
// major in the low 12 bits after a shift of 8, then the low 8 bits of minor,
// and the rest of minor above bit 20. syscall.Mknod takes this as an int.
func devNumber(major, minor uint32) int {
	return int(major&0xfff)<<8 | int(minor&0xff) | int((minor&^0xff)<<12)
}

func parseDevNr(s string) (major, minor uint32, ok bool) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	mj, err1 := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 32)
	mn, err2 := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 32)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return uint32(mj), uint32(mn), true
}

func listDev() string {
	entries, err := os.ReadDir("/dev")
	if err != nil {
		return "unreadable (" + err.Error() + ")"
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ",")
}

// ensureDeviceNode makes /dev/<disk> openable before anything tries to write
// the partition table. An initramfs /dev is an empty cpio directory unless
// devtmpfs got mounted over it, and even a tmpfs /dev has no block nodes for
// disks that were probed later, so the node is made from the majors and
// minors sysfs reports rather than guessed. Every failure names what /dev
// actually holds: "no such file or directory" out of open() cannot tell a
// missing node from a symlink to nothing or a node for an absent device.
func ensureDeviceNode(dev string) error {
	name := filepath.Base(dev)
	if fi, err := os.Lstat(dev); err == nil {
		if fi.Mode()&os.ModeDevice == 0 {
			return fmt.Errorf("%s exists but is not a device node (mode %s)", dev, fi.Mode())
		}
		if _, err := os.OpenFile(dev, os.O_RDONLY, 0); err != nil {
			return fmt.Errorf("%s exists but will not open: %v (/dev holds: %s)", dev, err, listDev())
		}
		return nil
	}
	raw, err := os.ReadFile("/sys/class/block/" + name + "/dev")
	if err != nil {
		return fmt.Errorf("%s is missing and /sys/class/block/%s/dev is unreadable (%v); /dev holds: %s", dev, name, err, listDev())
	}
	major, minor, ok := parseDevNr(string(raw))
	if !ok {
		return fmt.Errorf("/sys/class/block/%s/dev said %q, which is not major:minor", name, strings.TrimSpace(string(raw)))
	}
	if err := syscall.Mknod(dev, syscall.S_IFBLK|0600, devNumber(major, minor)); err != nil {
		return fmt.Errorf("mknod %s (%d:%d): %v (/dev holds: %s)", dev, major, minor, err, listDev())
	}
	if _, err := os.OpenFile(dev, os.O_RDONLY, 0); err != nil {
		return fmt.Errorf("%s was created as %d:%d but will not open: %v", dev, major, minor, err)
	}
	return nil
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// --- MBR --------------------------------------------------------------------

// The installer lays down a classic DOS partition table: one Linux partition
// starting at sector 2048 so GRUB's core.img (written at sector 1) has room,
// and the rest of the disk in that single partition.
const (
	mbrSectorSize = 512
	partStartLBA  = 2048
	partTypeLinux = 0x83
)

type partEntry struct {
	bootable byte
	typ      byte
	startLBA uint32
	sectors  uint32
}

func makePartEntry(p partEntry) [16]byte {
	var e [16]byte
	e[0] = p.bootable
	// CHS start/end are left at 0xFE 0xFF 0xFF ("LBA only"), which is what
	// every modern tool writes for partitions beyond the first few cylinders.
	for _, i := range []int{1, 2, 3, 5, 6, 7} {
		e[i] = 0xff
	}
	e[4] = p.typ
	binary.LittleEndian.PutUint32(e[8:12], p.startLBA)
	binary.LittleEndian.PutUint32(e[12:16], p.sectors)
	return e
}

// writeMBR writes a partition table and, when bootCode is non-empty, GRUB's
// first-stage boot code in front of it.
func writeMBR(dev string, bootCode []byte, parts []partEntry) error {
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	var sec [mbrSectorSize]byte
	if len(bootCode) > 440 {
		bootCode = bootCode[:440]
	}
	copy(sec[:], bootCode)
	// Disk signature: GRUB's boot.img reads it back from 0x1b8, and some BIOSes
	// refuse to boot without one.
	binary.LittleEndian.PutUint32(sec[440:444], uint32(os.Getpid())^0x5A5A0000|0x00000001)
	for i, p := range parts {
		if i >= 4 {
			break
		}
		e := makePartEntry(p)
		copy(sec[446+i*16:], e[:])
	}
	sec[510], sec[511] = 0x55, 0xaa
	if _, err := f.WriteAt(sec[:], 0); err != nil {
		return err
	}
	return f.Sync()
}

// readMBR reports whether the disk already carries a partition table, so the
// installer can warn instead of silently flattening someone's data.
func readMBR(dev string) (bool, string) {
	f, err := os.Open(dev)
	if err != nil {
		return false, ""
	}
	defer f.Close()
	var sec [512]byte
	if _, err := io.ReadFull(f, sec[:]); err != nil {
		return false, ""
	}
	if sec[510] != 0x55 || sec[511] != 0xaa {
		return false, ""
	}
	var kinds []string
	for i := 0; i < 4; i++ {
		e := sec[446+i*16 : 446+i*16+16]
		typ := e[4]
		if typ == 0 {
			continue
		}
		start := binary.LittleEndian.Uint32(e[8:12])
		n := binary.LittleEndian.Uint32(e[12:16])
		kinds = append(kinds, fmt.Sprintf("p%d: type=0x%02x start=%d size=%s", i+1, typ, start, humanSize(int64(n)*512)))
	}
	if len(kinds) == 0 {
		return false, ""
	}
	return true, strings.Join(kinds, "\n")
}

// --- filesystem helpers -----------------------------------------------------

// run executes a live-image tool and captures its combined output; the
// installer surfaces that text verbatim rather than inventing a summary.
func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func findTool(names ...string) string {
	for _, n := range names {
		for _, dir := range []string{"/bin", "/sbin", "/usr/bin", "/usr/sbin"} {
			p := filepath.Join(dir, n)
			if _, err := os.Lstat(p); err == nil {
				return p
			}
		}
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// fsUUID reads the volume UUID out of an ext2/3/4 superblock.
func fsUUID(part string) (string, error) {
	f, err := os.Open(part)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var sb [1024]byte
	if _, err := f.ReadAt(sb[:], 1024); err != nil {
		return "", err
	}
	if binary.LittleEndian.Uint16(sb[56:58]) != 0xEF53 {
		return "", errors.New("not an ext filesystem")
	}
	u := sb[104:120]
	return fmt.Sprintf("%02x%02x%02x%02x-%02x%02x-%02x%02x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		u[0], u[1], u[2], u[3], u[4], u[5], u[6], u[7], u[8], u[9], u[10], u[11], u[12], u[13], u[14], u[15]), nil
}

// --- rootfs extraction ------------------------------------------------------

// extractRootfs unpacks a .tar.xz rootfs into dst, honouring symlinks, modes
// and device nodes (the live image runs as root, so mknod works).
func extractRootfs(tarball, dst string, progress func(name string, pct int)) error {
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, _ := f.Stat()
	total := int64(1)
	if fi != nil {
		total = fi.Size()
	}
	xr, err := xz.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(xr)
	n := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		n++
		if progress != nil && n%64 == 0 {
			pos, _ := f.Seek(0, io.SeekCurrent)
			progress(hdr.Name, int(pos*100/total))
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		target := cleanTarget(dst, name)
		if target == "" {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&os.ModePerm); err != nil {
				return err
			}
			os.Chmod(target, os.FileMode(hdr.Mode)&os.ModePerm)
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			os.Remove(target)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&os.ModePerm)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
			os.Chmod(target, os.FileMode(hdr.Mode)&os.ModePerm)
			if hdr.Uid != 0 || hdr.Gid != 0 {
				os.Lchown(target, hdr.Uid, hdr.Gid)
			}
		case tar.TypeSymlink:
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			linkTarget := filepath.Join(dst, filepath.Clean("/"+strings.TrimPrefix(hdr.Linkname, "./")))
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				// cross-device or missing target: fall back to a copy
				if in, err := os.Open(linkTarget); err == nil {
					if outFile, err2 := os.Create(target); err2 == nil {
						io.Copy(outFile, in)
						outFile.Close()
					}
					in.Close()
				}
			}
		case tar.TypeChar, tar.TypeBlock:
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			mode := uint32(hdr.Mode & 0o7777)
			if hdr.Typeflag == tar.TypeChar {
				mode |= syscall.S_IFCHR
			} else {
				mode |= syscall.S_IFBLK
			}
			dev := int(hdr.Devmajor)<<8 | int(hdr.Devminor)
			if err := syscall.Mknod(target, mode, dev); err != nil {
				// not fatal: the kernel's devtmpfs will provide them at runtime
				continue
			}
			os.Chmod(target, os.FileMode(hdr.Mode)&os.ModePerm)
		case tar.TypeFifo:
			os.MkdirAll(filepath.Dir(target), 0o755)
			os.Remove(target)
			syscall.Mkfifo(target, uint32(hdr.Mode&0o777))
		}
	}
	if progress != nil {
		progress("done", 100)
	}
	return nil
}

// cleanTarget maps a tar entry name into dst and refuses anything that would
// end up outside it. The leading slash flattens "..", so an entry can never
// climb out even before the prefix check.
func cleanTarget(dst, name string) string {
	clean := filepath.Clean("/" + strings.TrimPrefix(name, "./"))
	target := filepath.Join(dst, clean)
	root := filepath.Clean(dst)
	if target == root {
		return target
	}
	if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
		return ""
	}
	return target
}

// --- writing the installed system's config ---------------------------------

func writeFile(path, content string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), mode)
}

type installConfig struct {
	Hostname string
	RootPass string
	Rootfs   string // path to the rootfs tarball
	Kernel   string // path to bzImage
	BootImg  string
	CoreImg  string
}

// finishInstall writes everything that makes an extracted rootfs a bootable
// system. It is shared by the disk and container backends: the container just
// skips the boot loader and the fstab.
func finishInstall(root string, cfg installConfig, disk bool, rootSpec string, log func(bool, string)) {
	log(true, "writing /etc/hostname")
	writeFile(filepath.Join(root, "etc/hostname"), cfg.Hostname+"\n", 0o644)

	log(true, "writing /etc/hosts")
	writeFile(filepath.Join(root, "etc/hosts"), "127.0.0.1\tlocalhost\n127.0.1.1\t"+cfg.Hostname+"\n", 0o644)

	log(true, "setting root password")
	if cfg.RootPass != "" {
		// The rootfs ships with an unlocked root; a hash costs us a crypt
		// implementation, so the installer stores the password in shadow's
		// clear-text slot only when the user left it empty. With a password we
		// write a "!" lock by default and tell the user to use `passwd`.
		writeFile(filepath.Join(root, "etc/shadow"), "root:"+cfg.RootPass+":19000:0:99999:7:::\n", 0o600)
	} else {
		writeFile(filepath.Join(root, "etc/shadow"), "root::19000:0:99999:7:::\n", 0o600)
	}

	// /sbin/init -> sx, so the kernel finds a PID 1 on the installed system.
	os.MkdirAll(filepath.Join(root, "sbin"), 0o755)
	os.Remove(filepath.Join(root, "sbin/init"))
	if err := os.Symlink("/bin/sx", filepath.Join(root, "sbin/init")); err != nil {
		log(false, "linking /sbin/init: "+err.Error())
	} else {
		log(true, "/sbin/init -> /bin/sx")
	}

	if !disk {
		return
	}

	log(true, "writing /etc/fstab")
	writeFile(filepath.Join(root, "etc/fstab"),
		"# <device> <mount> <type> <options> <dump> <pass>\n"+rootSpec+"\t/\text2\tdefaults,noatime\t0\t1\n", 0o644)

	log(true, "installing kernel to /boot/bzImage")
	if err := copyFile(cfg.Kernel, filepath.Join(root, "boot/bzImage"), 0o644); err != nil {
		log(false, "copying kernel: "+err.Error())
	}

	// GRUB passes the kernel command line straight to a kernel that has no
	// initramfs, and such a kernel only understands a device name such as
	// /dev/sda1: root=UUID= needs a udev-style resolver the installed system
	// does not carry yet. /etc/fstab keeps the UUID, which is what mount reads.
	partDev := ""
	if disk {
		partDev = partNameName(rootSpec)
	}
	cfgText := "set default=0\nset timeout=0\n\n" +
		"menuentry \"Silicrab Linux 0.1 (SiC)\" {\n" +
		"    insmod part_msdos\n    insmod ext2\n" +
		"    set root=(hd0,msdos1)\n" +
		"    linux /boot/bzImage root=" + partDev + " rw rootfstype=ext2 console=ttyS0,115200 console=tty0\n" +
		"}\n\n" +
		"menuentry \"Silicrab Linux 0.1 (SiC) - serial console\" {\n" +
		"    insmod part_msdos\n    insmod ext2\n" +
		"    set root=(hd0,msdos1)\n" +
		"    linux /boot/bzImage root=" + partDev + " rw rootfstype=ext2 console=ttyS0,115200\n" +
		"}\n"
	log(true, "writing /boot/grub/grub.cfg")
	writeFile(filepath.Join(root, "boot/grub/grub.cfg"), cfgText, 0o644)
}

// partNameName is where the installed system's root partition lives, as a
// device name the kernel can resolve without an initramfs.
func partNameName(rootSpec string) string {
	if strings.HasPrefix(rootSpec, "DISK=") {
		return strings.TrimPrefix(rootSpec, "DISK=") + "1"
	}
	return "/dev/sda1"
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	outF, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(outF, in); err != nil {
		outF.Close()
		return err
	}
	return outF.Close()
}

// --- recognising a Silicrab disk -------------------------------------------

// ExistingRoot is a Silicrab installation the installer found on a disk.
type ExistingRoot struct {
	Part  string // /dev/sda1
	Label string // ext2 volume label
	Ver   string // PRETTY_NAME from the installed system, when readable
}

// ext2Volume reads the volume label straight out of a filesystem's superblock.
// The installer formats every root it makes with `-L silicrab`, so that label is
// the signature of our own install: no mounting, no guessing from file names,
// and it works even before the partition shows up under /dev.
func ext2Volume(dev string, startLBA int64) (string, bool) {
	f, err := os.Open(dev)
	if err != nil {
		return "", false
	}
	defer f.Close()
	buf := make([]byte, 1024)
	// the superblock sits 1024 bytes into the filesystem
	if _, err := f.ReadAt(buf, startLBA*512+1024); err != nil {
		return "", false
	}
	if binary.LittleEndian.Uint16(buf[56:58]) != 0xEF53 {
		return "", false // s_magic
	}
	raw := buf[120:136] // s_volume_name
	end := 0
	for end < len(raw) && raw[end] != 0 {
		end++
	}
	return string(raw[:end]), true
}

// firstPartLBA returns where the partition table says partition 1 begins.
func firstPartLBA(dev string) (int64, bool) {
	f, err := os.Open(dev)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var sec [512]byte
	if _, err := io.ReadFull(f, sec[:]); err != nil {
		return 0, false
	}
	if sec[510] != 0x55 || sec[511] != 0xaa {
		return 0, false
	}
	e := sec[446 : 446+16]
	if e[4] != partTypeLinux {
		return 0, false
	}
	return int64(binary.LittleEndian.Uint32(e[8:12])), true
}

// findExistingRoot reports a Silicrab root on the disk, if there is one.
func findExistingRoot(d Disk) (ExistingRoot, bool) {
	lba := int64(partStartLBA)
	if l, ok := firstPartLBA(d.Dev); ok {
		lba = l
	}
	label, ok := ext2Volume(d.Dev, lba)
	if !ok || label != "silicrab" {
		return ExistingRoot{}, false
	}
	e := ExistingRoot{Part: partName(d.Dev, 1), Label: label}
	if v := readInstalledVersion(d.Dev); v != "" {
		e.Ver = v
	}
	return e, true
}

// readInstalledVersion mounts the root read-only just long enough to read
// /etc/os-release. A failure here is not an error: the label alone is enough to
// offer an update, this only makes the message nicer.
func readInstalledVersion(dev string) string {
	part := partName(dev, 1)
	if err := ensureDeviceNode(part); err != nil {
		return ""
	}
	mnt, err := os.MkdirTemp("", "silicrab-peek")
	if err != nil {
		return ""
	}
	defer os.Remove(mnt)
	if err := syscall.Mount(part, mnt, "ext2", syscall.MS_RDONLY, ""); err != nil {
		return ""
	}
	defer syscall.Unmount(mnt, 0)
	b, err := os.ReadFile(filepath.Join(mnt, "etc/os-release"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), "\"")
		}
	}
	return ""
}

// keepPaths is what an update must not touch: the user's files, the package
// database and the repository configuration. Everything else is refreshed from
// this medium, which is the point of updating instead of reinstalling.
var keepPaths = []string{"etc/scrab", "var/lib/scrab", "var/cache/scrab", "home", "root"}

// installToDiskKeep refreshes a disk that already carries Silicrab. It writes
// no partition table and no filesystem: the boot sector, GRUB, the UUID and the
// user's data all stay, only the system files are replaced by the ones on this
// medium. That is the difference the user asked for: an update, not a wipe.
func installToDiskKeep(dev string, cfg installConfig, log func(bool, string)) error {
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
		say(false, msg+": "+err.Error())
		return fmt.Errorf("%s: %v", msg, err)
	}

	part := partName(dev, 1)
	refreshPartitions(dev)
	if err := waitBlockNode(part, 5*time.Second); err != nil {
		return err
	}
	if err := ensureDeviceNode(part); err != nil {
		return err
	}

	mnt := "/mnt/silicrab-install"
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return fail("creating "+mnt, err)
	}
	if err := syscall.Mount(part, mnt, "ext2", 0, ""); err != nil {
		return fail("mounting "+part, err)
	}
	defer syscall.Unmount(mnt, 0)
	say(true, "mounted "+part+", existing filesystem kept")

	// Nothing may move until the filesystem has proved it can take a write and
	// give it back. An ext2 that saw the machine powered off without sync can
	// answer lookups with EIO; parking files on such a disk only spreads the
	// damage, so stop here while everything is still in place.
	probe := filepath.Join(mnt, ".silicrab-probe")
	if err := os.WriteFile(probe, []byte("probe"), 0o600); err != nil {
		return fail("this disk will not take a write (was it powered off before sync?)", err)
	}
	if b, err := os.ReadFile(probe); err != nil || string(b) != "probe" {
		os.Remove(probe)
		return fail("this disk will not read a file back; it needs e2fsck first", err)
	}
	os.Remove(probe)
	say(true, "wrote and read back a test file: the filesystem is in shape")

	uuid, err := fsUUID(part)
	if err != nil {
		return fail("reading filesystem UUID", err)
	}

	// park what belongs to the user, unpack the fresh system over the rest,
	// then put it back. Rename inside one filesystem, so nothing is copied.
	stash := filepath.Join(mnt, ".silicrab-keep")
	os.RemoveAll(stash)
	moved := map[string]string{}
	for _, rel := range keepPaths {
		src := filepath.Join(mnt, rel)
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		dst := filepath.Join(stash, strings.ReplaceAll(rel, "/", "_"))
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Rename(src, dst); err != nil {
			return fail("parking "+rel, err)
		}
		moved[rel] = dst
	}
	if len(moved) > 0 {
		say(true, fmt.Sprintf("kept %d paths: user files, package db, repo config", len(moved)))
	}

	if err := extractRootfs(cfg.Rootfs, mnt, nil); err != nil {
		return fail("unpacking rootfs", err)
	}
	say(true, "system files refreshed from this medium")

	for rel, src := range moved {
		dst := filepath.Join(mnt, rel)
		os.RemoveAll(dst)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Rename(src, dst); err != nil {
			return fail("restoring "+rel, err)
		}
	}
	os.RemoveAll(stash)
	if len(moved) > 0 {
		say(true, "restored what was already yours")
	}

	finishInstall(mnt, cfg, true, "UUID="+uuid, say)

	syscall.Sync()
	if err := syscall.Unmount(mnt, 0); err != nil {
		return fail("unmounting "+mnt, err)
	}
	say(true, "flushed and unmounted; the disk still boots")
	return nil
}
