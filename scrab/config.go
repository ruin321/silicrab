package main

// config.go -- /etc/scrab/scrab.toml, repository list handling.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	defaultDBPath   = "/var/lib/scrab"
	defaultCacheDir = "/var/cache/scrab"
	defaultConfPath = "/etc/scrab/scrab.toml"
	trustedDir      = "/etc/scrab/trusted.d"
)

type Repo struct {
	Name      string
	URL       string
	Priority  int
	Type      string // "" or "scrab" = our own index; "deb" = Debian/Ubuntu archive; "arch" = Arch mirror
	Suite     string // deb: jammy / bookworm / stable
	Component string // deb: main / universe
	Keyring   string // deb: OpenPGP keyring used to verify InRelease
}

// IsDeb reports whether this repository speaks the Debian archive layout.
func (r Repo) IsDeb() bool { return strings.EqualFold(r.Type, "deb") }

type Config struct {
	Root              string // install root, "" means "/"
	ConfigPath        string
	Arch              string
	DBPath            string
	Cachedir          string
	Jobs              int
	RequireSignature  bool
	Repos             []Repo
	Protected         []string // core components the distro owns; never imported
	AllowProtected    bool     // --allow-protected
	ProtectCore       bool     // false disables the whole protected mechanism
	FromRepo          string   // --from <repo>: install only from this source
	RunForeignScripts bool
	// AllowDowngradeIndex permits syncing an index whose generation is lower than
	// the cached one (normally refused: that is how a replay attack looks).
	AllowDowngradeIndex bool
	// AllowForeignScriptsInRoot lets a non-root run execute foreign maintainer
	// scripts against an alternate root. They run on the host; off by default.
	AllowForeignScriptsInRoot bool // --run-foreign-scripts: execute preserved originals (under shims)
	raw                       string

	// runtime switches set from the command line
	NoScripts bool
	Noconfirm bool
	Verbose   bool
	Force     bool
	AsDeps    bool
}

func defaultConfText() string {
	return `# /etc/scrab/scrab.toml -- Scrab Package Manager configuration
[options]
# CPU architecture of this system, used for repository and package selection.
arch = "x86_64"
# Require a valid signature on every scrab-index before using a repository.
require_signature = true
# Core components (glibc, bash, coreutils, the kernel, ...) are built by
# Silicrab itself. A foreign repository may not supply them; set this to false
# if you are using scrab as a normal package manager on another distro.
protect_core = true
# protected = ["libc6", "bash", "kernel*"]   # replaces the built-in list
# Parallel build jobs used by "scrab build".
jobs = 1

# Repositories are searched in the order they appear here; the first one that
# provides a package wins. Nothing is configured by default -- add what you use:
#
#   scrab repo add official https://repo.silicrab.org/official
#   scrab repo add ubuntu https://mirrors.aliyun.com/ubuntu --type deb \
#       --suite jammy --component main \
#       --keyring /usr/share/keyrings/ubuntu-archive-keyring.gpg
#
# [[repo]]
# name = "official"
# url  = "https://repo.silicrab.org/official"
`
}

// Path joins an absolute system path onto the install root.
func (c *Config) Path(p string) string {
	if c.Root == "" || c.Root == "/" {
		return p
	}
	return filepath.Join(c.Root, p)
}

func (c *Config) DBDir() string    { return c.Path(c.DBPath) }
func (c *Config) LocalDir() string { return filepath.Join(c.DBDir(), "local") }
func (c *Config) SyncDir() string  { return filepath.Join(c.DBDir(), "sync") }

// setLocalURLRoot keeps local repository URLs resolving inside the target root.
func (c *Config) setLocalURLRoot() {
	if c.Root == "" || c.Root == "/" {
		localURLRoot = "/"
		return
	}
	localURLRoot = filepath.Clean(c.Root)
}

func (c *Config) PkgCacheDir() string { return filepath.Join(c.Path(c.Cachedir), "pkgs") }
func (c *Config) SrcCacheDir() string { return filepath.Join(c.Path(c.Cachedir), "src") }
func (c *Config) BuildDir() string    { return filepath.Join(c.Path(c.Cachedir), "build") }
func (c *Config) KeyDir() string      { return c.Path(trustedDir) }

func hostArch() string {
	switch a := archOfHost(); a {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "386":
		return "i686"
	default:
		return a
	}
}

// LoadConfig reads the scrab configuration for a given root, creating a default
// file when none exists and the root is writable.
func LoadConfig(root, path string) (*Config, error) {
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	localURLRoot = root
	if path == "" {
		path = filepath.Join(root, "etc/scrab/scrab.toml")
	}
	cfg := &Config{
		Root:              root,
		ConfigPath:        path,
		Arch:              hostArch(),
		DBPath:            defaultDBPath,
		Cachedir:          defaultCacheDir,
		Jobs:              1,
		RequireSignature:  true,
		ProtectCore:       true,
		RunForeignScripts: true, // a foreign package should really install, scripts included
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		// No config yet. Create the default one when we may write there;
		// otherwise fall back to the built-in defaults in memory so that
		// read-only operations (keygen, mkrepo, build) still work.
		data = []byte(defaultConfText())
		if werr := os.MkdirAll(filepath.Dir(path), 0755); werr == nil {
			_ = os.WriteFile(path, data, 0644)
		}
	}
	cfg.raw = string(data)
	doc, err := ParseTOML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	opts := tsub(doc, "options")
	if a := tstr(opts, "arch"); a != "" {
		cfg.Arch = a
	}
	if d := tstr(opts, "dbpath"); d != "" {
		cfg.DBPath = d
	}
	if d := tstr(opts, "cachedir"); d != "" {
		cfg.Cachedir = d
	}
	if j := tint(opts, "jobs"); j > 0 {
		cfg.Jobs = int(j)
	}
	if v, ok := opts["require_signature"]; ok {
		if b, ok := v.(bool); ok {
			cfg.RequireSignature = b
		}
	}
	if v, ok := opts["protect_core"]; ok {
		if b, ok := v.(bool); ok {
			cfg.ProtectCore = b
		}
	}
	if v, ok := opts["protected"]; ok {
		if arr, ok := v.([]any); ok {
			cfg.Protected = nil
			for _, x := range arr {
				if str, ok := x.(string); ok {
					cfg.Protected = append(cfg.Protected, str)
				}
			}
		}
	}
	for i, r := range tables(doc, "repo") {
		name := tstr(r, "name")
		url := tstr(r, "url")
		if name == "" || url == "" {
			continue
		}
		rp := Repo{
			Name:      name,
			URL:       url,
			Priority:  i,
			Type:      tstr(r, "type"),
			Suite:     tstr(r, "suite"),
			Component: tstr(r, "component"),
			Keyring:   tstr(r, "keyring"),
		}
		cfg.Repos = append(cfg.Repos, rp)
	}
	return cfg, nil
}

func (c *Config) RepoByName(name string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return Repo{}, false
}

// AddRepo appends (or updates) a [[repo]] block, preserving the rest of the file
// byte for byte so hand-written comments survive.
func AddRepo(cfgPath string, r Repo) error {
	data, err := os.ReadFile(cfgPath)
	text := string(data)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err != nil {
		text = defaultConfText()
	}
	block := repoBlock(r)
	blocks := splitRepos(text)
	replaced := false
	var out []string
	for _, b := range blocks {
		if strings.Contains(b, fmt.Sprintf(`name = %q`, r.Name)) || strings.Contains(b, fmt.Sprintf("name = \"%s\"", r.Name)) {
			out = append(out, block)
			replaced = true
		} else {
			out = append(out, b)
		}
	}
	text = strings.Join(out, "")
	if !replaced {
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += "\n" + block
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0755); err != nil {
		return err
	}
	return os.WriteFile(cfgPath, []byte(text), 0644)
}

// repoBlock renders one [[repo]] table, keeping deb-only keys out of the way.
func repoBlock(r Repo) string {
	var b strings.Builder
	b.WriteString("[[repo]]\n")
	fmt.Fprintf(&b, "name = %q\n", r.Name)
	fmt.Fprintf(&b, "url = %q\n", r.URL)
	if r.Type != "" {
		fmt.Fprintf(&b, "type = %q\n", r.Type)
	}
	if r.Suite != "" {
		fmt.Fprintf(&b, "suite = %q\n", r.Suite)
	}
	if r.Component != "" {
		fmt.Fprintf(&b, "component = %q\n", r.Component)
	}
	if r.Keyring != "" {
		fmt.Fprintf(&b, "keyring = %q\n", r.Keyring)
	}
	return b.String()
}

// RemoveRepo deletes the [[repo]] block with the given name.
func RemoveRepo(cfgPath, name string) error {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	text := string(data)
	blocks := splitRepos(text)
	found := false
	var out []string
	for _, b := range blocks {
		if strings.HasPrefix(b, "[[repo]]") &&
			(strings.Contains(b, fmt.Sprintf("name = %q", name)) || strings.Contains(b, fmt.Sprintf("name = \"%s\"", name))) {
			found = true
			continue
		}
		out = append(out, b)
	}
	if !found {
		return fmt.Errorf("repository %q is not configured", name)
	}
	return os.WriteFile(cfgPath, []byte(strings.Join(out, "")), 0644)
}

// splitRepos splits a config file into chunks that start at a [[repo]] header,
// keeping everything else in the leading chunk.
func splitRepos(text string) []string {
	var chunks []string
	var cur strings.Builder
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "[[repo]]") {
			if cur.Len() > 0 {
				chunks = append(chunks, cur.String())
				cur.Reset()
			}
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func humanSize(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return strconv.FormatInt(n, 10) + " B"
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
