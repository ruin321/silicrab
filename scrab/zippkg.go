package main

// zippkg.go -- eopkg (Solus) and pisi (Pisi Linux) packages.
//
// Both are zip containers holding three members:
//
//	metadata.xml      package fields
//	files.xml         the file list (used by the native tools for removal)
//	install.tar.xz    the payload
//
// There is no external tool needed: archive/zip reads the container, the payload
// goes through the same tar extractor as everything else.

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func zipImport(cfg *Config, pkg *Package, path string, f *pkgFormat) (*Package, string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	defer zr.Close()

	var metaFile, payload *zip.File
	for _, zf := range zr.File {
		base := strings.ToLower(filepath.Base(zf.Name))
		switch {
		case base == "metadata.xml":
			metaFile = zf
		case strings.HasPrefix(base, "install.tar"):
			payload = zf
		}
	}
	if payload == nil {
		return nil, "", fmt.Errorf("%s: no install.tar.* payload inside the container", filepath.Base(path))
	}

	meta := *pkg
	if metaFile != nil {
		rc, err := metaFile.Open()
		if err != nil {
			return nil, "", err
		}
		body, err := io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		if err != nil {
			return nil, "", err
		}
		tm := &tarMeta{fields: map[string]string{}}
		parseMetadataXML(string(body), tm)
		if n := tm.first("pkgname"); n != "" {
			meta.Name = n
		}
		if v := tm.first("pkgver"); v != "" {
			setVersion(&meta, v)
		}
		if d := tm.first("summary", "description"); d != "" {
			meta.Description = d
		}
		if u := tm.first("homepage"); u != "" {
			meta.URL = u
		}
		if l := tm.first("license"); l != "" {
			meta.Licenses = []string{l}
		}
		if a := tm.first("arch"); a != "" {
			meta.Arch = a
		}
	}
	meta.Format = f.Name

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

	// spill the payload member to disk so the shared decompressor can sniff it
	tmpName := "install.tar." + filepath.Ext(payload.Name)
	if filepath.Ext(payload.Name) == "" {
		tmpName = payload.Name
	}
	tmp := filepath.Join(work, tmpName)
	out, err := os.Create(tmp)
	if err != nil {
		return nil, "", err
	}
	rc, err := payload.Open()
	if err != nil {
		out.Close()
		return nil, "", err
	}
	if _, err := io.Copy(out, rc); err != nil {
		rc.Close()
		out.Close()
		return nil, "", err
	}
	rc.Close()
	out.Close()

	dr, err := openCompressed(tmp)
	if err != nil {
		return nil, "", err
	}
	tr := tar.NewReader(bufio.NewReaderSize(dr, 1<<20))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			dr.Close()
			return nil, "", fmt.Errorf("%s: payload: %w", filepath.Base(path), err)
		}
		name := strings.TrimPrefix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "" || name == "." {
			continue
		}
		if err := writeTarEntry(tr, pkgdir, name, h); err != nil {
			dr.Close()
			return nil, "", err
		}
	}
	dr.Close()

	outSCB, err := packStage(cfg, &meta, pkgdir, nil)
	if err != nil {
		return nil, "", err
	}
	return &meta, outSCB, nil
}
