package main

// arch.go -- sync an Arch Linux repository without pacman.
//
// Arch publishes one SQLite-ish database per repository, but the file served as
// core.db / extra.db is a gzipped tar whose members are one directory per
// package, each holding a `desc` file of %KEY% sections:
//
//	pkgname-version-rel/
//	    desc        <- %FILENAME%, %NAME%, %VERSION%, %DEPENDS%, %SHA256SUM%, ...
//	    files       <- the file list (not needed: the .pkg.tar.zst has it)
//
// So a sync is: fetch <mirror>/<repo>/os/<arch>/<repo>.db for every configured
// sub-repo, walk the tar, turn each `desc` into a Package, and hand the result
// to the same scrab-index writer the deb path uses. Package payloads stay
// remote: %FILENAME% is a path relative to the mirror root, which is exactly
// what the downloader joins with the repository URL.

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// IsArch reports whether this repository speaks the Arch layout.
func (r Repo) IsArch() bool { return strings.EqualFold(r.Type, "arch") }

// archArchOf maps scrab's architecture names onto Arch's own spellings.
func archArchOf(a string) string {
	switch strings.ToLower(a) {
	case "", "x86_64", "amd64":
		return "x86_64"
	case "aarch64", "arm64":
		return "aarch64"
	case "i686", "i386":
		return "i686"
	case "armv7h", "armv7", "armhf":
		return "armv7h"
	}
	return a
}

// archSubRepos returns the repositories to read inside the mirror. Arch's own
// layout has core/extra (and multilib); a mirror that carries only some of them
// is handled by skipping what 404s.
func archSubRepos(r Repo) []string {
	c := strings.TrimSpace(r.Component)
	if c == "" {
		return []string{"core", "extra"}
	}
	var out []string
	for _, f := range strings.FieldsFunc(c, func(r rune) bool { return r == ',' || r == ' ' || r == '+' }) {
		if f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []string{"core", "extra"}
	}
	return out
}

func syncArchRepo(cfg *Config, r Repo) (*Index, error) {
	arch := archArchOf(cfg.Arch)
	base := strings.TrimRight(r.URL, "/")
	dir := filepath.Join(cfg.SyncDir(), r.Name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}

	var pkgs []*Package
	ok := 0
	for _, sub := range archSubRepos(r) {
		rel := sub + "/os/" + arch + "/" + sub + ".db"
		dst := filepath.Join(dir, sub+".db")
		if err := fetchTo(base+"/"+rel, dst); err != nil {
			if ok == 0 {
				return nil, fmt.Errorf("%s: cannot fetch %s: %v", r.Name, rel, err)
			}
			warn("%s: skipping %s: %v", r.Name, rel, err)
			continue
		}
		list, err := parseArchDB(dst, r.Name, sub, arch)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", r.Name, rel, err)
		}
		info("%s: %d package(s) from %s/os/%s", r.Name, len(list), sub, arch)
		pkgs = append(pkgs, list...)
		ok++
	}
	if ok == 0 {
		return nil, fmt.Errorf("%s: no usable %s/<repo>/os/%s database", r.Name, r.URL, arch)
	}
	return &Index{
		Repo:       r.Name,
		Generation: time.Now().Unix(),
		Created:    nowRFC3339(),
		Arch:       arch,
		Packages:   pkgs,
	}, nil
}

// parseArchDB walks one .db tarball and turns every desc member into a Package.
func parseArchDB(path, repoName, sub, arch string) ([]*Package, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Arch serves the database gzipped even under the plain .db name. Some
	// mirrors copy it uncompressed, so sniff the magic instead of assuming.
	var r io.Reader = f
	if magic, err := peek2(f); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	} else if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	tr := tar.NewReader(r)
	var out []*Package
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Name != "desc" && !strings.HasSuffix(hdr.Name, "/desc") {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return nil, err
		}
		if p := archPackageFromDesc(body, repoName, sub, arch); p != nil {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no desc entries found (is this really an Arch database?)")
	}
	return out, nil
}

func peek2(f *os.File) ([2]byte, error) {
	var b [2]byte
	n, err := f.Read(b[:])
	if err != nil && n < 2 {
		return b, err
	}
	return b, nil
}

// archDescFields splits a desc file into %KEY% -> lines.
func archDescFields(data []byte) map[string][]string {
	out := map[string][]string{}
	cur := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if len(line) > 2 && line[0] == '%' && line[len(line)-1] == '%' {
			cur = strings.ToUpper(line[1 : len(line)-1])
			continue
		}
		if cur == "" {
			continue
		}
		out[cur] = append(out[cur], line)
	}
	return out
}

func archFirst(m map[string][]string, key string) string {
	if v := m[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func archPackageFromDesc(data []byte, repoName, sub, arch string) *Package {
	f := archDescFields(data)
	name := archFirst(f, "NAME")
	if name == "" {
		return nil
	}
	epoch, ver := splitDebEpoch(archFirst(f, "VERSION"))
	rel := int64(0)
	if i := strings.LastIndexByte(ver, '-'); i > 0 {
		// Arch versions are <pkgver>-<pkgrel>; pkgrel is usually an integer, and
		// when it is, keeping it separate lets it compare against the imported
		// package metadata, which reads PKGINFO's pkgver/pkgrel the same way.
		if n, err := strconv.ParseInt(ver[i+1:], 10, 64); err == nil {
			ver, rel = ver[:i], n
		}
	}
	p := &Package{
		Name:        name,
		Version:     ver,
		Release:     rel,
		Epoch:       epoch,
		Arch:        archFirst(f, "ARCH"),
		Description: archFirst(f, "DESC"),
		URL:         archFirst(f, "URL"),
		// desc's %FILENAME% is relative to <repo>/os/<arch>/, while the
		// downloader joins Filename onto the mirror root (the same convention
		// deb's pool paths already follow), so make it the full relative path.
		Filename:    strings.TrimPrefix(sub+"/os/"+arch+"/"+archFirst(f, "FILENAME"), "/"),
		SHA256:      archFirst(f, "SHA256SUM"),
		Licenses:    f["LICENSE"],
		Groups:      f["GROUPS"],
		Depends:     f["DEPENDS"],
		OptDepends:  f["OPTDEPENDS"],
		MakeDepends: f["MAKEDEPENDS"],
		Provides:    f["PROVIDES"],
		Conflicts:   f["CONFLICTS"],
		Replaces:    f["REPLACES"],
		Backup:      f["BACKUP"],
		Format:      "arch",
		Adapter:     "arch",
		Origin:      repoName + "/" + sub,
	}
	if s := archFirst(f, "CSIZE"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			p.PackedSize = n
		}
	}
	if s := archFirst(f, "ISIZE"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			p.Size = n
		}
	}
	return p
}
