package main

// elf.go -- just enough ELF parsing to answer "what dynamic loader does this
// program need". That is the difference between "installed" and "runs".

import (
	"encoding/binary"
	"io"
	"os"
	"strings"
)

// elfInterp reads PT_INTERP out of an ELF file: the dynamic loader a program
// needs at exec time ("" for static binaries and non-ELF files).
func elfInterp(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	hdr := make([]byte, 64)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return "", nil
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return "", nil
	}
	var phoff uint64
	var phentsize, phnum uint16
	switch hdr[4] {
	case 1: // ELFCLASS32
		phoff = uint64(binary.LittleEndian.Uint32(hdr[28:]))
		phentsize = binary.LittleEndian.Uint16(hdr[42:])
		phnum = binary.LittleEndian.Uint16(hdr[44:])
	case 2: // ELFCLASS64
		phoff = binary.LittleEndian.Uint64(hdr[32:])
		phentsize = binary.LittleEndian.Uint16(hdr[54:])
		phnum = binary.LittleEndian.Uint16(hdr[56:])
	default:
		return "", nil
	}
	if phentsize == 0 || phnum == 0 || phnum > 512 {
		return "", nil
	}
	tab := make([]byte, int(phentsize)*int(phnum))
	if _, err := f.ReadAt(tab, int64(phoff)); err != nil {
		return "", nil
	}
	for i := 0; i < int(phnum); i++ {
		ph := tab[i*int(phentsize):]
		var typ uint32
		var off, size uint64
		if hdr[4] == 1 {
			typ = binary.LittleEndian.Uint32(ph[0:])
			off = uint64(binary.LittleEndian.Uint32(ph[4:]))
			size = uint64(binary.LittleEndian.Uint32(ph[16:]))
		} else {
			typ = binary.LittleEndian.Uint32(ph[0:])
			off = binary.LittleEndian.Uint64(ph[8:])
			size = binary.LittleEndian.Uint64(ph[32:])
		}
		if typ != 3 || size == 0 || size > 4096 { // PT_INTERP
			continue
		}
		buf := make([]byte, size)
		if _, err := f.ReadAt(buf, int64(off)); err != nil {
			return "", nil
		}
		return strings.TrimRight(string(buf), "\x00"), nil
	}
	return "", nil
}

// elfSoname reads DT_SONAME out of an ELF shared object: the name a binary
// records when it needs the library. This is what ldconfig keys its links on,
// and name parsing cannot replace it -- libbz2.so.1.0.4 carries SONAME
// "libbz2.so.1.0", not "libbz2.so.1".
func elfSoname(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	hdr := make([]byte, 64)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return ""
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return ""
	}
	class := hdr[4]
	var phoff uint64
	var phentsize, phnum uint16
	switch class {
	case 1:
		phoff = uint64(binary.LittleEndian.Uint32(hdr[28:]))
		phentsize = binary.LittleEndian.Uint16(hdr[42:])
		phnum = binary.LittleEndian.Uint16(hdr[44:])
	case 2:
		phoff = binary.LittleEndian.Uint64(hdr[32:])
		phentsize = binary.LittleEndian.Uint16(hdr[54:])
		phnum = binary.LittleEndian.Uint16(hdr[56:])
	default:
		return ""
	}
	if phentsize == 0 || phnum == 0 || phnum > 512 {
		return ""
	}
	tab := make([]byte, int(phentsize)*int(phnum))
	if _, err := f.ReadAt(tab, int64(phoff)); err != nil {
		return ""
	}
	type load struct{ vaddr, off, filesz uint64 }
	var loads []load
	var dynOff, dynSize uint64
	for i := 0; i < int(phnum); i++ {
		ph := tab[i*int(phentsize):]
		typ := binary.LittleEndian.Uint32(ph[0:])
		var off, vaddr, filesz uint64
		if class == 1 {
			off = uint64(binary.LittleEndian.Uint32(ph[4:]))
			vaddr = uint64(binary.LittleEndian.Uint32(ph[8:]))
			filesz = uint64(binary.LittleEndian.Uint32(ph[16:]))
		} else {
			off = binary.LittleEndian.Uint64(ph[8:])
			vaddr = binary.LittleEndian.Uint64(ph[16:])
			filesz = binary.LittleEndian.Uint64(ph[32:])
		}
		switch typ {
		case 1: // PT_LOAD
			loads = append(loads, load{vaddr, off, filesz})
		case 2: // PT_DYNAMIC
			dynOff, dynSize = off, filesz
		}
	}
	if dynOff == 0 || dynSize == 0 || dynSize > 1<<20 {
		return ""
	}
	raw := make([]byte, dynSize)
	if _, err := f.ReadAt(raw, int64(dynOff)); err != nil {
		return ""
	}
	var strtab uint64
	var sonameOff uint64
	found := false
	for i := 0; i+2*8 <= len(raw); i += 2 * 8 {
		tag := binary.LittleEndian.Uint64(raw[i:])
		val := binary.LittleEndian.Uint64(raw[i+8:])
		switch tag {
		case 5: // DT_STRTAB
			strtab = val
		case 14: // DT_SONAME
			sonameOff = val
			found = true
		case 0: // DT_NULL
			i = len(raw)
		}
		if tag == 0 {
			break
		}
	}
	if !found || strtab == 0 {
		return ""
	}
	var fileOff uint64
	ok := false
	for _, l := range loads {
		if strtab >= l.vaddr && strtab < l.vaddr+l.filesz {
			fileOff = strtab - l.vaddr + l.off
			ok = true
			break
		}
	}
	if !ok {
		return ""
	}
	name := make([]byte, 256)
	n, _ := f.ReadAt(name, int64(fileOff+sonameOff))
	if n <= 0 {
		return ""
	}
	s := string(name[:n])
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
