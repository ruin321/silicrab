package main

// deb.go -- eat Debian/Ubuntu archives.
//
// Silicrab Linux has no server of its own yet, so `scrab` can be pointed at a
// stock Debian/Ubuntu mirror and treat it as a repository:
//
//	scrab repo add ubuntu https://mirrors.aliyun.com/ubuntu \
//	    --type deb --suite jammy --component main \
//	    --keyring /usr/share/keyrings/ubuntu-archive-keyring.gpg
//	scrab sync
//	scrab search hello
//	scrab install hello
//
// A .deb is not installed directly. It is first converted into a normal .scb
// (payload + generated scrab.toml + manifest.tsv) and then goes through the one
// install path every other package uses, so the local database, `scrab check`,
// upgrades with stale-file removal and hook replay all keep working unchanged.
//
// What is deliberately NOT done: dpkg's maintainer scripts are not executed.
// They assume a chroot and dpkg semantics; running them under an alternate
// --root would corrupt the host. They are stored next to the package as
// debian-{preinst,postinst,prerm,postrm}.sh for inspection.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ---- Debian version ordering ----

// debOrder ranks a byte the way dpkg does: '~' sorts before everything
// (including the end of the string), letters before non-letters.
func debOrder(c byte) int {
	switch {
	case c == 0:
		return 0
	case c == '~':
		return -1
	case isAlpha(c):
		return int(c)
	default:
		return int(c) + 256
	}
}

func debVerrevcmp(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		firstDiff := 0
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			var ac, bc int
			if i < len(a) {
				ac = debOrder(a[i])
			}
			if j < len(b) {
				bc = debOrder(b[j])
			}
			if ac != bc {
				return ac - bc
			}
			i++
			j++
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		for i < len(a) && isDigit(a[i]) && j < len(b) && isDigit(b[j]) {
			if firstDiff == 0 {
				firstDiff = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if i < len(a) && isDigit(a[i]) {
			return 1
		}
		if j < len(b) && isDigit(b[j]) {
			return -1
		}
		if firstDiff != 0 {
			return firstDiff
		}
	}
	return 0
}

func splitDebEpoch(s string) (int64, string) {
	if i := strings.IndexByte(s, ':'); i > 0 {
		if e, err := strconv.ParseInt(s[:i], 10, 64); err == nil {
			return e, s[i+1:]
		}
	}
	return 0, s
}

func splitDebRev(s string) (upstream, revision string) {
	if i := strings.LastIndexByte(s, '-'); i > 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// debVercmp orders two full Debian version strings, epoch included.
func debVercmp(a, b string) int {
	ea, sa := splitDebEpoch(a)
	eb, sb := splitDebEpoch(b)
	if ea != eb {
		if ea < eb {
			return -1
		}
		return 1
	}
	ua, ra := splitDebRev(sa)
	ub, rb := splitDebRev(sb)
	if c := debVerrevcmp(ua, ub); c != 0 {
		return sign(c)
	}
	return sign(debVerrevcmp(ra, rb))
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// ---- ar archive (a .deb is `ar` with three members) ----

type arMember struct {
	Name string
	Off  int64
	Size int64
}

func readArMembers(path string) ([]arMember, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	magic := make([]byte, 8)
	if _, err := io.ReadFull(f, magic); err != nil {
		return nil, fmt.Errorf("%s: not a .deb (short file)", filepath.Base(path))
	}
	if string(magic) != "!<arch>\n" {
		return nil, fmt.Errorf("%s: not an ar archive", filepath.Base(path))
	}
	var out []arMember
	off := int64(8)
	for {
		hdr := make([]byte, 60)
		if _, err := io.ReadFull(f, hdr); err != nil {
			break // end of archive
		}
		if string(hdr[58:60]) != "`\n" {
			return nil, fmt.Errorf("%s: corrupt ar header at offset %d", filepath.Base(path), off)
		}
		name := strings.TrimRight(string(hdr[0:16]), " ")
		name = strings.TrimSuffix(name, "/")
		size, err := strconv.ParseInt(strings.TrimSpace(string(hdr[48:58])), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: bad ar size field", filepath.Base(path))
		}
		dataOff := off + 60
		out = append(out, arMember{Name: name, Off: dataOff, Size: size})
		off = dataOff + size
		if size%2 == 1 {
			off++ // members are padded to an even offset
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: empty ar archive", filepath.Base(path))
	}
	return out, nil
}

// memberReader returns the decompressed stream of one ar member.
func memberReader(path string, m arMember) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(m.Off, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	raw := io.LimitReader(f, m.Size)
	rc, err := decompressStream(m.Name, raw)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &closeBoth{rc: rc, f: f}, nil
}

type closeBoth struct {
	rc io.ReadCloser
	f  *os.File
}

func (c *closeBoth) Read(p []byte) (int, error) { return c.rc.Read(p) }
func (c *closeBoth) Close() error {
	c.rc.Close()
	return c.f.Close()
}

// pipeCmd runs an external decompressor, streaming r through it.
func pipeCmd(r io.Reader, name string, args ...string) (io.ReadCloser, error) {
	cmd := exec.Command(name, args...)
	pr, pw := io.Pipe()
	cmd.Stdin = r
	cmd.Stdout = pw
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	go func() {
		err := cmd.Wait()
		if err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			pw.CloseWithError(fmt.Errorf("%s: %s", name, msg))
			return
		}
		pw.Close()
	}()
	return pr, nil
}

func decompressStream(name string, r io.Reader) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(name, ".gz"):
		return gzip.NewReader(r)
	case strings.HasSuffix(name, ".xz"):
		// our own userland has no xz applet, so decode in-process when the
		// external tool is missing (scrab stays self-contained)
		if _, err := exec.LookPath("xz"); err == nil {
			return pipeCmd(r, "xz", "-dc")
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return io.NopCloser(xr), nil
	case strings.HasSuffix(name, ".zst"):
		// jammy-era .deb members are control.tar.zst / data.tar.zst, so this
		// one has to work without a zstd helper too
		if _, err := exec.LookPath("zstd"); err == nil {
			return pipeCmd(r, "zstd", "-dc")
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		zr, err := zstd.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return io.NopCloser(zr.IOReadCloser()), nil
	case strings.HasSuffix(name, ".bz2"):
		if _, err := exec.LookPath("bzip2"); err != nil {
			return nil, fmt.Errorf("%s: bzip2 is not available in this rootfs", name)
		}
		return pipeCmd(r, "bzip2", "-dc")
	case strings.HasSuffix(name, ".tar"):
		return io.NopCloser(r), nil
	}
	return nil, fmt.Errorf("%s: unsupported compression (need .xz, .gz, .zst or .bz2)", name)
}

// ---- control file ----

func parseControlFile(r io.Reader) (map[string]string, error) {
	fields := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	last := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last != "" {
				fields[last] += "\n" + strings.TrimSpace(line)
			}
			continue
		}
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:i]))
		val := strings.TrimSpace(line[i+1:])
		fields[key] = val
		last = key
	}
	return fields, sc.Err()
}

// ---- unpacking data.tar into a staging root ----

func extractDataTar(r io.Reader, pkgdir string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		name = strings.TrimPrefix(name, "/")
		if name == "" || name == "." {
			continue
		}
		clean := filepath.Clean(name)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("data.tar: refusing path traversal %q", h.Name)
		}
		dst := filepath.Join(pkgdir, clean)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(h.Mode)&07777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
			os.Chmod(dst, os.FileMode(h.Mode)&07777)
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			os.Remove(dst)
			if err := os.Symlink(h.Linkname, dst); err != nil {
				return err
			}
		case tar.TypeLink:
			// hard link: materialise as a copy, dpkg mostly uses symlinks anyway
			src := filepath.Join(pkgdir, strings.TrimPrefix(strings.TrimPrefix(h.Linkname, "./"), "/"))
			data, err := os.ReadFile(src)
			if err != nil {
				warn("%s: hard link target %s missing, skipping", h.Name, h.Linkname)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(dst, data, os.FileMode(h.Mode)&07777); err != nil {
				return err
			}
		default:
			// char/block devices, fifos: not meaningful inside an install root
		}
	}
}

// ---- .deb -> .scb ----

// archMatches decides whether a package's architecture can run here. Debian
// spells x86_64 "amd64", so both spellings are accepted for the host arch.
func archMatches(pkgArch, sysArch string) bool {
	switch pkgArch {
	case "", "any", "all":
		return true
	}
	return pkgArch == sysArch || pkgArch == debArchOf(sysArch)
}

func debArchOf(arch string) string {
	switch arch {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "armv7h", "armhf", "armv7l":
		return "armhf"
	case "i686", "i386", "i586":
		return "i386"
	}
	return arch
}

// debToSCB converts one .deb into a .scb in the package cache and returns its path.
func debToSCB(cfg *Config, pkg *Package, debPath string) (string, error) {
	members, err := readArMembers(debPath)
	if err != nil {
		return "", err
	}
	var ctrl, data *arMember
	for i := range members {
		switch {
		case strings.HasPrefix(members[i].Name, "control.tar"):
			ctrl = &members[i]
		case strings.HasPrefix(members[i].Name, "data.tar"):
			data = &members[i]
		}
	}
	if ctrl == nil || data == nil {
		return "", fmt.Errorf("%s: missing control.tar or data.tar member", filepath.Base(debPath))
	}

	work := filepath.Join(cfg.BuildDir(), "deb-"+pkg.Name)
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0755); err != nil {
		return "", err
	}
	defer os.RemoveAll(work)

	// 1. control archive: fields, conffiles, maintainer scripts
	fields := map[string]string{}
	conffiles := []string{}
	set := newScriptSet()
	cr, err := memberReader(debPath, *ctrl)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(cr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			cr.Close()
			return "", err
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch {
		case name == "control":
			f, perr := parseControlFile(tr)
			if perr != nil {
				cr.Close()
				return "", perr
			}
			fields = f
		case name == "conffiles":
			sc := bufio.NewScanner(tr)
			for sc.Scan() {
				if line := strings.TrimSpace(sc.Text()); line != "" {
					conffiles = append(conffiles, line)
				}
			}
		case name == "preinst", name == "postinst", name == "prerm", name == "postrm":
			body, _ := io.ReadAll(tr)
			set.add("debian-"+name+".sh", foreignStages["debian-"+name+".sh"], string(body))
		}
	}
	cr.Close()

	// 2. payload
	pkgdir := filepath.Join(work, "pkg")
	if err := os.MkdirAll(pkgdir, 0755); err != nil {
		return "", err
	}
	dr, err := memberReader(debPath, *data)
	if err != nil {
		return "", err
	}
	err = extractDataTar(dr, pkgdir)
	dr.Close()
	if err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Base(debPath), err)
	}

	// 3. metadata, reusing whatever the Packages index said and filling gaps
	//    from the package's own control file
	meta := *pkg
	meta.Format = "deb"
	// the control file is authoritative for the version; the file name is a guess.
	// A Debian version keeps its revision inside the version string (2.10-2ubuntu4),
	// which is also how the Packages index stores it -- do not split it.
	if v := strings.TrimSpace(fields["version"]); v != "" {
		epoch, ver := splitDebEpoch(v)
		meta.Version, meta.Epoch, meta.Release = ver, epoch, 0
	}
	for k, v := range map[string]*string{
		"description": &meta.Description,
		"homepage":    &meta.URL,
	} {
		if *v == "" && fields[k] != "" {
			*v = fields[k]
		}
	}
	if s := fields["section"]; s != "" && len(meta.Groups) == 0 {
		meta.Groups = []string{s}
	}
	if d := fields["depends"]; d != "" && len(meta.Depends) == 0 {
		meta.Depends = convertDebDepends(d)
	}
	if c := fields["conflicts"]; c != "" && len(meta.Conflicts) == 0 {
		meta.Conflicts = convertDebDepends(c)
	}
	meta.Backup = conffiles

	// maintainer scripts: translate the common patterns, keep the originals
	// stored-but-not-run, and say so in the metadata
	hooks, alts, report := translateScriptlets(meta.Name, set)
	scripts := map[string]string{}
	for n, b := range set.originals {
		scripts[n] = b
	}
	for k, v := range hooks {
		scripts[k+".sh"] = v
	}
	meta.ScriptPolicy = provenance(hooks, len(set.originals))
	meta.Adapter = "deb"
	if meta.Origin == "" {
		meta.Origin = "local:" + debPath
	}
	for _, a := range alts {
		if a.Prio >= 0 {
			meta.Alternatives = append(meta.Alternatives,
				fmt.Sprintf("%d\t%s\t%s\t%s", a.Prio, a.Link, a.Path, a.Name))
		}
	}
	if pre := fields["pre-depends"]; pre != "" {
		meta.PreDepends = convertDebDepends(pre)
		for _, d := range meta.PreDepends {
			if !containsStr(meta.Depends, d) {
				meta.Depends = append([]string{d}, meta.Depends...)
			}
		}
	}
	meta.RawDepends = append(meta.RawDepends, rawDebDeps(fields)...)
	if len(report) > 0 {
		meta.Notes = strings.Join(report, "; ")
	}

	out := filepath.Join(cfg.PkgCacheDir(), scbFileName(&meta))
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return "", err
	}
	if _, _, _, err := PackSCB(pkgdir, out, &meta, scripts); err != nil {
		return "", fmt.Errorf("%s: repacking failed: %w", meta.Name, err)
	}
	if len(set.originals) > 0 {
		if canRunForeignScripts(cfg) {
			// They are not run here (this is the fetch/convert step); they run
			// at install time against the shims.
			info("%s: %d maintainer script(s) kept as originals (scripts=%s); they run at install time against the shims",
				meta.Name, len(set.originals), meta.ScriptPolicy)
		} else {
			warn("%s: %d maintainer script(s) kept but not run (scripts=%s); --run-foreign-scripts runs them against shims",
				meta.Name, len(set.originals), meta.ScriptPolicy)
		}
	}
	return out, nil
}

// rawDebDeps keeps the origin's own dependency strings, for auditing a package
// after the fact without having to re-fetch the archive.
func rawDebDeps(fields map[string]string) []string {
	var out []string
	for _, k := range []string{"pre-depends", "depends", "recommends", "suggests"} {
		if v := strings.TrimSpace(fields[k]); v != "" {
			out = append(out, k+": "+v)
		}
	}
	return out
}

// convertDebDepends turns Debian dependency syntax into scrab's:
//
//	"libc6 (>= 2.34), foo:any | bar (<< 2), ${misc:Depends}"
//	-> ["libc6>=2.34", "foo", …]
//
// Alternatives keep their first choice because the solver has no OR support yet.
func convertDebDepends(s string) []string {
	var out []string
	for _, group := range strings.Split(s, ",") {
		group = strings.TrimSpace(group)
		if group == "" || strings.HasPrefix(group, "${") {
			continue
		}
		alt := strings.Split(group, "|")[0]
		alt = strings.TrimSpace(alt)
		if i := strings.IndexByte(alt, '('); i > 0 {
			ver := strings.TrimSuffix(strings.TrimSpace(alt[i:]), ")")
			ver = strings.TrimPrefix(ver, "(")
			name := strings.TrimSpace(alt[:i])
			name = strings.SplitN(name, ":", 2)[0]
			op, num := "", ""
			for _, o := range []string{"<<", "<=", ">=", ">>", "=", "<", ">"} {
				if strings.HasPrefix(ver, o) {
					op = o
					num = strings.TrimSpace(ver[len(o):])
					break
				}
			}
			switch op {
			case "<<":
				op = "<"
			case ">>":
				op = ">"
			}
			out = append(out, strings.TrimSpace(name+op+num))
			continue
		}
		name := strings.SplitN(alt, ":", 2)[0]
		// foo:amd64 / foo:any -- multiarch qualifier. Silicrab does not run two
		// architectures side by side yet, so the qualifier is dropped and the
		// dependency resolved against whatever build the source has.
		out = append(out, name)
	}
	return out
}

// ---- repository side: reading a Debian/Ubuntu archive ----

// parseDebPackages reads a Packages file into index entries.
func parseDebPackages(data []byte) []*Package {
	var out []*Package
	var cur map[string]string
	flush := func() {
		if cur == nil {
			return
		}
		name := cur["package"]
		if name == "" {
			cur = nil
			return
		}
		epoch, ver := splitDebEpoch(cur["version"])
		p := &Package{
			Name:        name,
			Version:     ver,
			Epoch:       epoch,
			Release:     0, // a debian version already carries its revision
			Arch:        cur["architecture"],
			Description: firstLine(cur["description"]),
			URL:         cur["homepage"],
			Filename:    cur["filename"],
			SHA256:      cur["sha256"],
			Format:      "deb",
		}
		if s := cur["section"]; s != "" {
			p.Groups = []string{s}
		}
		if s := cur["installed-size"]; s != "" {
			if kib, err := strconv.ParseInt(s, 10, 64); err == nil {
				p.Size = kib * 1024
			}
		}
		if s := cur["size"]; s != "" {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				p.PackedSize = n
			}
		}
		deps := cur["depends"]
		if pre := cur["pre-depends"]; pre != "" {
			if deps != "" {
				deps = pre + ", " + deps
			} else {
				deps = pre
			}
		}
		p.Depends = convertDebDepends(deps)
		p.PreDepends = convertDebDepends(cur["pre-depends"])
		p.RawDepends = rawDebDeps(cur)
		p.Adapter = "deb"
		p.Provides = convertDebDepends(cur["provides"])
		conf := cur["conflicts"]
		if br := cur["breaks"]; br != "" {
			if conf != "" {
				conf += ", " + br
			} else {
				conf = br
			}
		}
		p.Conflicts = convertDebDepends(conf)
		p.Replaces = convertDebDepends(cur["replaces"])
		out = append(out, p)
		cur = nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue // continuation of a multi-line field
		}
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		if cur == nil {
			cur = map[string]string{}
		}
		cur[strings.ToLower(strings.TrimSpace(line[:i]))] = strings.TrimSpace(line[i+1:])
	}
	flush()
	return out
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

type releaseEntry struct {
	SHA256 string
	Size   int64
}

// parseReleaseHashes pulls the SHA256 section out of a Release/InRelease file.
func parseReleaseHashes(data []byte) map[string]releaseEntry {
	out := map[string]releaseEntry{}
	inSHA := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasSuffix(line, ":") && !strings.HasPrefix(line, " ") {
			inSHA = strings.TrimSpace(line) == "SHA256:"
			continue
		}
		if !inSHA {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		size, _ := strconv.ParseInt(f[1], 10, 64)
		out[f[2]] = releaseEntry{SHA256: f[0], Size: size}
	}
	return out
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyWithGPGV checks a ClearSigned file against a keyring.
func verifyWithGPGV(keyring, signed, detached string) error {
	if keyring == "" {
		return fmt.Errorf("no keyring configured for this repository")
	}
	if _, err := os.Stat(keyring); err != nil {
		return fmt.Errorf("keyring %s: %w", keyring, err)
	}
	args := []string{"--keyring", keyring}
	if detached != "" {
		args = append(args, detached, signed)
	} else {
		args = append(args, signed)
	}
	cmd := exec.Command("gpgv", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		lines := strings.Split(msg, "\n")
		if len(lines) > 3 {
			lines = lines[:3]
		}
		return fmt.Errorf("signature check failed: %s", strings.Join(lines, "; "))
	}
	return nil
}

// syncDebRepo fetches dists/<suite>/InRelease and the Packages file it vouches
// for, verifying the checksum chain before trusting a single line of it. Both
// fields may name several entries ("jammy,noble", "main,universe"): every
// combination is fetched and the result merged into one index.
func syncDebRepo(cfg *Config, r Repo) (*Index, error) {
	arch := debArchOf(cfg.Arch)
	base := strings.TrimRight(r.URL, "/")
	if alt := ubuntuPortsBase(base, arch); alt != base {
		// Ubuntu publishes amd64 and i386 in /ubuntu and everything else
		// (arm64, armhf, riscv64, ...) in /ubuntu-ports. Asking the main
		// archive for binary-arm64 is a plain 404, so follow the arch.
		info("%s: %s carries no %s packages, using %s", r.Name, base, arch, alt)
		base = alt
	}
	dir := filepath.Join(cfg.SyncDir(), r.Name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	suites := splitList(r.Suite, "stable")
	comps := splitComponents(r.Component)

	var pkgs []*Package
	var parts []string
	verified := true
	fetched := 0
	var firstErr error
	for _, suite := range suites {
		p, got, sigOK, err := syncDebSuite(cfg, r, base, arch, suite, comps, dir)
		if err != nil {
			if len(suites) == 1 {
				return nil, err
			}
			warn("%s: skipping suite %s: %v", r.Name, suite, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		pkgs = append(pkgs, p...)
		parts = append(parts, suite+"/"+strings.Join(got, ","))
		verified = verified && sigOK
		fetched++
	}
	if fetched == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("%s: no suite of %q yielded a Packages file", r.Name, r.Suite)
	}
	ix := &Index{
		Repo:       r.Name,
		Generation: time.Now().Unix(),
		Created:    nowRFC3339(),
		Arch:       arch,
		Packages:   pkgs,
	}
	where := strings.Join(parts, " + ") + "/" + arch
	if verified {
		info("%s: %d package(s) from %s (Release signature verified, Packages sha256 matches)", r.Name, len(pkgs), where)
	} else {
		info("%s: %d package(s) from %s (Packages sha256 matches the Release file; Release signature not verified)", r.Name, len(pkgs), where)
	}
	return ix, nil
}

// syncDebSuite does the work for one suite: signed Release, then one Packages
// file per component, each checked against the sha256 the Release promises.
func syncDebSuite(cfg *Config, r Repo, base, arch, suite string, comps []string, dir string) ([]*Package, []string, bool, error) {
	// 1. signed Release data. sigOK stays false unless gpgv actually accepted
	// the signature, so the final summary can say which of the two happened.
	inrel := filepath.Join(dir, "InRelease."+suite)
	releasePath := inrel
	haveSigned := false
	sigOK := false
	if err := fetchTo(base+"/dists/"+suite+"/InRelease", inrel); err == nil {
		haveSigned = true
	} else {
		// older archives only ship Release + Release.gpg
		rel := filepath.Join(dir, "Release."+suite)
		sig := filepath.Join(dir, "Release.gpg."+suite)
		if err2 := fetchTo(base+"/dists/"+suite+"/Release", rel); err2 != nil {
			return nil, nil, false, fmt.Errorf("%s: cannot fetch dists/%s/InRelease: %v", r.Name, suite, err)
		}
		if err2 := fetchTo(base+"/dists/"+suite+"/Release.gpg", sig); err2 != nil {
			return nil, nil, false, fmt.Errorf("%s: cannot fetch dists/%s/Release.gpg: %v", r.Name, suite, err2)
		}
		if err2 := verifyWithGPGV(r.Keyring, rel, sig); err2 == nil {
			haveSigned = true
		} else if cfg.RequireSignature {
			return nil, nil, false, fmt.Errorf("%s: %w", r.Name, err2)
		} else {
			warn("%s: %v (require_signature = false, trusting the checksum chain only)", r.Name, err2)
		}
		releasePath = rel
	}
	if haveSigned && r.Keyring != "" {
		if err := verifyWithGPGV(r.Keyring, releasePath, ""); err != nil {
			if cfg.RequireSignature {
				return nil, nil, false, fmt.Errorf("%s: %w", r.Name, err)
			}
			warn("%s: %v", r.Name, err)
		} else {
			sigOK = true
			info("%s: Release signature OK for %s (%s)", r.Name, suite, filepath.Base(r.Keyring))
		}
	} else if haveSigned && cfg.RequireSignature && r.Keyring == "" {
		return nil, nil, false, fmt.Errorf("%s: this is a deb repository, set keyring = \"...\" in [[repo]] (or require_signature = false) -- refusing to trust unsigned metadata", r.Name)
	}

	relData, err := os.ReadFile(releasePath)
	if err != nil {
		return nil, nil, false, err
	}
	hashes := parseReleaseHashes(relData)
	if len(hashes) == 0 {
		return nil, nil, false, fmt.Errorf("%s: %s has no SHA256 section", r.Name, filepath.Base(releasePath))
	}

	// 2. Packages, one release file per component. A repo may name several
	// (--component main,universe): xfce4 and most desktop packages live in
	// universe, so a main-only index answers "no packages matched xfce4".
	var pkgs []*Package
	var got []string
	for _, c := range comps {
		path, err := fetchDebPackages(base, suite, c, arch, hashes, dir, r.Name, releasePath)
		if err != nil {
			if len(comps) == 1 {
				return nil, nil, false, err
			}
			warn("%s: skipping component %s: %v", r.Name, c, err)
			continue
		}
		raw, err := readPackagesFile(path)
		if err != nil {
			return nil, nil, false, err
		}
		pkgs = append(pkgs, parseDebPackages(raw)...)
		got = append(got, c)
	}
	if len(got) == 0 {
		return nil, nil, false, fmt.Errorf("%s: no component of %s yielded a Packages file", r.Name, r.Component)
	}
	return pkgs, got, sigOK, nil
}

// splitList accepts "jammy", "jammy,noble" and "jammy noble", falling back to
// def when the field is empty.
func splitList(spec, def string) []string {
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		out = []string{def}
	}
	return out
}

// splitComponents accepts "main", "main,universe" and "main universe".
func splitComponents(spec string) []string {
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		out = []string{"main"}
	}
	return out
}

// fetchDebPackages downloads the Packages file for one component, verifying the
// sha256 the signed Release promises, and returns its path on disk.
func fetchDebPackages(base, suite, comp, arch string, hashes map[string]releaseEntry,
	dir, repoName, releasePath string) (string, error) {
	dst := filepath.Join(dir, "Packages."+comp) // .gz/.xz appended below
	var lastErr error
	// gz first: it is always published and needs no helper binary at all
	for _, ext := range []string{"gz", "xz", ""} {
		rel := comp + "/binary-" + arch + "/Packages"
		if ext != "" {
			rel += "." + ext
		}
		wantPath := comp + "/binary-" + arch + "/Packages"
		if ext != "" {
			wantPath += "." + ext
		}
		want, ok := hashes[wantPath]
		if !ok {
			continue
		}
		tmp := dst
		if ext != "" {
			tmp = dst + "." + ext
		}
		url := base + "/dists/" + suite + "/" + comp + "/binary-" + arch + "/Packages"
		if ext != "" {
			url += "." + ext
		}
		if err := fetchTo(url, tmp); err != nil {
			lastErr = err
			continue
		}
		sum, err := sha256File(tmp)
		if err != nil {
			lastErr = err
			continue
		}
		if sum != want.SHA256 {
			os.Remove(tmp)
			return "", fmt.Errorf("%s: %s checksum mismatch: Release says %s, file is %s",
				repoName, wantPath, want.SHA256, sum)
		}
		// keep the suffix: decompressStream picks the decoder from it
		return tmp, nil
	}
	if lastErr != nil {
		return "", fmt.Errorf("%s: no usable Packages file for %s/%s/%s: %v", repoName, suite, comp, arch, lastErr)
	}
	return "", fmt.Errorf("%s: %s/binary-%s/Packages not listed in %s", repoName, comp, arch, filepath.Base(releasePath))
}

// readPackagesFile reads a Packages file, decompressing it by extension.
func readPackagesFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rc, err := decompressStream(path, f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// ubuntuPortsBase maps a main-archive Ubuntu URL onto the ports archive when
// the host architecture is one only ports carries. Anything that does not look
// like <mirror>/ubuntu is left alone: another archive may well serve arm64
// from the same tree.
func ubuntuPortsBase(base, arch string) string {
	switch arch {
	case "arm64", "armhf", "armel", "ppc64el", "riscv64", "s390x":
	default:
		return base
	}
	u := strings.TrimRight(base, "/")
	if strings.HasSuffix(u, "/ubuntu-ports") {
		return u
	}
	if strings.HasSuffix(u, "/ubuntu") {
		return u + "-ports"
	}
	return base
}

// warnMixedSuites says out loud what a suite list like "jammy,noble" costs: the
// two releases carry genuinely different packaging. Noble renamed a batch of
// libraries to *t64 names and made them conflict with the old ones, so asking
// for both releases at once produces transactions that can never install
// (libxt6t64 conflicts with libxt6, libacl1t64 with libacl1, ...). One suite per
// repository is the supported arrangement; this warns instead of silently
// building an impossible plan.
func warnMixedSuites(r Repo) {
	suites := strings.Split(r.Suite, ",")
	n := 0
	for _, s := range suites {
		if strings.TrimSpace(s) != "" {
			n++
		}
	}
	if n < 2 {
		return
	}
	warn("%s mixes %d suites (%s): different releases ship conflicting packages "+
		"(noble's libxt6t64 conflicts with jammy's libxt6), so installs from them will "+
		"be refused. Use one suite per repository, e.g. --suite noble", r.Name, n, r.Suite)
}
