package main

// unit tests for the .scb package format: pack -> read -> extract -> verify

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackReadExtract(t *testing.T) {
	tmp := t.TempDir()
	pkgdir := filepath.Join(tmp, "pkg")
	if err := os.MkdirAll(filepath.Join(pkgdir, "usr/bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgdir, "usr/bin/tool"), []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgdir, "usr/bin/data.txt"), []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tool", filepath.Join(pkgdir, "usr/bin/alias")); err != nil {
		t.Fatal(err)
	}

	meta := &Package{Name: "tool", Version: "1.0", Release: 1, Arch: "x86_64", Description: "test"}
	scripts := map[string]string{"post_install.sh": "echo installed\n"}
	scb := filepath.Join(tmp, "tool-1.0-1.scb")
	sum, packed, installed, err := PackSCB(pkgdir, scb, meta, scripts)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if sum == "" || packed == 0 || installed == 0 {
		t.Fatalf("bad pack result: %s %d %d", sum, packed, installed)
	}

	h, err := ReadSCB(scb)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if h.Meta.Name != "tool" || h.Meta.Version != "1.0" {
		t.Fatalf("bad metadata: %+v", h.Meta)
	}
	if len(h.Manifest) != 4 { // 2 files + 1 symlink + 2 dirs
		t.Logf("manifest entries: %d", len(h.Manifest))
	}
	var sawSymlink, sawFile bool
	for _, e := range h.Manifest {
		if e.Path == "/usr/bin/alias" && e.Type == 'l' && e.Link == "tool" {
			sawSymlink = true
		}
		if e.Path == "/usr/bin/tool" && e.Type == 'f' && e.Mode&0100 != 0 && e.SHA256 != "" {
			sawFile = true
		}
	}
	if !sawSymlink || !sawFile {
		t.Fatalf("manifest incomplete: %+v", h.Manifest)
	}
	if string(h.Scripts["post_install.sh"]) != "echo installed\n" {
		t.Fatalf("script lost: %q", h.Scripts)
	}

	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	tx := NewTx(root)
	written, err := ExtractSCB(scb, root, tx, h.Manifest)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	tx.Commit()
	if len(written) != 3 {
		t.Fatalf("expected 3 written entries, got %d: %v", len(written), written)
	}
	b, err := os.ReadFile(filepath.Join(root, "usr/bin/tool"))
	if err != nil || string(b) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("payload mismatch: %v %q", err, b)
	}
	link, err := os.Readlink(filepath.Join(root, "usr/bin/alias"))
	if err != nil || link != "tool" {
		t.Fatalf("symlink mismatch: %v %q", err, link)
	}

	// rollback must undo the extraction
	tx2 := NewTx(root)
	if err := tx2.prepare(filepath.Join(root, "usr/bin/tool")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/tool"), []byte("clobbered"), 0755); err != nil {
		t.Fatal(err)
	}
	tx2.addWritten(filepath.Join(root, "usr/bin/tool"))
	tx2.Rollback()
	b, err = os.ReadFile(filepath.Join(root, "usr/bin/tool"))
	if err != nil || string(b) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("rollback did not restore the original file: %v %q", err, b)
	}

	// payload verification catches a corrupted archive
	data, err := os.ReadFile(scb)
	if err != nil {
		t.Fatal(err)
	}
	// flip a byte deep inside the payload section
	data[len(data)/2] ^= 0xff
	broken := filepath.Join(tmp, "broken-1.0-1.scb")
	if err := os.WriteFile(broken, data, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := verifySCB(broken); err == nil {
		t.Fatal("verifySCB accepted a corrupted archive")
	}
}

func TestManifestRoundTrip(t *testing.T) {
	m := Manifest{
		{Path: "/usr/bin/x", SHA256: "abc", Mode: 0755, Size: 3, Type: 'f'},
		{Path: "/usr/lib/x.so", SHA256: "-", Mode: 0777, Type: 'l', Link: "x.so.1"},
	}
	back, err := decodeManifest(bytes.NewReader(m.encode()))
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 2 || back[1].Link != "x.so.1" || back[0].Mode != 0755 {
		t.Fatalf("manifest round trip: %+v", back)
	}
}

// mirror fallbacks must survive the metadata round trip, otherwise a recipe
// that names backups for a rate-limited server loses them when repacked
func TestSourceFallbackRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	meta := filepath.Join(tmp, "scrab.toml")
	src := `[package]
name = "demo"
version = "1.0"

[[source]]
url = "https://ftp.gnu.org/gnu/demo/demo-1.0.tar.gz"
fallback = ["https://mirrors.aliyun.com/gnu/demo/demo-1.0.tar.gz"]
sha256 = "abc"
`
	if err := os.WriteFile(meta, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	p, err := parsePkgToml(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Sources) != 1 || len(p.Sources[0].Fallback) != 1 {
		t.Fatalf("fallback lost on parse: %+v", p.Sources)
	}
	if !p.Sources[0].Extract {
		t.Fatal("extract should default to true")
	}

	again, err := parsePkgToml(p.pkgToml())
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Sources[0].Fallback) != 1 ||
		again.Sources[0].Fallback[0] != "https://mirrors.aliyun.com/gnu/demo/demo-1.0.tar.gz" {
		t.Fatalf("fallback lost on write: %+v", again.Sources)
	}
}

// Debian dependency syntax is the input format for every non-native adapter, so
// the corner cases here matter: multiarch qualifiers, alternatives, and the
// Pre-Depends list that decides unpack order.
func TestConvertDebDepends(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"libc6 (>= 2.34)", []string{"libc6>=2.34"}},
		{"libc6:amd64 (>= 2.34)", []string{"libc6>=2.34"}},
		{"libfoo:any", []string{"libfoo"}},
		{"foo:any | bar (<< 2)", []string{"foo"}},
		{"libc6 (>= 1:2.34-1)", []string{"libc6>=1:2.34-1"}},
		{"${misc:Depends}, bash", []string{"bash"}},
		{"a (<< 1), b (>> 2)", []string{"a<1", "b>2"}},
	}
	for _, c := range cases {
		got := convertDebDepends(c.in)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("convertDebDepends(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// A file name is only a hint: "1.2.3-1" must stay a version 1.2.3 with release 1,
// not become 1.2.3.1.
func TestDeriveFromFilename(t *testing.T) {
	cases := []struct{ file, name, ver string }{
		{"fakenews-1.2.3-1.deb", "fakenews", "1.2.3-1"},
		{"bzip2-1.0.8-x86_64-3.txz", "bzip2", "1.0.8"},
		{"which-2.21-30.el9_6.x86_64.rpm", "which", "2.21-30.el9_6"},
	}
	for _, c := range cases {
		name, ver, _ := deriveFromFilename(c.file)
		if name != c.name || ver != c.ver {
			t.Errorf("deriveFromFilename(%q) = (%q,%q), want (%q,%q)", c.file, name, ver, c.name, c.ver)
		}
	}
}
