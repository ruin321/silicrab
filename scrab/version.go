package main

// version.go -- rpm-style version comparison ("vercmp"), the same algorithm
// pacman/Arch use, so scrab can order 1.0beta2 < 1.0 < 1.0.1 < 1.0-2 the way
// packagers expect.

import (
	"fmt"
	"strconv"
	"strings"
)

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isAlpha(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
func isAlnum(b byte) bool { return isDigit(b) || isAlpha(b) }

// vercmp compares two pkgver strings (already stripped of epoch/pkgrel).
func vercmp(a, b string) int {
	if a == b {
		return 0
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		// skip separators
		si, sj := i, j
		for i < len(a) && !isAlnum(a[i]) {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) {
			j++
		}
		// differing separator run length decides
		if (i - si) != (j - sj) {
			if i-si < j-sj {
				return -1
			}
			return 1
		}
		if i >= len(a) || j >= len(b) {
			break
		}
		// grab a fully numeric or fully alpha segment
		var isnum bool
		pi, pj := i, j
		if isDigit(a[i]) {
			isnum = true
			for pi < len(a) && isDigit(a[pi]) {
				pi++
			}
			for pj < len(b) && isDigit(b[pj]) {
				pj++
			}
		} else {
			for pi < len(a) && isAlpha(a[pi]) {
				pi++
			}
			for pj < len(b) && isAlpha(b[pj]) {
				pj++
			}
		}
		segA := a[i:pi]
		segB := b[j:pj]
		if pj == j {
			// b has no segment here: numeric beats alpha, alpha loses to nothing
			if isnum {
				return 1
			}
			return -1
		}
		if isnum {
			segA = strings.TrimLeft(segA, "0")
			segB = strings.TrimLeft(segB, "0")
			if len(segA) != len(segB) {
				if len(segA) > len(segB) {
					return 1
				}
				return -1
			}
		}
		if segA != segB {
			if segA < segB {
				return -1
			}
			return 1
		}
		i, j = pi, pj
	}
	// one is a prefix of the other: a trailing alpha loses, trailing digits win
	restA, restB := a[i:], b[j:]
	hasAlpha := func(s string) bool {
		for k := 0; k < len(s); k++ {
			if isAlpha(s[k]) {
				return true
			}
		}
		return false
	}
	switch {
	case restA == "" && restB == "":
		return 0
	case restA == "":
		if hasAlpha(restB) {
			return 1
		}
		return -1
	case restB == "":
		if hasAlpha(restA) {
			return -1
		}
		return 1
	}
	return 0
}

// Version is an epoch:pkgver-pkgrel triple.
type Version struct {
	Epoch  int64
	PkgVer string
	PkgRel int64
	// Deb marks a version that follows Debian ordering rules: "~" sorts before
	// the empty string and the debian revision lives inside PkgVer.
	Deb bool
	// Format is the origin format of the package this version belongs to ("" or
	// "scb" for native, "deb", "rpm", ...). Comparison needs both sides: two
	// packages of the same format use that format's rules, anything cross-format
	// uses Debian ordering (see §2).
	Format string
}

func (v Version) String() string {
	s := v.PkgVer
	if v.PkgRel != 0 {
		s = fmt.Sprintf("%s-%d", v.PkgVer, v.PkgRel)
	}
	if v.Epoch > 0 {
		s = fmt.Sprintf("%d:%s", v.Epoch, s)
	}
	return s
}

// Compare returns -1/0/1 comparing epoch, then pkgver, then pkgrel.
// Debian-style versions use dpkg's ordering instead of rpm's.
func (v Version) Compare(o Version) int {
	// Same format compares with its own rules; a cross-format pair (an .scb
	// against a .deb, a .deb against a .rpm) uses Debian ordering, which is a
	// superset of the others. Ver() sets Format so no caller has to think about it.
	sameFormat := v.Format == o.Format
	deb := v.Deb || o.Deb || !sameFormat
	if sameFormat && v.Format == "rpm" && (strings.Contains(v.PkgVer, "~") || strings.Contains(o.PkgVer, "~")) {
		// rpm's own "~" ordering is Debian's; our rpmvercmp does not implement it
		deb = true
	}
	if v.Epoch != o.Epoch {
		if v.Epoch < o.Epoch {
			return -1
		}
		return 1
	}
	if deb {
		a, b := v.PkgVer, o.PkgVer
		if v.PkgRel != 0 {
			a = fmt.Sprintf("%s-%d", v.PkgVer, v.PkgRel)
		}
		if o.PkgRel != 0 {
			b = fmt.Sprintf("%s-%d", o.PkgVer, o.PkgRel)
		}
		return debVercmp(a, b)
	}
	if c := vercmp(v.PkgVer, o.PkgVer); c != 0 {
		return c
	}
	if v.PkgRel != o.PkgRel {
		if v.PkgRel < o.PkgRel {
			return -1
		}
		return 1
	}
	return 0
}

// ParseVersion parses "1:2.3-4" style strings.
func ParseVersion(s string) (Version, error) {
	v := Version{PkgRel: 1}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		var e int64
		if _, err := fmt.Sscanf(s[:i], "%d", &e); err != nil {
			return v, fmt.Errorf("bad epoch in %q", s)
		}
		v.Epoch = e
		s = s[i+1:]
	}
	if i := strings.LastIndexByte(s, '-'); i >= 0 {
		// the release must be a plain integer: "2ubuntu4" is part of the version,
		// not a release number, and %d would happily read just the "2"
		if n, err := strconv.Atoi(s[i+1:]); err == nil {
			v.PkgRel = int64(n)
			s = s[:i]
		}
	}
	v.PkgVer = s
	return v, nil
}

// DepSpec is a parsed dependency expression like "glibc>=2.38" or "www-browser".
type DepSpec struct {
	Name string
	Op   string // "", "=", ">=", "<=", ">", "<"
	Ver  string
}

func ParseDepSpec(s string) DepSpec {
	s = strings.TrimSpace(s)
	for _, op := range []string{">=", "<=", "=", ">", "<"} {
		if i := strings.Index(s, op); i > 0 {
			return DepSpec{Name: s[:i], Op: op, Ver: s[i+len(op):]}
		}
	}
	return DepSpec{Name: s}
}

func (d DepSpec) String() string {
	if d.Op == "" {
		return d.Name
	}
	return d.Name + d.Op + d.Ver
}

// looksDebian reports whether a version string carries Debian-only syntax
// (a "~" pre-release marker, or a non-numeric debian revision).
func looksDebian(v string) bool {
	if strings.ContainsRune(v, '~') {
		return true
	}
	if i := strings.LastIndexByte(v, '-'); i > 0 {
		for k := i + 1; k < len(v); k++ {
			if !isDigit(v[k]) {
				return true
			}
		}
	}
	return false
}

// Satisfies reports whether the given package version meets this dependency.
func (d DepSpec) Satisfies(gotProvVer string) bool {
	if d.Op == "" {
		return true
	}
	if gotProvVer == "" {
		return false
	}
	/*
	 * Dependency constraints always compare with dpkg's ordering. Deciding by
	 * sniffing for "~" or a debian revision misreads ordinary Debian versions
	 * such as "7.7+5build4" against "7.7+5" and invents conflicts: xkb-data
	 * declares Breaks: x11-xkb-utils (<< 7.7+5) and the jammy build is newer,
	 * not older. Debian ordering is a superset of the others (Version.Compare
	 * relies on the same fact for cross-format pairs), so it is the right rule
	 * for every constraint that arrives from a repository.
	 */
	c := debVercmp(gotProvVer, d.Ver)
	switch d.Op {
	case "=":
		return c == 0
	case ">=":
		return c >= 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	case "<":
		return c < 0
	}
	return true
}
