package main

// pkg.go -- the .scb binary package format and the scrab.toml metadata model.
//
// .scb is a gzip-compressed tar stream:
//
//	scrab.toml            package metadata (see below)
//	manifest.tsv          path \t sha256 \t mode \t size \t type \t link
//	.scrab/post_install.sh   optional hook scripts
//	.scrab/pre_install.sh
//	.scrab/pre_remove.sh
//	.scrab/post_remove.sh
//	.scrab/pre_upgrade.sh
//	.scrab/post_upgrade.sh
//	data/usr/bin/hello    payload, rooted at "/" after stripping "data/"
//
// Filename convention: <name>-<pkgver>-<pkgrel>.scb

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	metaName     = "scrab.toml"
	manifestName = "manifest.tsv"
	scriptDir    = ".scrab"
	dataPrefix   = "data/"
)

// Source describes a build-time source download.
type Source struct {
	URL      string
	Fallback []string // mirrored copies of the same file, tried in order
	SHA256   string
	Extract  bool
	Dest     string
}

// Package is a package's metadata, whether from a repo index, a .scb, or the
// local installed database.
type Package struct {
	Name        string
	Version     string
	Release     int64
	Epoch       int64
	Arch        string
	Description string
	URL         string
	Licenses    []string
	Groups      []string
	Depends     []string
	OptDepends  []string
	MakeDepends []string
	Provides    []string
	Conflicts   []string
	Replaces    []string
	Backup      []string
	// provenance of an imported package
	Origin       string   // "ubuntu/jammy/main", "local:/path/x.rpm", ...
	Adapter      string   // which adapter built this: deb, rpm, arch, ...
	ScriptPolicy string   // none | translated | preserved | translated+preserved
	Notes        string   // free-form report: translated patterns, warnings
	PreDepends   []string // debs' Pre-Depends: must be unpacked first
	RawDepends   []string // the dependency strings exactly as the origin wrote them
	// Degraded marks a package whose post-install hook/scriptlet failed. Files are
	// in place and the transaction is committed (not rolled back), exactly like
	// dpkg's "half-configured"; `scrab check` reports it.
	Degraded bool
	// Meta marks a dependency-only package: its package() is allowed to leave
	// $pkgdir empty.
	Meta         bool
	Alternatives []string // update-alternatives registrations: "prio\tlink\tpath\tgroup"
	Size         int64    // installed footprint, bytes
	PackedSize   int64    // .scb size on disk, bytes
	SHA256       string
	BuildDate    string
	Filename     string
	Sources      []Source
	// local-only fields
	Reason      string // "explicit" or "dependency"
	InstallDate string
	Scripts     []string
	RepoName    string
	LocalFile   string
	// Format is "" / "scb" for native packages and "deb" for packages imported
	// from a Debian/Ubuntu archive; it selects the version ordering rules.
	Format string
}

// Ver returns the version for comparison.
//
// One comparator for the whole system: Debian's ordering rules, which are the
// superset (the "~" pre-release marker, epoch, and a well-defined tie-break on
// non-digits). RPM's ordering differs only in corners ("^", "+1" builds) that
// do not show up in Requires in practice, and having two comparators would mean
// a dependency could be satisfied in one place and not another. The original
// version string is kept verbatim in Version/Release/Epoch so nothing is
// recomputed from a translated form.
func (p *Package) Ver() Version {
	// Deb only governs the *native vs foreign* decision inside Compare; two debs
	// compare as debs, two scbs compare with scrab's own rules.
	return Version{Epoch: p.Epoch, PkgVer: p.Version, PkgRel: p.Release, Deb: p.Format == "deb", Format: p.Format}
}

// FullName is name-version-release, or name-version for imported debs whose
// version already carries its own revision.
func (p *Package) FullName() string {
	if p.Release == 0 {
		return fmt.Sprintf("%s-%s", p.Name, p.Version)
	}
	return fmt.Sprintf("%s-%s-%d", p.Name, p.Version, p.Release)
}

// pkgToml renders metadata as a scrab.toml document.
func (p *Package) pkgToml() []byte {
	info := Toml{
		"name":         p.Name,
		"version":      p.Version,
		"release":      p.Release,
		"epoch":        p.Epoch,
		"arch":         p.Arch,
		"description":  p.Description,
		"url":          p.URL,
		"license":      strSlice(p.Licenses),
		"groups":       strSlice(p.Groups),
		"depends":      strSlice(p.Depends),
		"optdepends":   strSlice(p.OptDepends),
		"makedepends":  strSlice(p.MakeDepends),
		"provides":     strSlice(p.Provides),
		"conflicts":    strSlice(p.Conflicts),
		"replaces":     strSlice(p.Replaces),
		"backup":       strSlice(p.Backup),
		"predepends":   strSlice(p.PreDepends),
		"rawdepends":   strSlice(p.RawDepends),
		"alternatives": strSlice(p.Alternatives),
		"size":         p.Size,
	}
	if p.SHA256 != "" {
		info["sha256"] = p.SHA256
	}
	if p.PackedSize > 0 {
		info["packed_size"] = p.PackedSize
	}
	if p.BuildDate != "" {
		info["builddate"] = p.BuildDate
	}
	if p.Filename != "" {
		info["filename"] = p.Filename
	}
	if p.Degraded {
		info["degraded"] = true
	}
	if p.Meta {
		info["meta"] = true
	}
	if p.Origin != "" {
		info["origin"] = p.Origin
	}
	if p.Adapter != "" {
		info["adapter"] = p.Adapter
	}
	if p.ScriptPolicy != "" {
		info["scripts"] = p.ScriptPolicy
	}
	if p.Notes != "" {
		info["notes"] = p.Notes
	}
	if p.Format != "" {
		info["format"] = p.Format
	}
	doc := Toml{"package": info}
	if len(p.Sources) > 0 {
		var arr []any
		for _, s := range p.Sources {
			e := Toml{"url": s.URL, "extract": s.Extract}
			if len(s.Fallback) > 0 {
				e["fallback"] = s.Fallback
			}
			if s.SHA256 != "" {
				e["sha256"] = s.SHA256
			}
			if s.Dest != "" {
				e["dest"] = s.Dest
			}
			arr = append(arr, any(e))
		}
		doc["source"] = arr
	}
	if p.Reason != "" || p.InstallDate != "" || len(p.Scripts) > 0 {
		inst := Toml{}
		if p.Reason != "" {
			inst["reason"] = p.Reason
		}
		if p.InstallDate != "" {
			inst["date"] = p.InstallDate
		}
		if len(p.Scripts) > 0 {
			inst["scripts"] = strSlice(p.Scripts)
		}
		doc["install"] = inst
	}
	return EncodeTOML(doc)
}

func strSlice(s []string) []any {
	out := make([]any, 0, len(s))
	for _, v := range s {
		out = append(out, any(v))
	}
	return out
}

func parsePkgToml(data []byte) (*Package, error) {
	doc, err := ParseTOML(data)
	if err != nil {
		return nil, err
	}
	info := tsub(doc, "package")
	if len(info) == 0 {
		return nil, fmt.Errorf("%s: missing [package] table", metaName)
	}
	p := &Package{
		Name:         tstr(info, "name"),
		Version:      tstr(info, "version"),
		Release:      tint(info, "release"),
		Epoch:        tint(info, "epoch"),
		Arch:         tstr(info, "arch"),
		Description:  tstr(info, "description"),
		URL:          tstr(info, "url"),
		Licenses:     tstrs(info, "license"),
		Groups:       tstrs(info, "groups"),
		Depends:      tstrs(info, "depends"),
		OptDepends:   tstrs(info, "optdepends"),
		MakeDepends:  tstrs(info, "makedepends"),
		Provides:     tstrs(info, "provides"),
		Conflicts:    tstrs(info, "conflicts"),
		Replaces:     tstrs(info, "replaces"),
		Backup:       tstrs(info, "backup"),
		PreDepends:   tstrs(info, "predepends"),
		RawDepends:   tstrs(info, "rawdepends"),
		Degraded:     tbool(info, "degraded"),
		Meta:         tbool(info, "meta"),
		Alternatives: tstrs(info, "alternatives"),
		Origin:       tstr(info, "origin"),
		Adapter:      tstr(info, "adapter"),
		ScriptPolicy: tstr(info, "scripts"),
		Notes:        tstr(info, "notes"),
		Size:         tint(info, "size"),
		PackedSize:   tint(info, "packed_size"),
		SHA256:       tstr(info, "sha256"),
		BuildDate:    tstr(info, "builddate"),
		Filename:     tstr(info, "filename"),
		Format:       tstr(info, "format"),
	}
	if p.Release == 0 && p.Format != "deb" {
		p.Release = 1
	}
	if p.Name == "" || p.Version == "" {
		return nil, fmt.Errorf("%s: package name/version required", metaName)
	}
	for _, s := range tables(doc, "source") {
		src := Source{URL: tstr(s, "url"), Fallback: tstrs(s, "fallback"), SHA256: tstr(s, "sha256"), Extract: true, Dest: tstr(s, "dest")}
		if v, ok := s["extract"]; ok {
			if b, ok := v.(bool); ok {
				src.Extract = b
			}
		}
		if src.URL != "" {
			p.Sources = append(p.Sources, src)
		}
	}
	if inst := tsub(doc, "install"); len(inst) > 0 {
		p.Reason = tstr(inst, "reason")
		p.InstallDate = tstr(inst, "date")
		p.Scripts = tstrs(inst, "scripts")
	}
	return p, nil
}

// ManifestEntry is one installed file record.
type ManifestEntry struct {
	Path   string // absolute, e.g. /usr/bin/hello
	SHA256 string
	Mode   uint32
	Size   int64
	Type   byte // 'f' regular, 'd' directory, 'l' symlink
	Link   string
}

// Manifest is the file list of a package.
type Manifest []ManifestEntry

func (m Manifest) encode() []byte {
	var b bytes.Buffer
	for _, e := range m {
		b.WriteString(fmt.Sprintf("%s\t%s\t%o\t%d\t%c\t%s\n", e.Path, e.SHA256, e.Mode, e.Size, e.Type, e.Link))
	}
	return b.Bytes()
}

func decodeManifest(r io.Reader) (Manifest, error) {
	var m Manifest
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.SplitN(line, "\t", 6)
		if len(f) != 6 {
			return nil, fmt.Errorf("malformed manifest line: %q", line)
		}
		mode, _ := strconv.ParseUint(f[2], 8, 32)
		size, _ := strconv.ParseInt(f[3], 10, 64)
		m = append(m, ManifestEntry{
			Path:   f[0],
			SHA256: f[1],
			Mode:   uint32(mode),
			Size:   size,
			Type:   f[4][0],
			Link:   f[5],
		})
	}
	return m, sc.Err()
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ---- writing .scb ----

// PackSCB packs the staged tree at pkgdir into outfile and returns the file's
// sha256, its size on disk, and the installed payload size.
func PackSCB(pkgdir, outfile string, meta *Package, scripts map[string]string) (string, int64, int64, error) {
	var manifest Manifest
	var total int64
	err := filepath.Walk(pkgdir, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pkgdir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		abs := "/" + filepath.ToSlash(rel)
		e := ManifestEntry{Path: abs, Mode: uint32(fi.Mode().Perm())}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			e.Type = 'l'
			e.Link = target
			e.Mode = 0777
			manifest = append(manifest, e)
		case fi.IsDir():
			e.Type = 'd'
			e.SHA256 = "-"
			manifest = append(manifest, e)
		case fi.Mode().IsRegular():
			sum, size, err := hashFile(path)
			if err != nil {
				return err
			}
			e.Type = 'f'
			e.SHA256 = sum
			e.Size = size
			total += size
			manifest = append(manifest, e)
		}
		return nil
	})
	if err != nil {
		return "", 0, 0, err
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Path < manifest[j].Path })

	meta.Size = total
	meta.BuildDate = time.Now().UTC().Format(time.RFC3339)

	if err := os.MkdirAll(filepath.Dir(outfile), 0755); err != nil {
		return "", 0, 0, err
	}
	f, err := os.Create(outfile)
	if err != nil {
		return "", 0, 0, err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	gz.ModTime = time.Unix(0, 0)
	tw := tar.NewWriter(gz)

	writeMeta := func(name string, data []byte, mode int64) error {
		hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	if err := writeMeta(metaName, meta.pkgToml(), 0644); err != nil {
		return "", 0, 0, err
	}
	if err := writeMeta(manifestName, manifest.encode(), 0644); err != nil {
		return "", 0, 0, err
	}
	names := make([]string, 0, len(scripts))
	for n := range scripts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := writeMeta(scriptDir+"/"+n, []byte(scripts[n]), 0755); err != nil {
			return "", 0, 0, err
		}
	}

	err = filepath.Walk(pkgdir, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pkgdir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := dataPrefix + filepath.ToSlash(rel)
		hdr, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.ModTime = time.Unix(0, 0)
		hdr.Uid, hdr.Gid = 0, 0
		hdr.Uname, hdr.Gname = "root", "root"
		hdr.Format = tar.FormatPAX
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			hdr.Linkname = target
			hdr.Typeflag = tar.TypeSymlink
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg {
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(tw, in)
			in.Close()
			if cerr != nil {
				return cerr
			}
		}
		return nil
	})
	if err != nil {
		return "", 0, 0, err
	}
	if err := tw.Close(); err != nil {
		return "", 0, 0, err
	}
	if err := gz.Close(); err != nil {
		return "", 0, 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, 0, err
	}
	sum, size, err := hashFile(outfile)
	return sum, size, total, err
}

// ---- reading .scb ----

// SCBHeader is what we can learn about a .scb without unpacking the payload.
type SCBHeader struct {
	Meta     *Package
	Manifest Manifest
	Scripts  map[string][]byte
}

func ReadSCB(path string) (*SCBHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: not a gzip archive: %w", filepath.Base(path), err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	h := &SCBHeader{Scripts: map[string][]byte{}}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch {
		case hdr.Name == metaName:
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			p, err := parsePkgToml(b)
			if err != nil {
				return nil, err
			}
			h.Meta = p
		case hdr.Name == manifestName:
			m, err := decodeManifest(tr)
			if err != nil {
				return nil, err
			}
			h.Manifest = m
		case strings.HasPrefix(hdr.Name, scriptDir+"/"):
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			h.Scripts[strings.TrimPrefix(hdr.Name, scriptDir+"/")] = b
		}
	}
	if h.Meta == nil {
		return nil, fmt.Errorf("%s: missing %s", filepath.Base(path), metaName)
	}
	h.Meta.SHA256, h.Meta.PackedSize, _ = hashFile(path)
	h.Meta.Filename = filepath.Base(path)
	return h, nil
}

// ExtractSCB unpacks the payload into root. Every path it touches is registered
// with the transaction so a failed install can be rolled back.
func ExtractSCB(path, root string, tx *Tx, manifest Manifest) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var written []string

	want := map[string]ManifestEntry{}
	for _, e := range manifest {
		want[e.Path] = e
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return written, err
		}
		if !strings.HasPrefix(hdr.Name, dataPrefix) {
			continue
		}
		rel := strings.TrimPrefix(hdr.Name, dataPrefix)
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return written, fmt.Errorf("refusing unsafe path in package: %s", hdr.Name)
		}
		target := filepath.Join(root, rel)

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0777|0755); err != nil {
				return written, err
			}
		case tar.TypeSymlink:
			if err := tx.prepare(target); err != nil {
				return written, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return written, err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return written, err
			}
			tx.addWritten(target)
			written = append(written, "/"+rel)
		case tar.TypeReg:
			if err := tx.prepare(target); err != nil {
				return written, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return written, err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0777)
			if err != nil {
				return written, err
			}
			h := sha256.New()
			n, cerr := io.Copy(io.MultiWriter(out, h), tr)
			closeErr := out.Close()
			if cerr != nil {
				return written, cerr
			}
			if closeErr != nil {
				return written, closeErr
			}
			if e, ok := want["/"+rel]; ok && e.SHA256 != "" && e.SHA256 != "-" {
				if got := hex.EncodeToString(h.Sum(nil)); got != e.SHA256 {
					return written, fmt.Errorf("%s: payload checksum mismatch (manifest %s, archive %s)", rel, e.SHA256, got)
				}
				if e.Size != n {
					return written, fmt.Errorf("%s: payload size mismatch (manifest %d, archive %d)", rel, e.Size, n)
				}
			}
			if err := os.Chmod(target, os.FileMode(hdr.Mode)&0777); err != nil {
				return written, err
			}
			tx.addWritten(target)
			written = append(written, "/"+rel)
		}
	}
	return written, nil
}

// verifySCB re-hashes every payload member and compares it with the manifest.
func verifySCB(path string) (int, error) {
	h, err := ReadSCB(path)
	if err != nil {
		return 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	want := map[string]string{}
	for _, e := range h.Manifest {
		want[e.Path] = e.SHA256
	}
	n := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, err
		}
		if hdr.Typeflag != tar.TypeReg || !strings.HasPrefix(hdr.Name, dataPrefix) {
			continue
		}
		rel := "/" + strings.TrimPrefix(hdr.Name, dataPrefix)
		hs := sha256.New()
		if _, err := io.Copy(hs, tr); err != nil {
			return n, err
		}
		if w, ok := want[rel]; ok && w != "-" && w != "" {
			if hex.EncodeToString(hs.Sum(nil)) != w {
				return n, fmt.Errorf("%s: checksum mismatch", rel)
			}
		}
		n++
	}
	return n, nil
}
