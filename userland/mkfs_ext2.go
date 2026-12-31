package main

// mkfs.ext2 -- create an empty ext2 file system.
//
// This is deliberately not a file-system *driver*: it only lays down the
// metadata a fresh volume needs (superblock, group descriptors, bitmaps, inode
// tables, a root directory and lost+found).  Writing files afterwards is the
// kernel's job -- mount it and let ext4/ext2 do the allocating.  That keeps the
// code small enough to audit, which matters when the same binary is what
// installs a machine.
//
// Layout produced (block size 4096, first_data_block = 0):
//
//	block 0        superblock at offset 1024
//	block 1..      group descriptor table
//	per group:     block bitmap, inode bitmap, inode table, then data blocks

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	ext2Magic      = 0xEF53
	ext2GoodOld    = 1 // dynamic revision
	ext2StateClean = 1
	ext2ErrContinue = 1
	ext2CreatorLin  = 0
	incompatFiletype = 0x2
	roCompatSparseSuper = 0x1 // sparse_super is a ro_compat bit, not a compat one

	rootIno       = 2
	lostFoundIno  = 11
	firstNonReservedIno = 11
)

type ext2FS struct {
	f        *os.File
	bs       int
	blocks   uint32
	firstData uint32
	bpg      uint32
	ipg      uint32
	inodeSize int
	groups   uint32
	gdtBlocks uint32
	itableBlocks uint32 // per group
	label    string
	// accounting
	freeBlocks uint32
	freeInodes uint32
	usedInodes uint32
	usedDirs   uint32
}

func cmdMkfsExt2(args []string) int {
	var (
		bs    = 4096
		label = ""
		force = false
		quiet = false
		dev   string
	)
	usage := func() int {
		fmt.Fprintln(os.Stderr, "usage: mkfs.ext2 [-b block-size] [-L label] [-q] [-F] device")
		return 1
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-F":
			force = true
		case a == "-q":
			quiet = true
		case a == "-b" || a == "-L":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			if a == "-b" {
				n, err := strconv.Atoi(args[i])
				if err != nil || (n != 1024 && n != 2048 && n != 4096) {
					fmt.Fprintf(os.Stderr, "mkfs.ext2: bad block size %q (1024, 2048 or 4096)\n", args[i])
					return 1
				}
				bs = n
			} else {
				label = args[i]
			}
		case strings.HasPrefix(a, "-b") && len(a) > 2:
			n, err := strconv.Atoi(a[2:])
			if err != nil || (n != 1024 && n != 2048 && n != 4096) {
				return usage()
			}
			bs = n
		case strings.HasPrefix(a, "-L") && len(a) > 2:
			label = a[2:]
		case a == "-h" || a == "--help":
			return usage()
		case strings.HasPrefix(a, "-") && len(a) > 1:
			fmt.Fprintf(os.Stderr, "mkfs.ext2: unknown option %s\n", a)
			return 1
		default:
			if dev != "" {
				return usage()
			}
			dev = a
		}
	}
	if dev == "" {
		return usage()
	}

	fi, err := os.Stat(dev)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkfs.ext2: %s: %v\n", dev, shortErr(err))
		return 1
	}
	var size int64
	if fi.Mode().IsRegular() {
		size = fi.Size()
	} else {
		// block device: seek to the end to learn its size
		f, err := os.Open(dev)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mkfs.ext2: %s: %v\n", dev, shortErr(err))
			return 1
		}
		size, err = f.Seek(0, 2)
		f.Close()
		if err != nil || size <= 0 {
			fmt.Fprintf(os.Stderr, "mkfs.ext2: %s: cannot read the device size\n", dev)
			return 1
		}
	}
	if size < int64(bs)*8 {
		fmt.Fprintf(os.Stderr, "mkfs.ext2: %s: too small (%d bytes)\n", dev, size)
		return 1
	}

	// a file system that already says ext2/ext3/ext4 is not something to
	// scribble over without -F, because that is how people lose a disk
	if existing := probeExt(fi, dev); existing != "" && !force {
		fmt.Fprintf(os.Stderr, "mkfs.ext2: %s already contains an %s file system; use -F to overwrite it\n", dev, existing)
		return 1
	}

	fs := &ext2FS{f: nil, bs: bs, label: label, inodeSize: 128}
	fs.blocks = uint32(size / int64(bs))
	if bs == 1024 {
		fs.firstData = 1
	}
	fs.bpg = uint32(8 * bs)
	fs.ipg = fs.bpg * uint32(bs) / 16384 // one inode per 16 KiB, like mke2fs
	if fs.ipg == 0 {
		fs.ipg = 1
	}
	if fs.ipg > 8192 {
		fs.ipg = 8192
	}
	fs.itableBlocks = uint32((int(fs.ipg)*fs.inodeSize + bs - 1) / bs)
	fs.groups = (fs.blocks - fs.firstData + fs.bpg - 1) / fs.bpg
	if fs.groups == 0 {
		fs.groups = 1
	}
	fs.gdtBlocks = (fs.groups*32 + uint32(bs) - 1) / uint32(bs)

	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkfs.ext2: %s: %v\n", dev, shortErr(err))
		return 1
	}
	defer f.Close()
	fs.f = f

	if err := fs.build(); err != nil {
		fmt.Fprintf(os.Stderr, "mkfs.ext2: %v\n", err)
		return 1
	}
	if !quiet {
		fmt.Printf("%s: %d blocks, %d inodes, block size %d, %d groups, label %q\n",
			dev, fs.blocks, fs.groups*fs.ipg, bs, fs.groups, label)
	}
	return 0
}

// probeExt reports "ext2"/"ext3"/"ext4" when the target already carries a
// superblock.  It reads the same magic every other tool reads.
func probeExt(fi os.FileInfo, dev string) string {
	f, err := os.Open(dev)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 2)
	if _, err := f.ReadAt(buf, 1080); err != nil {
		return ""
	}
	if binary.LittleEndian.Uint16(buf) != ext2Magic {
		return ""
	}
	// the compat/incompat bits tell the three apart well enough for a warning
	feat := make([]byte, 8)
	if _, err := f.ReadAt(feat, 1024+92); err != nil {
		return "ext2"
	}
	compat := binary.LittleEndian.Uint32(feat[0:4])
	incompat := binary.LittleEndian.Uint32(feat[4:8])
	const (
		compatHasJournal   = 0x4
		incompatExtents    = 0x40
		incompat64bit      = 0x80
	)
	switch {
	case incompat&incompat64bit != 0:
		return "ext4"
	case incompat&incompatExtents != 0:
		return "ext4"
	case compat&compatHasJournal != 0:
		return "ext3"
	}
	return "ext2"
}

func (fs *ext2FS) off(block uint32) int64 { return int64(block) * int64(fs.bs) }

func (fs *ext2FS) groupBlocks(g uint32) uint32 {
	start := fs.firstData + g*fs.bpg
	if start >= fs.blocks {
		return 0
	}
	n := fs.blocks - start
	if n > fs.bpg {
		n = fs.bpg
	}
	return n
}

// metaBlocksIn returns how many blocks in group g are metadata (bitmap,
// inode table, and for group 0 the superblock and descriptor table).
// hasSuper reports whether group g carries a (backup) superblock and group
// descriptor table.  ext2 keeps them in group 0 and, with the sparse_super
// feature, in groups 1, 3, 5, 7, 9, 25, 27, 49, ... -- the sparse sequence of
// powers of 3, 5 and 7 plus group 1.
func (fs *ext2FS) hasSuper(g uint32) bool {
	if g <= 1 {
		return true
	}
	for _, base := range []uint32{3, 5, 7} {
		for v := base; v <= g; v *= base {
			if v == g {
				return true
			}
			if v > g/base {
				break
			}
		}
	}
	return false
}

// metaBlocksIn returns how many blocks at the head of a group are metadata.
func (fs *ext2FS) metaBlocksIn(g uint32) uint32 {
	n := 2 + fs.itableBlocks // block bitmap + inode bitmap + inode table
	if fs.hasSuper(g) {
		n += 1 + fs.gdtBlocks
	}
	return n
}

// groupStart is the first block of a group.
func (fs *ext2FS) groupStart(g uint32) uint32 {
	if g == 0 {
		return fs.firstData
	}
	return fs.firstData + g*fs.bpg
}

func (fs *ext2FS) build() error {
	// ---- allocate the data blocks we need before writing any metadata ----
	// root directory: one block; lost+found: one block.  Both come from the
	// free data area of group 0.
	var rootBlock, lfBlock uint32
	// bitmap/itable start right after the group's (backup) superblock + GDT
	metaStart := func(g uint32) uint32 {
		at := fs.groupStart(g)
		if fs.hasSuper(g) {
			at += 1 + fs.gdtBlocks
		}
		return at
	}
	// where a group's free data blocks start
	next := func(g uint32) uint32 { return metaStart(g) + 2 + fs.itableBlocks }
	b := next(0)
	if b >= fs.blocks {
		return fmt.Errorf("no room for a root directory")
	}
	rootBlock = b
	b++
	if b >= fs.blocks {
		return fmt.Errorf("no room for lost+found")
	}
	lfBlock = b
	b++

	// ---- group descriptors ----
	type gd struct {
		bbm, ibm, itable uint32
		freeBlocks       uint16
		freeInodes       uint16
		usedDirs         uint16
	}
	// blocks of group g that are already spoken for: everything up to the free
	// data area, plus group 0's two directory blocks
	usedInGroup := func(g uint32) uint32 {
		used := next(g) - fs.groupStart(g)
		if g == 0 {
			used += 2 // root directory and lost+found
		}
		return used
	}
	descs := make([]gd, fs.groups)
	bbmBlock := make([]uint32, fs.groups)
	ibmBlock := make([]uint32, fs.groups)
	itableBlock := make([]uint32, fs.groups)
	for g := uint32(0); g < fs.groups; g++ {
		c := metaStart(g)
		bbmBlock[g] = c
		ibmBlock[g] = c + 1
		itableBlock[g] = c + 2
		groupBlocks := fs.groupBlocks(g)
		used := usedInGroup(g)
		free := uint32(0)
		if groupBlocks > used {
			free = groupBlocks - used
		}
		descs[g] = gd{
			bbm: bbmBlock[g], ibm: ibmBlock[g], itable: itableBlock[g],
			freeBlocks: uint16(free),
		}
		fs.freeBlocks += free
	}

	// ---- inodes ----
	// 1..10 are reserved (1 is the bad-blocks inode), 11 is lost+found.
	usedInodes := uint32(0)
	for g := uint32(0); g < fs.groups; g++ {
		per := fs.ipg
		if g == 0 {
			per -= firstNonReservedIno - 1 // 1..10 reserved
		}
		descs[g].freeInodes = uint16(per)
		usedInodes += fs.ipg - per
		fs.freeInodes += per
	}
	descs[0].freeInodes-- // lost+found lives in group 0
	fs.freeInodes--
	descs[0].usedDirs = 2 // root + lost+found
	fs.usedDirs = 2
	usedInodes++

	now := uint32(time.Now().Unix())

	// ---- inode table content ----
	inodeTable := make([]byte, 0)

	writeInode := func(ino uint32, mode uint16, size uint32, links uint16, blocks uint32, dataBlock uint32) {
		// inodes are laid out group by group; here every inode we write lives
		// in group 0, so the offset is simply (ino-1)*inodeSize
		off := int(ino-1) * fs.inodeSize
		for len(inodeTable) < off+fs.inodeSize {
			inodeTable = append(inodeTable, 0)
		}
		put16 := func(at int, v uint16) { binary.LittleEndian.PutUint16(inodeTable[off+at:], v) }
		put32 := func(at int, v uint32) { binary.LittleEndian.PutUint32(inodeTable[off+at:], v) }
		put16(0, mode)
		put16(2, 0) // uid
		put32(4, size)
		put32(8, now)   // atime
		put32(12, now)  // ctime
		put32(16, now)  // mtime
		put32(20, 0)    // dtime: zero means "in use"
		put16(24, 0)    // gid
		put16(26, links)
		put32(28, blocks) // in 512-byte units
		put32(32, 0)      // flags
		if dataBlock != 0 {
			put32(40, dataBlock) // i_block[0]
		}
	}
	// bad blocks inode: reserved, never referenced.  Every field stays zero --
	// a link count of 1 here makes e2fsck call the inode invalid, which is how
	// this first showed up.
	writeInode(1, 0, 0, 0, 0, 0)
	dirSize := uint32(fs.bs)
	writeInode(rootIno, 0o040755, dirSize, 3, uint32(fs.bs/512), rootBlock)
	writeInode(lostFoundIno, 0o040755, dirSize, 2, uint32(fs.bs/512), lfBlock)
	for len(inodeTable) < int(fs.ipg)*fs.inodeSize {
		inodeTable = append(inodeTable, 0)
	}

	// ---- directory blocks ----
	mkdir := func(block uint32, self, parent uint32) []byte {
		buf := make([]byte, fs.bs)
		// "." then ".."; the second entry swallows the rest of the block
		binary.LittleEndian.PutUint32(buf[0:], self)
		binary.LittleEndian.PutUint16(buf[4:], 12)
		buf[6] = 1 // name_len
		buf[7] = 2 // file_type: directory
		copy(buf[8:], ".")
		binary.LittleEndian.PutUint32(buf[12:], parent)
		binary.LittleEndian.PutUint16(buf[16:], uint16(fs.bs-12))
		buf[18] = 2
		buf[19] = 2
		copy(buf[20:], "..")
		return buf
	}
	rootDir := mkdir(rootBlock, rootIno, rootIno)
	// add lost+found to the root directory: rewrite ".." smaller and place the
	// new entry after it
	{
		name := "lost+found"
		need := (8 + len(name) + 3) &^ 3
		// "." occupies [0,12); ".." is shrunk to make room
		dotdotLen := 12
		if need+dotdotLen > fs.bs {
			return fmt.Errorf("root directory block too small for lost+found")
		}
		binary.LittleEndian.PutUint16(rootDir[16:], uint16(dotdotLen))
		e := 12 + dotdotLen
		binary.LittleEndian.PutUint32(rootDir[e:], lostFoundIno)
		binary.LittleEndian.PutUint16(rootDir[e+4:], uint16(fs.bs-e))
		rootDir[e+6] = uint8(len(name))
		rootDir[e+7] = 2
		copy(rootDir[e+8:], name)
	}
	lfDir := mkdir(lfBlock, lostFoundIno, rootIno)

	// ---- write everything ----
	if _, err := fs.f.WriteAt(rootDir, fs.off(rootBlock)); err != nil {
		return err
	}
	if _, err := fs.f.WriteAt(lfDir, fs.off(lfBlock)); err != nil {
		return err
	}
	var emptyTable []byte
	for g := uint32(0); g < fs.groups; g++ {
		// every group has an inode table, but only group 0 has inodes worth
		// writing; duplicating group 0's table into the others made inode 8194
		// point at the root directory's block, which e2fsck rightly called a
		// multiply-claimed block
		table := inodeTable
		if g > 0 {
			if emptyTable == nil {
				emptyTable = make([]byte, int(fs.ipg)*fs.inodeSize)
			}
			table = emptyTable
		}
		if _, err := fs.f.WriteAt(table, fs.off(itableBlock[g])); err != nil {
			return err
		}
		// block bitmap: mark metadata (and group 0's two data blocks) used
		bb := make([]byte, fs.bs)
		groupBlocks := fs.groupBlocks(g)
		used := usedInGroup(g)
		for i := uint32(0); i < fs.bpg; i++ {
			if i >= groupBlocks || i < used {
				bb[i/8] |= 1 << (i % 8)
			}
		}
		if _, err := fs.f.WriteAt(bb, fs.off(bbmBlock[g])); err != nil {
			return err
		}
		// inode bitmap
		ib := make([]byte, fs.bs)
		for i := fs.ipg; i < uint32(fs.bs*8); i++ {
			ib[i/8] |= 1 << (i % 8) // padding beyond this group's inodes
		}
		if g == 0 {
			// inodes 1..10 are reserved (1 is the bad-blocks inode)
			for i := uint32(0); i < firstNonReservedIno-1; i++ {
				ib[i/8] |= 1 << (i % 8)
			}
			i := uint32(lostFoundIno - 1)
			ib[i/8] |= 1 << (i % 8)
		}
		if _, err := fs.f.WriteAt(ib, fs.off(ibmBlock[g])); err != nil {
			return err
		}
	}

	// group descriptor table
	gdt := make([]byte, fs.gdtBlocks*uint32(fs.bs))
	for g := uint32(0); g < fs.groups; g++ {
		o := int(g) * 32
		binary.LittleEndian.PutUint32(gdt[o:], descs[g].bbm)
		binary.LittleEndian.PutUint32(gdt[o+4:], descs[g].ibm)
		binary.LittleEndian.PutUint32(gdt[o+8:], descs[g].itable)
		binary.LittleEndian.PutUint16(gdt[o+12:], descs[g].freeBlocks)
		binary.LittleEndian.PutUint16(gdt[o+14:], descs[g].freeInodes)
		binary.LittleEndian.PutUint16(gdt[o+16:], descs[g].usedDirs)
		binary.LittleEndian.PutUint16(gdt[o+18:], 0) // flags
	}
	if _, err := fs.f.WriteAt(gdt, fs.off(fs.firstData+1)); err != nil {
		return err
	}

	// superblock
	sb := make([]byte, 1024)
	p16 := func(at int, v uint16) { binary.LittleEndian.PutUint16(sb[at:], v) }
	p32 := func(at int, v uint32) { binary.LittleEndian.PutUint32(sb[at:], v) }
	fs.usedInodes = usedInodes
	p32(0, fs.groups*fs.ipg)
	p32(4, fs.blocks)
	p32(8, 0)
	p32(12, fs.freeBlocks)
	p32(16, fs.freeInodes)
	p32(20, fs.firstData)
	p32(24, uint32(log2(fs.bs/1024)))
	p32(28, uint32(log2(fs.bs/1024)))
	p32(32, fs.bpg)
	p32(36, fs.bpg)
	p32(40, fs.ipg)
	p32(44, now) // mtime
	p32(48, now) // wtime
	p16(52, 0)
	p16(54, 0xffff)
	p16(56, ext2Magic)
	p16(58, ext2StateClean)
	p16(60, ext2ErrContinue)
	p16(62, ext2GoodOld)
	p32(64, now) // lastcheck
	p32(68, 0)   // checkinterval: never force a check
	p32(72, ext2CreatorLin)
	p32(76, ext2GoodOld)
	p16(80, 0)
	p16(82, 0)
	p32(84, firstNonReservedIno)
	p16(88, uint16(fs.inodeSize))
	p16(90, 0)
	p32(92, 0)                       // compat
	p32(96, incompatFiletype)        // incompat
	p32(100, roCompatSparseSuper)    // ro_compat: backups only in sparse groups
	uuid := make([]byte, 16)
	if _, err := rand.Read(uuid); err != nil {
		return err
	}
	uuid[6] = (uuid[6] & 0x0f) | 0x40
	uuid[8] = (uuid[8] & 0x3f) | 0x80
	copy(sb[104:], uuid)
	copy(sb[120:136], []byte(fs.label))
	p32(264, now) // mkfs time
	if _, err := fs.f.WriteAt(sb, 1024); err != nil {
		return err
	}
	// backups: same superblock and descriptor table at the head of every sparse
	// group, with s_block_group_nr patched so the tools know where they are
	for g := uint32(1); g < fs.groups; g++ {
		if !fs.hasSuper(g) {
			continue
		}
		at := fs.groupStart(g)
		bak := make([]byte, len(sb))
		copy(bak, sb)
		binary.LittleEndian.PutUint16(bak[90:], uint16(g))
		if _, err := fs.f.WriteAt(bak, fs.off(at)); err != nil {
			return err
		}
		if _, err := fs.f.WriteAt(gdt, fs.off(at+1)); err != nil {
			return err
		}
	}
	return fs.f.Sync()
}

func log2(n int) int {
	v := 0
	for n > 1 {
		n >>= 1
		v++
	}
	return v
}
