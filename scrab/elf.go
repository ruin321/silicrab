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
