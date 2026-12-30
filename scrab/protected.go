package main

// protected.go -- the list of things Silicrab owns and a foreign repository is
// not allowed to hand us.
//
// Why this exists: pointing scrab at Ubuntu's archive is only useful for the
// leaf packages (editors, tools, libraries). If it happily pulled libc6, bash,
// coreutils or systemd out of Ubuntu, the "distribution" would instantly become
// a thin wrapper around Ubuntu, and bootstrapping our own versions later would
// mean fighting our own package database. So:
//
//   - a protected name is treated as satisfied during dependency solving (the
//     dependency is reported once as "provided by Silicrab itself"), and
//   - asking for one explicitly is an error unless --allow-protected is given.
//
// The list can be replaced from the config:
//
//	[options]
//	protected = ["libc6", "bash", "kernel*"]   # replaces the built-in list
//	protect_core = false                        # or switch the whole thing off

import (
	"fmt"
	"strings"
)

// protectedEntry is a pattern plus the reason it is off limits.
type protectedEntry struct {
	Pattern string
	Reason  string
}

// defaultProtected is deliberately conservative: the toolchain, the C library,
// the shell and core utilities, init, the kernel, and the package managers of
// other distributions (importing *their* package manager would be absurd).
var defaultProtected = []protectedEntry{
	// C library and its pieces
	{"glibc", "the C library is built by Silicrab"},
	{"libc6", "the C library is built by Silicrab"},
	{"libc-bin", "part of the C library"},
	{"libc-dev-bin", "part of the C library"},
	{"linux-libc-dev", "kernel headers are built by Silicrab"},
	{"musl", "the C library is built by Silicrab"},
	{"musl-dev", "part of the C library"},
	// toolchain
	{"gcc", "the toolchain is built by Silicrab"},
	{"gcc-*", "the toolchain is built by Silicrab"},
	{"g++", "the toolchain is built by Silicrab"},
	{"binutils", "the toolchain is built by Silicrab"},
	{"binutils-*", "the toolchain is built by Silicrab"},
	{"make", "the toolchain is built by Silicrab"},
	{"scrab", "that is us"},
	// shell and base utilities
	{"bash", "base system, built by Silicrab"},
	{"dash", "base system, built by Silicrab"},
	{"coreutils", "base system, built by Silicrab"},
	{"util-linux", "base system, built by Silicrab"},
	{"findutils", "base system, built by Silicrab"},
	{"sed", "base system, built by Silicrab"},
	{"grep", "base system, built by Silicrab"},
	{"gawk", "base system, built by Silicrab"},
	{"tar", "base system, built by Silicrab"},
	{"gzip", "base system, built by Silicrab"},
	{"xz*", "base system, built by Silicrab"},
	{"zstd", "base system, built by Silicrab"},
	// init and system daemons
	{"systemd", "init is built by Silicrab"},
	{"systemd-*", "init is built by Silicrab"},
	{"udev", "device management is built by Silicrab"},
	{"openrc", "init is built by Silicrab"},
	{"sysvinit*", "init is built by Silicrab"},
	{"initramfs-tools", "boot chain, built by Silicrab"},
	// kernel and boot
	{"linux-image*", "the kernel is built by Silicrab"},
	{"linux-headers*", "the kernel is built by Silicrab"},
	{"linux-*", "the kernel is built by Silicrab"},
	{"kernel*", "the kernel is built by Silicrab"},
	{"grub*", "boot loader, built by Silicrab"},
	{"efibootmgr", "boot chain, built by Silicrab"},
	// filesystem + accounts + crypto fundamentals
	{"e2fsprogs", "filesystem tools, built by Silicrab"},
	{"shadow", "account management, built by Silicrab"},
	{"passwd", "account management, built by Silicrab"},
	{"pam", "authentication, built by Silicrab"},
	{"libpam*", "authentication, built by Silicrab"},
	{"openssl", "crypto base, built by Silicrab"},
	{"libssl*", "crypto base, built by Silicrab"},
	// other distributions' package managers
	{"dpkg", "another distribution's package manager"},
	{"apt", "another distribution's package manager"},
	{"apt-*", "another distribution's package manager"},
	{"pacman*", "another distribution's package manager"},
	{"apk-tools", "another distribution's package manager"},
	{"rpm", "another distribution's package manager"},
	{"xbps", "another distribution's package manager"},
	{"xbps-*", "another distribution's package manager"},
	{"emerge", "another distribution's package manager"},
}

// matchProtected does glob-ish matching: a trailing "*" means prefix match.
func matchProtected(pattern, name string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == name
}

func (c *Config) protectedList() []protectedEntry {
	if !c.ProtectCore {
		return nil
	}
	if len(c.Protected) > 0 {
		out := make([]protectedEntry, 0, len(c.Protected))
		for _, p := range c.Protected {
			out = append(out, protectedEntry{Pattern: p, Reason: "listed in [options] protected"})
		}
		return out
	}
	return defaultProtected
}

// isProtected reports whether a package name belongs to the distribution itself.
func (c *Config) isProtected(name string) bool {
	for _, e := range c.protectedList() {
		if matchProtected(e.Pattern, name) {
			return true
		}
	}
	return false
}

// ProtectedReason explains why a name is off limits, for error messages.
func (c *Config) ProtectedReason(name string) string {
	for _, e := range c.protectedList() {
		if matchProtected(e.Pattern, name) {
			return e.Reason
		}
	}
	return ""
}

// ProtectedList returns the active patterns, for `scrab info --protected`.
func (c *Config) ProtectedList() []string {
	var out []string
	for _, e := range c.protectedList() {
		out = append(out, e.Pattern)
	}
	return out
}

func (c *Config) describeProtected() string {
	out := c.ProtectedList()
	return fmt.Sprintf("%d pattern(s): %s", len(out), strings.Join(out, " "))
}
