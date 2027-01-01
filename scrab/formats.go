package main

// formats.go -- foreign package formats.
//
// scrab installs .scb and nothing else. Every other format is therefore
// *imported*: the payload is unpacked into a staging root, metadata is read
// from whatever the format carries, and the result is repacked as a normal .scb
// which then goes through the same preflight/execute/manifest/hook pipeline as a
// native package. One installer, many front doors.
//
// Implemented here:
//
//	.scb       native (handled elsewhere)
//	.deb       deb.go (ar + control.tar + data.tar)
//	.rpm       rpm.go (binary header + cpio payload)
//	.pkg.tar.* Arch / Artix / Manjaro (.PKGINFO)
//	.apk       Alpine (*.apk is a tar.gz with .PKGINFO)
//	.xbps      Void (tar with props.plist + files.plist)
//	.xpak      Gentoo binary package (tar + trailing xpak segment)
//	.txz .tgz  Slackware (tar, metadata only in install/slack-desc)
//	.tazpkg    Slitaz (tar.gz with receipt + fs/ payload)
//	.kpkg      Kwort (tar.gz, payload + install/ scripts)
//	.drv       Slax module (tar)
//	.scm       generic tar module (best effort)
//	.eopkg     Solus (zip: metadata.xml + files.xml + install.tar.xz)
//	.pisi      Pisi (same container as eopkg)
//	.ebuild    Gentoo source recipe: metadata is read, nothing is installed
//
// Nothing shells out to dpkg/rpm/pacman/apk. The only external programs used are
// decompressors (xz, zstd, bzip2) because they are libraries in disguise.

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// ---- registry ----

type pkgFormat struct {
	Name   string   // value stored in Package.Format
	Exts   []string // extensions, longest last (".pkg.tar.zst" wins over ".zst")
	Kind   string   // "binary" or "source"
	Note   string
	Script string // what happens to maintainer scripts: none|preserve|translate+preserve
	Alts   bool   // carries update-alternatives registrations we translate natively
	Multi  bool   // package names may carry an arch qualifier (foo:amd64)
}

var pkgFormats = []pkgFormat{
	{"scb", []string{".scb"}, "binary", "native Scrab package", "none", false, false},
	{"deb", []string{".deb", ".udeb"}, "binary", "Debian/Ubuntu (ar archive)", "translate+preserve", true, true},
	{"rpm", []string{".rpm"}, "binary", "RPM (Fedora/RHEL/openSUSE/Mageia)", "translate+preserve", true, true},
	{"arch", []string{".pkg.tar.zst", ".pkg.tar.xz", ".pkg.tar.gz", ".pkg.tar.bz2", ".pkg.tar"}, "binary", "Arch/Artix/Manjaro", "preserve", false, false},
	{"apk", []string{".apk"}, "binary", "Alpine (tar.gz with .PKGINFO)", "none", false, false},
	{"xbps", []string{".xbps"}, "binary", "Void (props.plist + files.plist)", "none", false, false},
	{"xpak", []string{".xpak", ".tbz2", ".gpkg.tar"}, "binary", "Gentoo binary package", "none", false, false},
	{"slack", []string{".txz", ".tgz", ".tlz", ".tbz"}, "binary", "Slackware", "none", false, false},
	{"tazpkg", []string{".tazpkg"}, "binary", "Slitaz (receipt + fs/)", "none", false, false},
	{"kpkg", []string{".kpkg"}, "binary", "Kwort", "none", false, false},
	{"slax", []string{".drv", ".sb", ".lzm"}, "binary", "Slax module", "none", false, false},
	{"eopkg", []string{".eopkg"}, "binary", "Solus (zip container)", "none", false, false},
	{"pisi", []string{".pisi"}, "binary", "Pisi (zip container)", "none", false, false},
	{"scm", []string{".scm"}, "binary", "generic tar module (best effort)", "none", false, false},
	{"ebuild", []string{".ebuild"}, "source", "Gentoo source recipe", "none", false, false},
}

// formatByExt returns the format for a file name, longest extension first.
func formatByExt(path string) *pkgFormat {
	lower := strings.ToLower(path)
	var best *pkgFormat
	bestLen := 0
	for i := range pkgFormats {
		for _, ext := range pkgFormats[i].Exts {
			if strings.HasSuffix(lower, ext) && len(ext) > bestLen {
				best = &pkgFormats[i]
				bestLen = len(ext)
			}
		}
	}
	return best
}

func formatByName(name string) *pkgFormat {
	for i := range pkgFormats {
		if pkgFormats[i].Name == name {
			return &pkgFormats[i]
		}
	}
	return nil
}

// ---- file name -> Package metadata ----

// baseStem strips every known extension from a file name.
func baseStem(path string) string {
	base := filepath.Base(path)
	lower := strings.ToLower(base)
	cut := len(base)
	for _, f := range pkgFormats {
		for _, ext := range f.Exts {
			if strings.HasSuffix(lower, ext) {
				if n := len(base) - len(ext); n < cut {
					cut = n
				}
			}
		}
	}
	// unknown trailing compression suffixes still get stripped
	for _, ext := range []string{".tar.gz", ".tar.xz", ".tar.zst", ".tar.bz2", ".tar"} {
		if strings.HasSuffix(lower, ext) {
			if n := len(base) - len(ext); n < cut {
				cut = n
			}
		}
	}
	return base[:cut]
}

var knownArches = map[string]bool{
	"x86_64": true, "amd64": true, "i386": true, "i486": true, "i586": true, "i686": true,
	"aarch64": true, "arm64": true, "armhf": true, "armv7h": true, "armv7l": true, "armel": true,
	"noarch": true, "all": true, "any": true, "src": true, "x86": true,
}

// deriveFromFilename guesses name/version/arch when the format keeps them in the
// file name instead of inside the package (Slackware, apk, rpm, Arch).
func deriveFromFilename(path string) (name, version, arch string) {
	stem := baseStem(path)
	// rpm file names carry the arch as a dotted suffix (which-2.21-30.el9.x86_64)
	if i := strings.LastIndexByte(stem, '.'); i > 0 {
		if knownArches[stem[i+1:]] {
			arch = stem[i+1:]
			stem = stem[:i]
		}
	}
	parts := strings.Split(stem, "-")
	if len(parts) == 0 {
		return stem, "1.0", ""
	}
	// drop a trailing build number and the arch before it
	drop := func() {
		last := parts[len(parts)-1]
		if knownArches[last] {
			arch = last
			parts = parts[:len(parts)-1]
			return
		}
		if _, err := strconv.Atoi(last); err == nil && len(parts) >= 3 {
			if knownArches[parts[len(parts)-2]] {
				arch = parts[len(parts)-2]
				parts = parts[:len(parts)-2]
			}
		}
	}
	for len(parts) > 2 {
		before := len(parts)
		drop()
		if len(parts) == before {
			break
		}
	}
	// name ends where the first version-looking chunk starts
	idx := -1
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" && parts[i][0] >= '0' && parts[i][0] <= '9' {
			idx = i
			break
		}
	}
	if idx <= 0 {
		return strings.ReplaceAll(stem, "_", "-"), "1.0", arch
	}
	name = strings.Join(parts[:idx], "-")
	ver := parts[idx:]
	if len(ver) >= 2 {
		// "1.2.3-1": a bare trailing integer is the build/release, not another
		// dotted component -- keep the hyphen so deb ordering survives
		if _, err := strconv.Atoi(ver[len(ver)-1]); err == nil || strings.HasSuffix(strings.ToLower(path), ".rpm") {
			version = strings.Join(ver[:len(ver)-1], ".") + "-" + ver[len(ver)-1]
			return name, version, arch
		}
	}
	version = strings.Join(ver, ".")
	return name, version, arch
}

// baseMeta builds the seed metadata for an imported file.
func baseMeta(path string) *Package {
	name, version, arch := deriveFromFilename(path)
	p := &Package{Name: name, Arch: arch}
	setVersion(p, version)
	return p
}

// normalizeVersion rewrites the release separators used by other packaging
// systems into scrab's "pkgver-pkgrel": Alpine's "1.0-r3" and Void's "1.0_3".
func normalizeVersion(v string) string {
	if m := regexp.MustCompile(`^(.*)-r(\d+)$`).FindStringSubmatch(v); m != nil && !strings.Contains(m[1], "-") {
		return m[1] + "-" + m[2]
	}
	if m := regexp.MustCompile(`^(.*)_(\d+)$`).FindStringSubmatch(v); m != nil {
		return m[1] + "-" + m[2]
	}
	return v
}

// xmlUnescape handles the five entities used inside package metadata.
func xmlUnescape(s string) string {
	r := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", "\"", "&apos;", "'", "&amp;", "&")
	return r.Replace(s)
}

// setVersion fills a Package's version fields from a version string.
func setVersion(p *Package, v string) {
	v = normalizeVersion(v)
	if pv, err := ParseVersion(v); err == nil {
		p.Version, p.Release, p.Epoch = pv.PkgVer, pv.PkgRel, pv.Epoch
		return
	}
	p.Version, p.Release = v, 0
}

// ---- decompression by magic, not by name ----

// openCompressed opens a file and wraps it in the right decompressor by sniffing
// the first bytes. Plain tar passes through.
func openCompressed(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 6)
	n, _ := io.ReadFull(f, head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	head = head[:n]
	var rc io.ReadCloser
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		rc, err = gzip.NewReader(f)
	case len(head) >= 6 && string(head[:6]) == "\xfd7zXZ\x00":
		// A live medium has no xz/zstd binary unless one is installed, and Arch
		// and Debian both ship such payloads: use the vendored codecs instead of
		// the helper programs, and keep the helper as the fallback for anything
		// the pure-Go decoders reject.
		if xr, xerr := xz.NewReader(bufio.NewReader(f)); xerr == nil {
			rc = io.NopCloser(xr)
		} else {
			rc, err = pipeCmd(f, "xz", "-dc")
		}
	case len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd:
		if zr, zerr := zstd.NewReader(f); zerr == nil {
			rc = io.NopCloser(zr.IOReadCloser())
		} else {
			rc, err = pipeCmd(f, "zstd", "-dc")
		}
	case len(head) >= 3 && string(head[:3]) == "BZh":
		rc, err = pipeCmd(f, "bzip2", "-dc")
	default:
		rc = io.NopCloser(f)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return &closeBoth{rc: rc, f: f}, nil
}

// ---- generic tar importer ----

// tarMeta collects whatever metadata a tar-based format carries.
type tarMeta struct {
	fields     map[string]string // .PKGINFO-style key/value, lowercased keys
	desc       string
	deps       []string
	conflicts  []string
	provides   []string
	license    string
	url        string
	homepage   string
	scripts    map[string]string
	tazRoot    string // "fs" for Slitaz packages
	hasPkgInfo bool
}

// tarToSCB imports any tar-based package format.
func tarToSCB(cfg *Config, pkg *Package, path string, f *pkgFormat) (string, error) {
	work := filepath.Join(cfg.BuildDir(), "imp-"+pkg.Name)
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0755); err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	pkgdir := filepath.Join(work, "pkg")
	if err := os.MkdirAll(pkgdir, 0755); err != nil {
		return "", err
	}

	tm := &tarMeta{fields: map[string]string{}, scripts: map[string]string{}}
	// Gentoo binary packages carry their metadata in a trailing xpak segment
	if xm, err := readXpakMeta(path); err == nil && len(xm) > 0 {
		for k, v := range xm {
			tm.fields[k] = v
		}
	}

	rc, err := openCompressed(path)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(bufio.NewReaderSize(rc, 1<<20))
	written := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			rc.Close()
			return "", fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		name := strings.TrimPrefix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "" || name == "." {
			continue
		}
		base := filepath.Base(name)

		// metadata files: read, never install
		switch {
		case name == ".PKGINFO":
			body, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			parsePkgInfo(string(body), tm)
			continue
		case name == "receipt" && f.Name == "tazpkg":
			body, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			parseTazReceipt(string(body), tm)
			tm.tazRoot = "fs"
			continue
		case name == "props.plist":
			body, _ := io.ReadAll(io.LimitReader(tr, 4<<20))
			parsePropsPlist(string(body), tm)
			continue
		case name == "files.plist":
			continue
		case name == "metadata.xml":
			body, _ := io.ReadAll(io.LimitReader(tr, 4<<20))
			parseMetadataXML(string(body), tm)
			continue
		case name == "description.txt", name == "files.list":
			continue
		case base == "slack-desc":
			body, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			tm.desc = parseSlackDesc(string(body))
			continue
		case base == "doinst.sh":
			body, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			tm.scripts["slack-doinst.sh"] = string(body)
			continue
		case name == ".post-install" || name == ".pre-install":
			// Alpine's install scripts: shell, runnable like any other, but the
			// name has to be mapped to a stage explicitly.
			body, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			if name == ".pre-install" {
				tm.scripts["apk-pre-install.sh"] = string(body)
			} else {
				tm.scripts["apk-post-install.sh"] = string(body)
			}
			continue
		case strings.HasPrefix(name, "install/") && f.Name == "slack":
			continue
		case strings.HasPrefix(name, ".") && !strings.Contains(name, "/"):
			continue // .MTREE, .BUILDINFO, .INSTALL, .SIGN.*, .CHANGELOG
		}

		if tm.tazRoot == "fs" {
			if name == "fs" {
				continue
			}
			if !strings.HasPrefix(name, "fs/") {
				continue
			}
			name = strings.TrimPrefix(name, "fs/")
		}
		if err := writeTarEntry(tr, pkgdir, name, h); err != nil {
			rc.Close()
			return "", err
		}
		written++
	}
	rc.Close()
	if written == 0 {
		return "", fmt.Errorf("%s: no payload files found (%s package)", filepath.Base(path), f.Name)
	}

	meta := *pkg
	if meta.Name == "" || meta.Name == baseStem(path) {
		if n := tm.first("pkgname", "name", "package"); n != "" {
			meta.Name = n
		}
	}
	if v := tm.first("pkgver", "version"); v != "" {
		setVersion(&meta, v)
	}
	if a := tm.first("arch", "architecture"); a != "" {
		meta.Arch = a
	}
	meta.Description = firstNonEmpty(tm.desc, tm.first("pkgdesc", "short_desc", "summary", "description"))
	meta.URL = firstNonEmpty(tm.url, tm.homepage, tm.first("url", "homepage", "web_site"))
	if l := firstNonEmpty(tm.license, tm.first("license")); l != "" && len(meta.Licenses) == 0 {
		meta.Licenses = []string{l}
	}
	meta.Format = f.Name
	if len(tm.deps) == 0 {
		tm.deps = splitDeps(tm.first("depend", "depends", "run_depends", "dependencies"))
	}
	if len(meta.Depends) == 0 {
		meta.Depends = filterForeignDeps(tm.deps)
	}
	if len(meta.Conflicts) == 0 {
		meta.Conflicts = filterForeignDeps(tm.conflicts)
	}
	// Provides carry a version on purpose ("glibc=2.39"), so they are kept
	// verbatim: dropping them made every imported library unable to satisfy the
	// dependency of the package that needs it.
	if len(meta.Provides) == 0 && len(tm.provides) > 0 {
		seen := map[string]bool{}
		for _, pr := range tm.provides {
			if pr == "" || seen[pr] {
				continue
			}
			seen[pr] = true
			meta.Provides = append(meta.Provides, pr)
		}
	}
	if g := tm.first("section", "category", "group"); g != "" && len(meta.Groups) == 0 {
		meta.Groups = []string{g}
	}
	meta.Adapter = f.Name
	if meta.Origin == "" {
		meta.Origin = "local:" + path
	}
	// keep what the archive actually said, including the soname deps that were
	// dropped, so a later audit does not need the file again
	if len(tm.deps) > 0 {
		meta.RawDepends = append(meta.RawDepends, "depend: "+strings.Join(tm.deps, ", "))
	}
	// scripts that came with the archive (Slackware doinst.sh, .INSTALL, ...):
	// translate what is understood, keep the original, never run it implicitly
	var set *scriptSet
	if len(tm.scripts) > 0 {
		set = newScriptSet()
		for name, body := range tm.scripts {
			stage := foreignStages[name]
			if stage == "" {
				stage = "post_install"
			}
			set.add(name, stage, body)
		}
	}
	hooks, alts, report := translateScriptlets(meta.Name, set)
	scripts := map[string]string{}
	for n, b := range tm.scripts {
		scripts[n] = b
	}
	for k, v := range hooks {
		scripts[k+".sh"] = v
	}
	if set != nil {
		meta.ScriptPolicy = provenance(hooks, len(set.originals))
	}
	for _, a := range alts {
		if a.Prio >= 0 {
			meta.Alternatives = append(meta.Alternatives,
				fmt.Sprintf("%d\t%s\t%s\t%s", a.Prio, a.Link, a.Path, a.Name))
		}
	}
	if len(report) > 0 {
		meta.Notes = strings.Join(report, "; ")
	}
	out, err := packStage(cfg, &meta, pkgdir, scripts)
	if err != nil {
		return "", err
	}
	if set != nil && len(set.originals) > 0 {
		warn("%s: %d %s script(s) kept but not run (scripts=%s)", meta.Name, len(set.originals), f.Name, meta.ScriptPolicy)
	}
	return out, nil
}

func (t *tarMeta) first(keys ...string) string {
	for _, k := range keys {
		if v := t.fields[k]; v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// writeTarEntry materialises one tar member under pkgdir.
func writeTarEntry(tr *tar.Reader, pkgdir, name string, h *tar.Header) error {
	clean := filepath.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("refusing path traversal %q", h.Name)
	}
	dst := filepath.Join(pkgdir, clean)
	switch h.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(dst, 0755)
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
		return os.Chmod(dst, os.FileMode(h.Mode)&07777)
	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		os.Remove(dst)
		return os.Symlink(h.Linkname, dst)
	case tar.TypeLink:
		src := filepath.Join(pkgdir, filepath.Clean(strings.TrimPrefix(h.Linkname, "/")))
		data, err := os.ReadFile(src)
		if err != nil {
			warn("%s: hard link target missing, skipped", h.Name)
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, os.FileMode(h.Mode)&07777)
	}
	return nil
}

// packStage repacks a staging root into a .scb in the cache and returns its path.
func packStage(cfg *Config, meta *Package, pkgdir string, scripts map[string]string) (string, error) {
	if meta.Name == "" {
		return "", fmt.Errorf("import: package has no name")
	}
	if meta.Version == "" {
		meta.Version = "1.0"
	}
	out := filepath.Join(cfg.PkgCacheDir(), scbFileName(meta))
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return "", err
	}
	if scripts == nil {
		scripts = map[string]string{}
	}
	if _, _, _, err := PackSCB(pkgdir, out, meta, scripts); err != nil {
		return "", fmt.Errorf("%s: repacking failed: %w", meta.Name, err)
	}
	return out, nil
}

// ---- metadata parsers ----

// parsePkgInfo handles both Arch's ".PKGINFO" ("key = value") and Alpine's
// ("key = value" as well, but with # comments and multi-line depend blocks).
func parsePkgInfo(body string, tm *tarMeta) {
	tm.hasPkgInfo = true
	lastKey := ""
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, "=")
		if i < 0 {
			// Alpine wraps long fields over continuation lines
			if lastKey != "" {
				tm.fields[lastKey] += " " + line
			}
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:i]))
		val := strings.TrimSpace(line[i+1:])
		switch key {
		case "depend", "depends", "run_depends":
			if val != "" {
				tm.deps = append(tm.deps, splitDeps(val)...)
			}
			lastKey = key
			continue
		case "conflict", "conflicts", "replaces":
			if val != "" {
				tm.conflicts = append(tm.conflicts, splitDeps(val)...)
			}
			lastKey = key
			continue
		case "provides", "provide":
			if val != "" {
				tm.provides = append(tm.provides, splitDeps(val)...)
			}
			continue
		}
		if tm.fields[key] == "" {
			tm.fields[key] = val
		}
		lastKey = key
	}
}

// splitDeps splits a dependency string on commas/whitespace and strips version
// constraints that scrab can evaluate later.
func splitDeps(s string) []string {
	s = strings.ReplaceAll(s, "\n", " ")
	var out []string
	f := func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }
	for _, tok := range strings.FieldsFunc(s, f) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// filterForeignDeps drops soname / rpmlib style requirements that cannot be
// matched against scrab package names, and records them in a warning.
func filterForeignDeps(in []string) []string {
	var out []string
	dropped := 0
	for _, d := range in {
		low := strings.ToLower(d)
		switch {
		case strings.Contains(low, ".so"), strings.Contains(low, "("),
			strings.HasPrefix(low, "rpmlib("), strings.HasPrefix(low, "/"),
			strings.HasPrefix(low, "lib") && strings.HasSuffix(low, ")"):
			dropped++
			continue
		}
		if i := strings.IndexAny(d, "<>=!"); i > 0 {
			name := d[:i]
			op := strings.TrimRight(d[i:], "0123456789._r")
			ver := normalizeVersion(strings.TrimPrefix(d[i:], op))
			out = append(out, name+op+ver)
			continue
		}
		out = append(out, d)
	}
	if dropped > 0 {
		warn("dropped %d library/soname requirement(s) that scrab cannot match", dropped)
	}
	return out
}

// parseTazReceipt reads a Slitaz receipt (a shell fragment of KEY="value").
func parseTazReceipt(body string, tm *tarMeta) {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, "=")
		if i < 0 {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(line[:i]))
		val := strings.Trim(strings.TrimSpace(line[i+1:]), `"'`)
		switch key {
		case "PACKAGE":
			tm.fields["pkgname"] = val
		case "VERSION":
			tm.fields["pkgver"] = val
		case "SHORT_DESC":
			tm.fields["short_desc"] = val
		case "DEPENDS":
			tm.deps = append(tm.deps, splitDeps(val)...)
		case "WEB_SITE":
			tm.fields["web_site"] = val
		case "CATEGORY":
			tm.fields["category"] = val
		case "LICENSE":
			tm.fields["license"] = val
		}
	}
}

// parsePropsPlist reads Void's XML plist (<key>k</key><string>v</string>).
func parsePropsPlist(body string, tm *tarMeta) {
	type kv struct{ k, v string }
	var pairs []kv
	var pendingKey string
	depthKey := false
	rest := body
	for {
		kStart := strings.Index(rest, "<key>")
		if kStart < 0 {
			break
		}
		kEnd := strings.Index(rest[kStart:], "</key>")
		if kEnd < 0 {
			break
		}
		key := strings.TrimSpace(rest[kStart+5 : kStart+kEnd])
		rest = rest[kStart+kEnd+6:]
		// the value may be <string> or an array of <string>
		if sStart := strings.Index(rest, "<string>"); sStart >= 0 {
			if sEnd := strings.Index(rest[sStart:], "</string>"); sEnd >= 0 {
				val := xmlUnescape(rest[sStart+8 : sStart+sEnd])
				pairs = append(pairs, kv{key, strings.TrimSpace(val)})
				rest = rest[sStart+sEnd+9:]
				continue
			}
		}
		pendingKey = key
		depthKey = true
	}
	_ = depthKey
	_ = pendingKey
	for _, p := range pairs {
		switch strings.ToLower(p.k) {
		case "pkgname":
			tm.fields["pkgname"] = p.v
		case "pkgver":
			// Void stores "name-version_release" here; prefer the plain field
			if _, ok := tm.fields["version"]; !ok {
				tm.fields["pkgver"] = p.v
			}
		case "version":
			tm.fields["pkgver"] = p.v
		case "short_desc":
			tm.fields["short_desc"] = p.v
		case "homepage":
			tm.fields["homepage"] = p.v
		case "license":
			tm.fields["license"] = p.v
		case "run_depends", "shlib_requires":
			tm.deps = append(tm.deps, splitDeps(p.v)...)
		case "conflicts":
			tm.conflicts = append(tm.conflicts, splitDeps(p.v)...)
		case "architecture":
			tm.fields["arch"] = p.v
		}
	}
}

// parseMetadataXML reads eopkg/pisi metadata.xml (a small XML document).
func parseMetadataXML(body string, tm *tarMeta) {
	tag := func(name string) string {
		open, close := "<"+name+">", "</"+name+">"
		i := strings.Index(body, open)
		if i < 0 {
			return ""
		}
		j := strings.Index(body[i:], close)
		if j < 0 {
			return ""
		}
		return strings.TrimSpace(body[i+len(open) : i+j])
	}
	if v := xmlUnescape(tag("Name")); v != "" {
		tm.fields["pkgname"] = v
	}
	if v := xmlUnescape(tag("Version")); v != "" {
		tm.fields["pkgver"] = v
	}
	if v := tag("Summary"); v != "" {
		tm.fields["summary"] = v
	}
	if v := tag("Description"); v != "" {
		tm.fields["description"] = v
	}
	if v := tag("Homepage"); v != "" {
		tm.fields["homepage"] = v
	}
	if v := tag("License"); v != "" {
		tm.fields["license"] = v
	}
	if v := tag("Architecture"); v != "" {
		tm.fields["arch"] = v
	}
}

// parseSlackDesc turns the slack-desc "name: one line of text" form into a
// description.
func parseSlackDesc(body string) string {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Index(line, ":")
		if c < 0 || c > 60 {
			continue
		}
		txt := strings.TrimSpace(line[c+1:])
		if txt == "" || strings.HasSuffix(txt, "|") {
			continue
		}
		lines = append(lines, txt)
		if len(lines) >= 3 {
			break
		}
	}
	return strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
}

// readXpakMeta reads the xpak segment appended to Gentoo binary packages.
//
// The footer layout has been written down in more than one way over the years
// (magic + two 16-digit hex sizes, sometimes with different field order and
// different amounts of padding), so instead of trusting one layout we find the
// magic, try both orders, and keep the candidate whose index parses as real
// key names.
func readXpakMeta(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size < 64 {
		return map[string]string{}, nil
	}
	window := int64(4096)
	if size < window {
		window = size
	}
	blob := make([]byte, window)
	if _, err := f.ReadAt(blob, size-window); err != nil {
		return nil, err
	}
	rel := strings.LastIndex(string(blob), "xpak")
	if rel < 0 {
		return map[string]string{}, nil
	}
	magicAt := size - window + int64(rel)
	head := blob[rel+4:]
	if len(head) < 32 {
		return map[string]string{}, nil
	}
	hexAt := func(b []byte) (int64, bool) {
		v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 16, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	first, ok1 := hexAt(head[0:16])
	second, ok2 := hexAt(head[16:32])
	if !ok1 || !ok2 {
		return map[string]string{}, nil
	}
	keyRe := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	tryLayout := func(segSize, idxSize int64) map[string]string {
		if segSize < 0 || idxSize < 0 {
			return nil
		}
		base := magicAt - segSize - idxSize
		if base < 0 || idxSize > 16<<20 || segSize > 16<<20 {
			return nil
		}
		idx := make([]byte, idxSize)
		seg := make([]byte, segSize)
		if _, err := f.ReadAt(idx, base); err != nil {
			return nil
		}
		if _, err := f.ReadAt(seg, base+idxSize); err != nil {
			return nil
		}
		keys := splitNul(idx)
		vals := splitNul(seg)
		if len(keys) == 0 || len(keys) > len(vals) {
			return nil
		}
		for _, k := range keys {
			if !keyRe.MatchString(k) {
				return nil
			}
		}
		out := map[string]string{}
		for i, k := range keys {
			out[strings.ToLower(k)] = vals[i]
		}
		return out
	}
	if m := tryLayout(first, second); m != nil {
		return m, nil
	}
	if m := tryLayout(second, first); m != nil {
		return m, nil
	}
	return map[string]string{}, nil
}

func splitNul(b []byte) []string {
	var out []string
	for _, part := range strings.Split(string(b), "\x00") {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ---- dispatch ----

// scbFileName is the canonical cache name of a .scb.
//
// Native packages are <name>-<version>-<release>.scb with a numeric release, so
// splitting from the right is unambiguous. A foreign version may itself contain
// '-', so the version is written with '_' in place of '-': the file name is then
// unambiguous too. Metadata inside the archive stays authoritative -- the name
// is only a cache key.
func scbFileName(p *Package) string {
	ver := p.Ver().String()
	ver = strings.ReplaceAll(ver, "-", "_")
	ver = strings.ReplaceAll(ver, ":", "_")
	return fmt.Sprintf("%s-%s.scb", p.Name, ver)
}

// ImportPackage converts any supported file into a .scb and returns its path
// together with the metadata that was recovered.
func ImportPackage(cfg *Config, path string) (*Package, string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	f := formatByExt(abs)
	if f == nil {
		return nil, "", fmt.Errorf("%s: unrecognised package format (known: %s)", filepath.Base(abs), knownExtList())
	}
	meta := baseMeta(abs)
	switch f.Name {
	case "deb":
		out, err := debToSCB(cfg, meta, abs)
		if err != nil {
			return nil, "", err
		}
		if p, err := readSCBMeta(out); err == nil {
			meta = p
		}
		return meta, out, nil
	case "rpm":
		return rpmImport(cfg, meta, abs)
	case "eopkg", "pisi":
		return zipImport(cfg, meta, abs, f)
	case "ebuild":
		return nil, "", fmt.Errorf("%s is a Gentoo source recipe (.ebuild), not a binary package: it describes how to *compile* a package. scrab can read its metadata (`scrab info --file`), but installing it needs a ported Scrabuild recipe", filepath.Base(abs))
	}
	out, err := tarToSCB(cfg, meta, abs, f)
	if err != nil {
		return nil, "", err
	}
	if p, err := readSCBMeta(out); err == nil {
		meta = p
	}
	return meta, out, nil
}

func knownExtList() string {
	seen := map[string]bool{}
	var exts []string
	for _, f := range pkgFormats {
		for _, e := range f.Exts {
			if !seen[e] {
				seen[e] = true
				exts = append(exts, e)
			}
		}
	}
	return strings.Join(exts, " ")
}

// readSCBMeta reads back the metadata of a freshly packed .scb.
func readSCBMeta(path string) (*Package, error) {
	h, err := ReadSCB(path)
	if err != nil {
		return nil, err
	}
	if h.Meta == nil {
		return nil, fmt.Errorf("%s: no metadata inside the repacked archive", filepath.Base(path))
	}
	return h.Meta, nil
}

// hexUint parses the hex fields used by rpm/xpak headers.
func hexUint(b []byte) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 16, 64)
	if err != nil {
		return 0
	}
	return v
}

var _ = hex.EncodeToString

// ---- ebuild (source recipe) ----

// ebuildMeta reads the metadata variables of a Gentoo .ebuild. Nothing is
// installed: a recipe is not a package, but scrab can still tell you what it is
// and which dependencies it wants.
func ebuildMeta(path string) (*Package, map[string]string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	vars := map[string]string{}
	cur := ""
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if cur != "" {
			vars[cur] += " " + strings.Trim(trimmed, `"'`)
			if strings.Contains(line, `"`) || strings.Contains(line, "'") {
				cur = ""
			}
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if key == "" || !strings.ContainsAny(key, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		val = strings.TrimPrefix(val, "\"")
		closed := strings.HasSuffix(val, "\"") && len(val) > 1
		vars[key] = strings.Trim(val, `"'`)
		if strings.HasPrefix(strings.TrimSpace(line[eq+1:]), "\"") && !closed {
			cur = key
		}
	}
	name, ver, _ := deriveFromFilename(path)
	meta := &Package{Name: name}
	setVersion(meta, ver)
	meta.Format = "ebuild"
	if d := vars["DESCRIPTION"]; d != "" {
		meta.Description = d
	}
	if h := vars["HOMEPAGE"]; h != "" {
		meta.URL = h
	}
	if l := vars["LICENSE"]; l != "" {
		meta.Licenses = splitDeps(l)
	}
	for _, key := range []string{"DEPEND", "RDEPEND", "BDEPEND"} {
		for _, d := range splitDeps(vars[key]) {
			d = strings.Trim(d, "()")
			if d == "" || strings.HasPrefix(d, "||") || strings.HasPrefix(d, "!") {
				continue
			}
			meta.Depends = append(meta.Depends, strings.TrimPrefix(d, ">="))
		}
	}
	return meta, vars
}
