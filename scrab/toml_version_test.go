package main

// unit tests for version comparison and TOML round-tripping

import "testing"

func TestVercmp(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0},
		{"1.0", "1.1", -1},
		{"1.1", "1.0", 1},
		{"1.0", "1.0.1", -1},
		{"1.0.1", "1.0", 1},
		{"1.0beta", "1.0", -1},
		{"1.0", "1.0beta", 1},
		{"1.0rc1", "1.0", -1},
		{"10", "9", 1},
		{"2.12.2", "2.13", -1},
		{"1.0.0", "1.0", 1},
		{"foo", "bar", 1},
		{"1_0", "1.0", 0},
	}
	for _, c := range cases {
		if got := vercmp(c.a, c.b); got != c.want {
			t.Errorf("vercmp(%q,%q)=%d, want %d", c.a, c.b, got, c.want)
		}
		if got := vercmp(c.b, c.a); got != -c.want {
			t.Errorf("vercmp(%q,%q)=%d, want %d (symmetry)", c.b, c.a, got, -c.want)
		}
	}
}

func TestVersionCompareWithEpochAndRel(t *testing.T) {
	a := Version{Epoch: 0, PkgVer: "1.0", PkgRel: 1}
	b := Version{Epoch: 0, PkgVer: "1.0", PkgRel: 2}
	if a.Compare(b) != -1 || b.Compare(a) != 1 {
		t.Fatal("pkgrel must break ties")
	}
	c := Version{Epoch: 2, PkgVer: "0.1", PkgRel: 1}
	if c.Compare(b) != 1 {
		t.Fatal("epoch must dominate pkgver")
	}
	if got := a.String(); got != "1.0-1" {
		t.Fatalf("String()=%q", got)
	}
	if got := c.String(); got != "2:0.1-1" {
		t.Fatalf("String()=%q", got)
	}
}

func TestDepSpec(t *testing.T) {
	d := ParseDepSpec("glibc>=2.38")
	if d.Name != "glibc" || d.Op != ">=" || d.Ver != "2.38" {
		t.Fatalf("parsed %+v", d)
	}
	if !d.Satisfies("2.39") || d.Satisfies("2.37") {
		t.Fatal("version constraint not honoured")
	}
	if !ParseDepSpec("bash").Satisfies("") {
		t.Fatal("unversioned dependency must match")
	}
	if d.String() != "glibc>=2.38" {
		t.Fatalf("String()=%q", d.String())
	}
}

func TestTomlRoundTrip(t *testing.T) {
	src := `
# comment
[package]
name = "hello"
version = "2.12.2"
release = 1
license = ["GPL-3.0-or-later", "MIT"]
literal = 'no \escapes here'

[[source]]
url = "https://example.org/a.tar.gz"
extract = true

[[source]]
url = "https://example.org/b.tar.gz"
extract = false

[install]
reason = "explicit"
`
	doc, err := ParseTOML([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg := tsub(doc, "package")
	if tstr(pkg, "name") != "hello" || tint(pkg, "release") != 1 {
		t.Fatalf("bad scalars: %+v", pkg)
	}
	if lic := tstrs(pkg, "license"); len(lic) != 2 || lic[0] != "GPL-3.0-or-later" {
		t.Fatalf("bad array: %v", lic)
	}
	if tstr(pkg, "literal") != `no \escapes here` {
		t.Fatalf("literal string mangled: %q", tstr(pkg, "literal"))
	}
	if srcs := tables(doc, "source"); len(srcs) != 2 || tbool(srcs[1], "extract") {
		t.Fatalf("bad table array: %+v", srcs)
	}
	if tsub(doc, "install")["reason"] != "explicit" {
		t.Fatal("missing install.reason")
	}

	// encode and parse again: the model must be stable
	enc := EncodeTOML(doc)
	doc2, err := ParseTOML(enc)
	if err != nil {
		t.Fatalf("reparse: %v\n%s", err, enc)
	}
	pkg2 := tsub(doc2, "package")
	if tstr(pkg2, "name") != "hello" {
		t.Fatalf("round trip lost name: %s", enc)
	}
	if srcs := tables(doc2, "source"); len(srcs) != 2 {
		t.Fatalf("round trip lost sources: %s", enc)
	}
	if tstrs(pkg2, "license")[1] != "MIT" {
		t.Fatalf("round trip lost array element: %s", enc)
	}
}

func TestTomlMultiline(t *testing.T) {
	src := `
[a]
script = """
line one
line "two"
"""
`
	doc, err := ParseTOML([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "line one\nline \"two\"\n"
	if got := tstr(tsub(doc, "a"), "script"); got != want {
		t.Fatalf("multiline got %q want %q", got, want)
	}
}
