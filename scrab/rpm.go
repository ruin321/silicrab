package main

// rpm.go -- import .rpm packages without rpm(8).
//
// An RPM is three things in a row: a 96-byte lead, a signature header, and the
// main header, followed by a cpio payload that is usually gzip/xz/zstd
// compressed. Both headers use the same layout:
//
//	magic 8e ad e8 01 | 4 reserved | nindex u32 | hsize u32
//	nindex * 16 bytes of (tag, type, offset, count)
//	hsize bytes of data
//
// so a single tag reader covers both. The payload is cpio "newc", which is easy
// to walk: 110 ASCII bytes of header, the name, the data, 4-byte aligned.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	rpmTagName         = 1000
	rpmTagVersion      = 1001
	rpmTagRelease      = 1002
	rpmTagEpoch        = 1003
	rpmTagSummary      = 1004
	rpmTagDescription  = 1005
	rpmTagLicense      = 1014
	rpmTagGroup        = 1016
	rpmTagURL          = 1020
	rpmTagArch         = 1022
	rpmTagRequireName  = 1049
	rpmTagRequireVer   = 1050
	rpmTagRequireFlag  = 1048
	rpmTagConflictName = 1054
	rpmTagConflictVer  = 1055
	rpmTagConflictFlag = 1053
	rpmTagPreIn        = 1023
	rpmTagPostIn       = 1024
	rpmTagPreUn        = 1025
	rpmTagPostUn       = 1026
	rpmTagPreInProg    = 1085
	rpmTagPostInProg   = 1086
	rpmTagPreUnProg    = 1087
	rpmTagPostUnProg   = 1088
	rpmTagPretrans     = 1151
	rpmTagPosttrans    = 1152
	rpmTagPayloadComp  = 1125
	rpmTagPayloadFlags = 1126
	rpmTagProvideName  = 1047
	rpmTagProvideVer   = 1113
	rpmTagProvideFlag  = 1112
)

type rpmHeader struct {
	index []rpmIndexEntry
	data  []byte
}

type rpmIndexEntry struct {
	tag, typ, offset, count uint32
}

// rpmReadHeader parses one header starting at off, returning it and the offset
// just past its data (before 8-byte padding).
func rpmReadHeader(f *os.File, off int64, size int64) (*rpmHeader, int64, error) {
	head := make([]byte, 16)
	if _, err := f.ReadAt(head, off); err != nil {
		return nil, 0, err
	}
	if !bytes.Equal(head[:4], []byte{0x8e, 0xad, 0xe8, 0x01}) {
		return nil, 0, fmt.Errorf("not an rpm header at offset %d", off)
	}
	nindex := int64(binary.BigEndian.Uint32(head[8:12]))
	hsize := int64(binary.BigEndian.Uint32(head[12:16]))
	idxBlob := make([]byte, nindex*16)
	if _, err := f.ReadAt(idxBlob, off+16); err != nil {
		return nil, 0, err
	}
	dataOff := off + 16 + nindex*16
	data := make([]byte, hsize)
	if _, err := f.ReadAt(data, dataOff); err != nil {
		return nil, 0, err
	}
	h := &rpmHeader{data: data}
	for i := int64(0); i < nindex; i++ {
		e := idxBlob[i*16 : i*16+16]
		h.index = append(h.index, rpmIndexEntry{
			tag:    binary.BigEndian.Uint32(e[0:4]),
			typ:    binary.BigEndian.Uint32(e[4:8]),
			offset: binary.BigEndian.Uint32(e[8:12]),
			count:  binary.BigEndian.Uint32(e[12:16]),
		})
	}
	return h, dataOff + hsize, nil
}

func (h *rpmHeader) entry(tag uint32) (rpmIndexEntry, bool) {
	for _, e := range h.index {
		if e.tag == tag {
			return e, true
		}
	}
	return rpmIndexEntry{}, false
}

// str returns a string tag.
func (h *rpmHeader) str(tag uint32) string {
	e, ok := h.entry(tag)
	if !ok || int(e.offset) >= len(h.data) {
		return ""
	}
	rest := h.data[e.offset:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		end = len(rest)
	}
	return string(rest[:end])
}

// strs returns a string-array tag.
func (h *rpmHeader) strs(tag uint32) []string {
	e, ok := h.entry(tag)
	if !ok || e.typ != 8 {
		return nil
	}
	rest := h.data[e.offset:]
	var out []string
	for i := uint32(0); i < e.count && len(rest) > 0; i++ {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			break
		}
		out = append(out, string(rest[:end]))
		rest = rest[end+1:]
	}
	return out
}

func (h *rpmHeader) num(tag uint32) int64 {
	e, ok := h.entry(tag)
	if !ok || int(e.offset)+4 > len(h.data) {
		return 0
	}
	return int64(binary.BigEndian.Uint32(h.data[e.offset:]))
}

// rpmImport converts an .rpm into a .scb.
func rpmImport(cfg *Config, pkg *Package, path string) (*Package, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}
	lead := make([]byte, 96)
	if _, err := io.ReadFull(f, lead); err != nil {
		return nil, "", fmt.Errorf("%s: truncated rpm lead", filepath.Base(path))
	}
	if !bytes.Equal(lead[:4], []byte{0xed, 0xab, 0xee, 0xdb}) {
		return nil, "", fmt.Errorf("%s: not an rpm (bad lead magic)", filepath.Base(path))
	}
	// signature header, then pad to 8 bytes
	_, sigEnd, err := rpmReadHeader(f, 96, st.Size())
	if err != nil {
		return nil, "", fmt.Errorf("%s: signature: %w", filepath.Base(path), err)
	}
	// the signature header is padded to 8 bytes; the main header follows
	mainOff := sigEnd
	if pad := (8 - mainOff%8) % 8; pad != 0 {
		mainOff += pad
	}
	hdr, hdrEnd, err := rpmReadHeader(f, mainOff, st.Size())
	if err != nil {
		return nil, "", fmt.Errorf("%s: header: %w", filepath.Base(path), err)
	}
	// no padding after the main header: the payload starts immediately
	meta := *pkg
	if n := hdr.str(rpmTagName); n != "" {
		meta.Name = n
	}
	ver := hdr.str(rpmTagVersion)
	rel := hdr.str(rpmTagRelease)
	epoch := hdr.num(rpmTagEpoch)
	vstr := ver
	if rel != "" {
		vstr = ver + "-" + rel
	}
	if epoch > 0 {
		vstr = fmt.Sprintf("%d:%s", epoch, vstr)
	}
	if ver != "" {
		setVersion(&meta, vstr)
	}
	meta.Description = firstNonEmpty(hdr.str(rpmTagSummary), hdr.str(rpmTagDescription))
	meta.URL = hdr.str(rpmTagURL)
	if l := hdr.str(rpmTagLicense); l != "" {
		meta.Licenses = []string{l}
	}
	if g := hdr.str(rpmTagGroup); g != "" {
		meta.Groups = []string{g}
	}
	meta.Arch = hdr.str(rpmTagArch)
	meta.Format = "rpm"
	meta.Depends = rpmDeps(hdr, rpmTagRequireName, rpmTagRequireVer, rpmTagRequireFlag)
	if pre := rpmPreDeps(hdr, rpmTagRequireName, rpmTagRequireVer, rpmTagRequireFlag); len(pre) > 0 {
		meta.PreDepends = pre
		// Pre-Depends go first: they decide unpack order.
		meta.Depends = append(append([]string{}, pre...), meta.Depends...)
	}
	meta.Conflicts = rpmDeps(hdr, rpmTagConflictName, rpmTagConflictVer, rpmTagConflictFlag)

	// payload
	work := filepath.Join(cfg.BuildDir(), "imp-"+meta.Name)
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0755); err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(work)
	pkgdir := filepath.Join(work, "pkg")
	if err := os.MkdirAll(pkgdir, 0755); err != nil {
		return nil, "", err
	}

	if _, err := f.Seek(hdrEnd, io.SeekStart); err != nil {
		return nil, "", err
	}
	comp := hdr.str(rpmTagPayloadComp)
	if comp == "" {
		comp = "gzip"
	}
	payload, err := rpmPayloadReader(f, comp)
	if err != nil {
		return nil, "", err
	}
	if err := extractCpio(payload, pkgdir); err != nil {
		payload.Close()
		return nil, "", fmt.Errorf("%s: payload: %w", filepath.Base(path), err)
	}
	payload.Close()

	// scriptlets: same policy as deb -- translate the common patterns, keep the
	// originals stored but not run, record it in the metadata
	set := newScriptSet()
	skipped := 0
	for _, sc := range []struct {
		tag   uint32
		prog  uint32
		name  string
		stage string
	}{
		{rpmTagPreIn, rpmTagPreInProg, "rpm-pre.sh", "pre_install"},
		{rpmTagPostIn, rpmTagPostInProg, "rpm-post.sh", "post_install"},
		{rpmTagPreUn, rpmTagPreUnProg, "rpm-preun.sh", "pre_remove"},
		{rpmTagPostUn, rpmTagPostUnProg, "rpm-postun.sh", "post_remove"},
		{rpmTagPretrans, 0, "rpm-pretrans.sh", "pre_install"},
		{rpmTagPosttrans, 0, "rpm-posttrans.sh", "post_install"},
	} {
		body := hdr.str(sc.tag)
		if strings.TrimSpace(body) == "" {
			continue
		}
		// %post -p /usr/bin/lua is a Lua scriptlet, not shell. We do not embed a
		// Lua interpreter, so only /bin/sh (or nothing, the default) is executable.
		if sc.prog != 0 {
			switch prog := hdr.str(sc.prog); prog {
			case "", "/bin/sh", "/bin/bash", "sh", "bash":
			default:
				skipped++
				warn("%s: %s uses interpreter %s, not shell -- kept in metadata but not executed",
					meta.Name, sc.name, prog)
				continue
			}
		}
		set.add(sc.name, sc.stage, body)
	}

	hooks, alts, report := translateScriptlets(meta.Name, set)
	if skipped > 0 {
		report = append(report, fmt.Sprintf("%d non-shell rpm scriptlet(s) not executed (Lua/other interpreter)", skipped))
	}
	scripts := map[string]string{}
	for n, b := range set.originals {
		scripts[n] = b
	}
	for k, v := range hooks {
		scripts[k+".sh"] = v
	}
	meta.ScriptPolicy = provenance(hooks, len(set.originals))
	meta.Adapter = "rpm"
	if meta.Origin == "" {
		meta.Origin = "local:" + path
	}
	for _, a := range alts {
		if a.Prio >= 0 {
			meta.Alternatives = append(meta.Alternatives,
				fmt.Sprintf("%d\t%s\t%s\t%s", a.Prio, a.Link, a.Path, a.Name))
		}
	}
	meta.RawDepends = append(meta.RawDepends, "requires: "+strings.Join(meta.Depends, ", "))
	if len(report) > 0 {
		meta.Notes = strings.Join(report, "; ")
	}
	meta.Provides = append(meta.Provides, rpmDeps(hdr, rpmTagProvideName, rpmTagProvideVer, rpmTagProvideFlag)...)

	out, err := packStage(cfg, &meta, pkgdir, scripts)
	if err != nil {
		return nil, "", err
	}
	return &meta, out, nil
}

func rpmPayloadReader(f *os.File, comp string) (io.ReadCloser, error) {
	switch comp {
	case "gzip":
		return pipeCmd(f, "gzip", "-dc")
	case "xz", "lzma":
		return pipeCmd(f, "xz", "-dc")
	case "zstd":
		return pipeCmd(f, "zstd", "-dc")
	case "bzip2":
		return pipeCmd(f, "bzip2", "-dc")
	case "none", "":
		return io.NopCloser(f), nil
	}
	return nil, fmt.Errorf("unsupported rpm payload compression %q", comp)
}

// rpmDeps turns the three parallel arrays (name, version, sense flags) into
// scrab dependency strings, dropping soname requirements.
// rpmDeps returns normal dependencies; rpmPreDeps returns the Requires(pre) /
// PreReq subset (RPMSENSE_PREREQ), which must be installed before unpacking just
// like deb's Pre-Depends.
func rpmDeps(h *rpmHeader, nameTag, verTag, flagTag uint32) []string {
	d, _ := rpmDepsSplit(h, nameTag, verTag, flagTag, false)
	return d
}

func rpmPreDeps(h *rpmHeader, nameTag, verTag, flagTag uint32) []string {
	_, pre := rpmDepsSplit(h, nameTag, verTag, flagTag, true)
	return pre
}

func rpmDepsSplit(h *rpmHeader, nameTag, verTag, flagTag uint32, wantPre bool) ([]string, []string) {
	names := h.strs(nameTag)
	vers := h.strs(verTag)
	var out, pre []string
	dropped := 0
	for i, n := range names {
		if strings.HasPrefix(n, "rpmlib(") || strings.HasPrefix(n, "/") || strings.Contains(n, ".so") || strings.Contains(n, "(") {
			dropped++
			continue
		}
		var f uint32
		if e, ok := h.entry(flagTag); ok && int(e.offset)+4*i+4 <= len(h.data) {
			f = binary.BigEndian.Uint32(h.data[e.offset+uint32(i)*4:])
		}
		v := ""
		if i < len(vers) {
			v = vers[i]
		}
		var spec string
		switch {
		case f&2 != 0 && v != "": // LESS
			spec = n + "<" + v
		case f&4 != 0 && v != "": // GREATER
			spec = n + ">" + v
		case f&8 != 0 && v != "": // EQUAL
			spec = n + "=" + v
		default:
			spec = n
		}
		out = append(out, spec)
		if wantPre && f&0x40 != 0 { // RPMSENSE_PREREQ
			pre = append(pre, spec)
		}
	}
	if dropped > 0 {
		warn("dropped %d soname/rpmlib requirement(s) from rpm metadata", dropped)
	}
	return out, pre
}

// extractCpio unpacks a cpio "newc"/"crc" stream into pkgdir.
func extractCpio(r io.Reader, pkgdir string) error {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		hdr := make([]byte, 110)
		if _, err := io.ReadFull(br, hdr); err != nil {
			return err
		}
		magic := string(hdr[:6])
		if magic != "070701" && magic != "070702" {
			return fmt.Errorf("bad cpio magic %q", magic)
		}
		field := func(i int) int64 {
			v, _ := strconv.ParseInt(strings.TrimSpace(string(hdr[6+i*8:6+(i+1)*8])), 16, 64)
			return v
		}
		mode := field(1)
		filesize := field(6)
		namesize := field(11)
		nameBuf := make([]byte, namesize)
		if _, err := io.ReadFull(br, nameBuf); err != nil {
			return err
		}
		name := strings.TrimRight(string(nameBuf), "\x00")
		// name is padded so that the data starts 4-byte aligned
		if pad := (4 - (110+namesize)%4) % 4; pad != 0 {
			io.CopyN(io.Discard, br, int64(pad))
		}
		if name == "TRAILER!!!" {
			return nil
		}
		clean := filepath.Clean(strings.TrimPrefix(name, "./"))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			io.CopyN(io.Discard, br, filesize)
			io.CopyN(io.Discard, br, int64((4-filesize%4)%4))
			continue
		}
		dst := filepath.Join(pkgdir, clean)
		switch mode & 0o170000 {
		case 0o040000: // directory
			os.MkdirAll(dst, 0755)
			io.CopyN(io.Discard, br, filesize)
		case 0o120000: // symlink: data is the target
			target := make([]byte, filesize)
			if _, err := io.ReadFull(br, target); err != nil {
				return err
			}
			os.MkdirAll(filepath.Dir(dst), 0755)
			os.Remove(dst)
			os.Symlink(string(target), dst)
		case 0o100000: // regular file
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(mode&07777))
			if err != nil {
				return err
			}
			if _, err := io.CopyN(out, br, filesize); err != nil {
				out.Close()
				return err
			}
			out.Close()
			os.Chmod(dst, os.FileMode(mode&07777))
		default: // device nodes, fifos
			io.CopyN(io.Discard, br, filesize)
		}
		if pad := (4 - filesize%4) % 4; pad != 0 {
			io.CopyN(io.Discard, br, pad)
		}
	}
}
