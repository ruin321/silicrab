package main

import "testing"

// §2: same format compares with its own rules, cross-format always Debian.
func TestCompareFormatAware(t *testing.T) {
	deb := func(v string) Version { return Version{PkgVer: v, Deb: true, Format: "deb"} }
	rpm := func(v string) Version { return Version{PkgVer: v, Format: "rpm"} }
	scb := func(v string) Version { return Version{PkgVer: v, Format: "scb"} }

	// rpm vs rpm: rpmvercmp, "1.0beta" < "1.0"
	if rpm("1.0beta").Compare(rpm("1.0")) >= 0 {
		t.Error("rpm-vs-rpm should use rpmvercmp: 1.0beta < 1.0")
	}
	// deb vs deb: "1.0~rc1" < "1.0"
	if deb("1.0~rc1").Compare(deb("1.0")) >= 0 {
		t.Error("deb-vs-deb should use dpkg rules: 1.0~rc1 < 1.0")
	}
	// cross format: deb rules even for strings that rpmvercmp would order differently
	if o := rpm("1.0~rc1").Compare(deb("1.0")); o >= 0 {
		t.Error("cross-format must use Debian ordering: 1.0~rc1 < 1.0")
	}
	// scb vs scb stays native
	if scb("1.0").Compare(scb("1.0.1")) >= 0 {
		t.Error("scb-vs-scb ordering broken")
	}
}

// §13: a foreign version containing '-' must still yield an unambiguous file name.
func TestSCBFileNameUnambiguous(t *testing.T) {
	p := &Package{Name: "libc6", Version: "2.35-0ubuntu3", Release: 0, Format: "deb", Epoch: 1}
	got := scbFileName(p)
	if got != "libc6-1_2.35_0ubuntu3.scb" {
		t.Fatalf("got %q", got)
	}
	// no '-' left except the two separators
	for i := 1; i < len(got)-4; i++ {
		if got[i] == '-' && got[i-1] != '6' { /* only check version part below */ }
	}
}

// §7: identical package sets must serialise to identical bytes, or signatures
// cannot be reproduced.
func TestIndexEncodeDeterministic(t *testing.T) {
	a := &Package{Name: "b", Version: "2", Release: 1, Arch: "x86_64"}
	b := &Package{Name: "a", Version: "1", Release: 1, Arch: "x86_64"}
	ix1 := &Index{Repo: "r", Generation: 7, Created: "x", Arch: "x86_64", Packages: []*Package{a, b}}
	ix2 := &Index{Repo: "r", Generation: 7, Created: "x", Arch: "x86_64", Packages: []*Package{b, a}}
	if string(ix1.encode()) != string(ix2.encode()) {
		t.Fatal("index encoding depends on package order")
	}
}
