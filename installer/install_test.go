package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestMakePartEntry(t *testing.T) {
	e := makePartEntry(partEntry{bootable: 0x80, typ: partTypeLinux, startLBA: 2048, sectors: 1000})
	if e[0] != 0x80 {
		t.Errorf("bootable byte = %#x, want 0x80", e[0])
	}
	if e[4] != 0x83 {
		t.Errorf("type = %#x, want 0x83", e[4])
	}
	if got := binary.LittleEndian.Uint32(e[8:12]); got != 2048 {
		t.Errorf("start LBA = %d, want 2048", got)
	}
	if got := binary.LittleEndian.Uint32(e[12:16]); got != 1000 {
		t.Errorf("sector count = %d, want 1000", got)
	}
}

// A disk that grub's boot.img can be dropped into: 440 bytes of code, a disk
// signature, one partition entry, and the 0x55aa signature the BIOS looks for.
func TestWriteMBR(t *testing.T) {
	dir := t.TempDir()
	dev := filepath.Join(dir, "disk.img")
	f, err := os.Create(dev)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()

	boot := bytes.Repeat([]byte{0xcc}, 512)
	if err := writeMBR(dev, boot, []partEntry{{bootable: 0x80, typ: partTypeLinux, startLBA: 2048, sectors: 1000}}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(dev)
	if err != nil {
		t.Fatal(err)
	}
	if raw[510] != 0x55 || raw[511] != 0xaa {
		t.Errorf("boot signature = %#x %#x, want 0x55 0xaa", raw[510], raw[511])
	}
	// the first 440 bytes must be the boot code, untouched
	if !bytes.Equal(raw[:440], bytes.Repeat([]byte{0xcc}, 440)) {
		t.Error("boot code was modified")
	}
	// 440..446 holds the disk signature; the partition table starts at 446
	if binary.LittleEndian.Uint32(raw[440:444]) == 0 {
		t.Error("disk signature left at zero")
	}
	if raw[446] != 0x80 || raw[450] != partTypeLinux {
		t.Errorf("partition entry = bootable %#x type %#x", raw[446], raw[450])
	}
	if got := binary.LittleEndian.Uint32(raw[454:458]); got != 2048 {
		t.Errorf("partition start = %d, want 2048", got)
	}
}

func TestReadMBR(t *testing.T) {
	dir := t.TempDir()
	dev := filepath.Join(dir, "disk.img")
	if err := os.WriteFile(dev, make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if has, _ := readMBR(dev); has {
		t.Error("a blank disk reported a partition table")
	}
	if err := writeMBR(dev, nil, []partEntry{{typ: partTypeLinux, startLBA: 2048, sectors: 100}}); err != nil {
		t.Fatal(err)
	}
	has, detail := readMBR(dev)
	if !has {
		t.Fatal("partition table not recognised after writing one")
	}
	if !bytes.Contains([]byte(detail), []byte("type=0x83")) {
		t.Errorf("detail = %q, want the partition type", detail)
	}
}

func TestExtractRootfsRejectsEscape(t *testing.T) {
	// a tarball with ".." in it must not write outside the target
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := cleanTarget(root, "../evil"); got != filepath.Join(root, "evil") {
		t.Errorf("cleanTarget(root, ../evil) = %q, want the name flattened into root", got)
	}
	if got := cleanTarget(root, "../../../../etc/passwd"); got != filepath.Join(root, "etc/passwd") {
		t.Errorf("cleanTarget climb = %q, want it flattened", got)
	}
	if got := cleanTarget(root, "/etc/passwd"); got != filepath.Join(root, "etc/passwd") {
		t.Errorf("cleanTarget(root, /etc/passwd) = %q", got)
	}
	if got := cleanTarget(root, "etc/hostname"); got != filepath.Join(root, "etc/hostname") {
		t.Errorf("cleanTarget(root, etc/hostname) = %q", got)
	}
}
