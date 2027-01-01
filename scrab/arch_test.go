package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// A desc file copied in shape from a real Arch database entry: %KEY% sections
// above the values they describe, one value per line.
const sampleDesc = `%FILENAME%
tree-2.3.2-1-x86_64.pkg.tar.zst

%NAME%
tree

%BASE%
tree

%VERSION%
1:2.3.2-1

%DESC%
A directory listing program showing a depth indented list of files

%CSIZE%
44561

%ISIZE%
96256

%SHA256SUM%
8a6230468cc31a2c984a41c092035dd16bf97e737ec3241490724a5419903739

%URL%
https://gitlab.com/OldManProgrammer/unix-tree

%LICENSE%
GPL-2.0-or-later

%ARCH%
x86_64

%DEPENDS%
glibc
ncurses

%GROUPS%
base
`

func writeSampleDB(t *testing.T, dir string, descs map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, "core.db")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, desc := range descs {
		body := []byte(desc)
		if err := tw.WriteHeader(&tar.Header{
			Name: name + "/desc", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseArchDBFields(t *testing.T) {
	dir := t.TempDir()
	path := writeSampleDB(t, dir, map[string]string{"tree": sampleDesc})

	pkgs, err := parseArchDB(path, "archlinux", "extra", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("want 1 package, got %d", len(pkgs))
	}
	p := pkgs[0]
	if p.Name != "tree" {
		t.Errorf("name = %q", p.Name)
	}
	// 1:2.3.2-1 splits three ways: epoch 1, version 2.3.2, release 1.
	if p.Epoch != 1 || p.Version != "2.3.2" || p.Release != 1 {
		t.Errorf("version split = %d:%s-%d, want 1:2.3.2-1", p.Epoch, p.Version, p.Release)
	}
	if p.Arch != "x86_64" || p.Format != "arch" || p.Adapter != "arch" {
		t.Errorf("arch/format = %q/%q", p.Arch, p.Format)
	}
	// The downloader joins Filename onto the mirror root, so it has to carry the
	// repo/os/arch prefix the desc file leaves implicit.
	if want := "extra/os/x86_64/tree-2.3.2-1-x86_64.pkg.tar.zst"; p.Filename != want {
		t.Errorf("filename = %q, want %q", p.Filename, want)
	}
	if len(p.Depends) != 2 || p.Depends[0] != "glibc" || p.Depends[1] != "ncurses" {
		t.Errorf("depends = %v", p.Depends)
	}
	if p.PackedSize != 44561 || p.Size != 96256 {
		t.Errorf("sizes = %d/%d", p.PackedSize, p.Size)
	}
	if p.Origin != "archlinux/extra" {
		t.Errorf("origin = %q", p.Origin)
	}
	if p.Description == "" || p.URL == "" || len(p.Licenses) != 1 || len(p.Groups) != 1 {
		t.Errorf("metadata incomplete: %+v", p)
	}
}

// Mirrors ship the database gzipped under a plain .db name, but a copy that is
// not compressed must not be mistaken for garbage either.
func TestParseArchDBUncompressed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core-raw.db")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(sampleDesc)
	if err := tw.WriteHeader(&tar.Header{Name: "tree/desc", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write(body)
	tw.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	pkgs, err := parseArchDB(path, "archlinux", "core", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || pkgs[0].Filename != "core/os/x86_64/tree-2.3.2-1-x86_64.pkg.tar.zst" {
		t.Fatalf("unexpected: %+v", pkgs)
	}
}

func TestArchSubRepos(t *testing.T) {
	cases := map[string][]string{
		"":               {"core", "extra"},
		"core":           {"core"},
		"core,extra":     {"core", "extra"},
		"core extra multilib": {"core", "extra", "multilib"},
	}
	for in, want := range cases {
		got := archSubRepos(Repo{Component: in})
		if len(got) != len(want) {
			t.Fatalf("%q -> %v, want %v", in, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%q -> %v, want %v", in, got, want)
			}
		}
	}
}

func TestArchArchOf(t *testing.T) {
	cases := map[string]string{
		"": "x86_64", "amd64": "x86_64", "arm64": "aarch64", "armhf": "armv7h", "i386": "i686",
	}
	for in, want := range cases {
		if got := archArchOf(in); got != want {
			t.Errorf("archArchOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// `scrab info glibc` must find the package that provides it; dependency
// solving already understood Provides, and info has to agree with it.
func TestLocalDBProvider(t *testing.T) {
	db := &LocalDB{
		pkgs: map[string]*InstalledPkg{},
		owners: map[string]string{},
	}
	db.pkgs["silicrab-libc"] = &InstalledPkg{Pkg: &Package{
		Name: "silicrab-libc", Version: "2.39", Release: 1,
		Provides: []string{"glibc=2.39", "libc6=2.39"},
	}}
	db.pkgs["tree"] = &InstalledPkg{Pkg: &Package{Name: "tree", Version: "2.3.2", Release: 1}}

	ip, pr, ok := db.Provider("glibc")
	if !ok || ip.Pkg.Name != "silicrab-libc" || pr != "glibc=2.39" {
		t.Fatalf("Provider(glibc) = %v %q %v", ip, pr, ok)
	}
	if _, _, ok := db.Provider("libc6"); !ok {
		t.Fatal("Provider(libc6) did not resolve")
	}
	// an exact package name wins over anything that only provides it
	if ip, pr, ok := db.Provider("tree"); !ok || pr != "" || ip.Pkg.Name != "tree" {
		t.Fatalf("Provider(tree) = %v %q %v", ip, pr, ok)
	}
	if _, _, ok := db.Provider("nope"); ok {
		t.Fatal("Provider(nope) resolved something")
	}
}
