package main

// db.go -- local installed database, repository index (scrab-index), ed25519
// signing/verification, and downloads.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---- local database ----

type InstalledPkg struct {
	Pkg      *Package
	Manifest Manifest
}

type LocalDB struct {
	cfg    *Config
	pkgs   map[string]*InstalledPkg
	owners map[string]string
	dir    string
}

func OpenLocalDB(cfg *Config) (*LocalDB, error) {
	db := &LocalDB{cfg: cfg, pkgs: map[string]*InstalledPkg{}, owners: map[string]string{}, dir: cfg.LocalDir()}
	entries, err := os.ReadDir(db.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return db, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		base := filepath.Join(db.dir, e.Name())
		data, err := os.ReadFile(filepath.Join(base, metaName))
		if err != nil {
			continue
		}
		p, err := parsePkgToml(data)
		if err != nil {
			return nil, fmt.Errorf("local db %s: %w", e.Name(), err)
		}
		ip := &InstalledPkg{Pkg: p}
		if mf, err := os.Open(filepath.Join(base, manifestName)); err == nil {
			m, err := decodeManifest(mf)
			mf.Close()
			if err == nil {
				ip.Manifest = m
			}
		}
		db.pkgs[p.Name] = ip
		for _, ent := range ip.Manifest {
			db.owners[ent.Path] = p.Name
		}
	}
	return db, nil
}

func (db *LocalDB) Get(name string) (*InstalledPkg, bool) {
	p, ok := db.pkgs[name]
	return p, ok
}

// Provider returns the installed package that provides the given name, so
// `scrab info glibc` finds silicrab-libc the same way dependency solving does.
// An exact package name always wins over a provider.
func (db *LocalDB) Provider(name string) (*InstalledPkg, string, bool) {
	if ip, ok := db.pkgs[name]; ok {
		return ip, "", true
	}
	for _, ip := range db.All() {
		for _, pr := range ip.Pkg.Provides {
			if ParseDepSpec(pr).Name == name {
				return ip, pr, true
			}
		}
	}
	return nil, "", false
}

func (db *LocalDB) All() []*InstalledPkg {
	out := make([]*InstalledPkg, 0, len(db.pkgs))
	for _, p := range db.pkgs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pkg.Name < out[j].Pkg.Name })
	return out
}

func (db *LocalDB) Owner(path string) (string, bool) {
	n, ok := db.owners[path]
	return n, ok
}

// WhoUses returns installed packages that depend on the given package name
// (directly or through a provide).
func (db *LocalDB) WhoUses(name string) []string {
	var out []string
	provided := map[string]bool{name: true}
	if ip, ok := db.pkgs[name]; ok {
		for _, p := range ip.Pkg.Provides {
			provided[ParseDepSpec(p).Name] = true
		}
	}
	for _, ip := range db.All() {
		if ip.Pkg.Name == name {
			continue
		}
		for _, d := range ip.Pkg.Depends {
			if provided[ParseDepSpec(d).Name] {
				out = append(out, ip.Pkg.Name)
				break
			}
		}
	}
	return out
}

func (db *LocalDB) Put(p *Package, m Manifest) error {
	dir := filepath.Join(db.dir, p.Name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, metaName+".tmp")
	if err := os.WriteFile(tmp, p.pkgToml(), 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, metaName)); err != nil {
		return err
	}
	mtmp := filepath.Join(dir, manifestName+".tmp")
	if err := os.WriteFile(mtmp, m.encode(), 0644); err != nil {
		return err
	}
	if err := os.Rename(mtmp, filepath.Join(dir, manifestName)); err != nil {
		return err
	}
	ip := &InstalledPkg{Pkg: p, Manifest: m}
	db.pkgs[p.Name] = ip
	for _, e := range m {
		db.owners[e.Path] = p.Name
	}
	return nil
}

func (db *LocalDB) Delete(name string) error {
	if ip, ok := db.pkgs[name]; ok {
		for _, e := range ip.Manifest {
			if db.owners[e.Path] == name {
				delete(db.owners, e.Path)
			}
		}
	}
	delete(db.pkgs, name)
	return os.RemoveAll(filepath.Join(db.dir, name))
}

// ---- repository index ----

type Index struct {
	Repo       string
	Generation int64
	Created    string
	Arch       string
	Packages   []*Package
}

func (ix *Index) encode() []byte {
	// Deterministic output: the signature covers these exact bytes, so the same
	// package set must always serialise identically. Sort a copy, never mutate.
	pkgs := make([]*Package, len(ix.Packages))
	copy(pkgs, ix.Packages)
	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].Name != pkgs[j].Name {
			return pkgs[i].Name < pkgs[j].Name
		}
		if c := pkgs[i].Ver().Compare(pkgs[j].Ver()); c != 0 {
			return c < 0
		}
		return pkgs[i].Arch < pkgs[j].Arch
	})
	doc := Toml{
		"repo": Toml{
			"name":       ix.Repo,
			"generation": ix.Generation,
			"created":    ix.Created,
			"arch":       ix.Arch,
		},
	}
	var arr []any
	for _, p := range pkgs {
		e := Toml{
			"name":        p.Name,
			"version":     p.Version,
			"release":     p.Release,
			"epoch":       p.Epoch,
			"arch":        p.Arch,
			"description": p.Description,
			"url":         p.URL,
			"license":     strSlice(p.Licenses),
			"groups":      strSlice(p.Groups),
			"depends":     strSlice(p.Depends),
			"optdepends":  strSlice(p.OptDepends),
			"provides":    strSlice(p.Provides),
			"conflicts":   strSlice(p.Conflicts),
			"replaces":    strSlice(p.Replaces),
			"size":        p.Size,
			"packed_size": p.PackedSize,
			"sha256":      p.SHA256,
			"filename":    p.Filename,
			"builddate":   p.BuildDate,
			"format":      p.Format,
		}
		arr = append(arr, any(e))
	}
	if len(arr) > 0 {
		doc["package"] = arr
	}
	return EncodeTOML(doc)
}

func parseIndex(data []byte, repoName string) (*Index, error) {
	doc, err := ParseTOML(data)
	if err != nil {
		return nil, err
	}
	r := tsub(doc, "repo")
	ix := &Index{
		Repo:       tstr(r, "name"),
		Generation: tint(r, "generation"),
		Created:    tstr(r, "created"),
		Arch:       tstr(r, "arch"),
	}
	if ix.Repo == "" {
		ix.Repo = repoName
	}
	for _, t := range tables(doc, "package") {
		p := &Package{
			Name:        tstr(t, "name"),
			Version:     tstr(t, "version"),
			Release:     tint(t, "release"),
			Epoch:       tint(t, "epoch"),
			Arch:        tstr(t, "arch"),
			Description: tstr(t, "description"),
			URL:         tstr(t, "url"),
			Licenses:    tstrs(t, "license"),
			Groups:      tstrs(t, "groups"),
			Depends:     tstrs(t, "depends"),
			OptDepends:  tstrs(t, "optdepends"),
			Provides:    tstrs(t, "provides"),
			Conflicts:   tstrs(t, "conflicts"),
			Replaces:    tstrs(t, "replaces"),
			Size:        tint(t, "size"),
			PackedSize:  tint(t, "packed_size"),
			SHA256:      tstr(t, "sha256"),
			Filename:    tstr(t, "filename"),
			BuildDate:   tstr(t, "builddate"),
			Format:      tstr(t, "format"),
		}
		if p.Release == 0 && p.Format != "deb" {
			p.Release = 1
		}
		if p.Name != "" {
			ix.Packages = append(ix.Packages, p)
		}
	}
	return ix, nil
}

func (c *Config) syncPath(repo string) string {
	return filepath.Join(c.SyncDir(), repo, "scrab-index")
}

// LoadSyncedIndexes returns every repository index already synced locally.
func LoadSyncedIndexes(cfg *Config) ([]*Index, error) {
	entries, err := os.ReadDir(cfg.SyncDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	order := map[string]int{}
	for _, r := range cfg.Repos {
		order[r.Name] = r.Priority
	}
	var out []*Index
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, ok := order[e.Name()]; !ok && len(order) > 0 {
			continue // repository was removed from the config
		}
		data, err := os.ReadFile(filepath.Join(cfg.SyncDir(), e.Name(), "scrab-index"))
		if err != nil {
			continue
		}
		ix, err := parseIndex(data, e.Name())
		if err != nil {
			return nil, fmt.Errorf("sync/%s: %w", e.Name(), err)
		}
		out = append(out, ix)
	}
	sort.SliceStable(out, func(i, j int) bool { return order[out[i].Repo] < order[out[j].Repo] })
	return out, nil
}

// ---- keys and signatures ----

type KeyPair struct {
	KeyID   string
	Public  ed25519.PublicKey
	Private ed25519.PrivateKey
}

func keyID(pub ed25519.PublicKey) string {
	s := sha256.Sum256(pub)
	return hex.EncodeToString(s[:8])
}

func GenerateKey() (*KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	return &KeyPair{KeyID: keyID(pub), Public: pub, Private: priv}, nil
}

func (k *KeyPair) SavePrivate(path string) error {
	doc := Toml{
		"algorithm":  "ed25519",
		"key_id":     k.KeyID,
		"secret_key": base64.StdEncoding.EncodeToString(k.Private),
	}
	return os.WriteFile(path, EncodeTOML(doc), 0600)
}

func (k *KeyPair) SavePublic(path string) error {
	doc := Toml{
		"algorithm":  "ed25519",
		"key_id":     k.KeyID,
		"public_key": base64.StdEncoding.EncodeToString(k.Public),
	}
	return os.WriteFile(path, EncodeTOML(doc), 0644)
}

func LoadPrivateKey(path string) (*KeyPair, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc, err := ParseTOML(data)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(tstr(doc, "secret_key"))
	if err != nil {
		return nil, fmt.Errorf("%s: bad secret_key", path)
	}
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%s: wrong key length", path)
	}
	priv := ed25519.PrivateKey(raw)
	pub := priv.Public().(ed25519.PublicKey)
	return &KeyPair{KeyID: keyID(pub), Public: pub, Private: priv}, nil
}

func LoadPublicKey(path string) (ed25519.PublicKey, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	doc, err := ParseTOML(data)
	if err != nil {
		return nil, "", err
	}
	raw, err := base64.StdEncoding.DecodeString(tstr(doc, "public_key"))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, "", fmt.Errorf("%s: bad public_key", path)
	}
	return ed25519.PublicKey(raw), tstr(doc, "key_id"), nil
}

// SignFile writes <path>.sig (a small TOML envelope) next to the target.
func SignFile(path string, key *KeyPair) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(key.Private, data)
	doc := Toml{
		"algorithm": "ed25519",
		"key_id":    key.KeyID,
		"signature": base64.StdEncoding.EncodeToString(sig),
	}
	return os.WriteFile(path+".sig", EncodeTOML(doc), 0644)
}

// VerifyFile checks path against path+".sig" using the given public key.
func VerifyFile(path string, pub ed25519.PublicKey) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sigData, err := os.ReadFile(path + ".sig")
	if err != nil {
		return fmt.Errorf("missing signature %s.sig", filepath.Base(path))
	}
	doc, err := ParseTOML(sigData)
	if err != nil {
		return fmt.Errorf("%s.sig: %w", filepath.Base(path), err)
	}
	raw, err := base64.StdEncoding.DecodeString(tstr(doc, "signature"))
	if err != nil {
		return fmt.Errorf("%s.sig: bad signature encoding", filepath.Base(path))
	}
	if !ed25519.Verify(pub, data, raw) {
		return fmt.Errorf("signature verification FAILED for %s (key %s)", filepath.Base(path), tstr(doc, "key_id"))
	}
	return nil
}

func (c *Config) trustedKeyPath(repo string) string {
	return filepath.Join(c.KeyDir(), repo+".key")
}

// ---- downloading ----

func isLocalURL(u string) bool {
	return strings.HasPrefix(u, "file://") || strings.HasPrefix(u, "/") || strings.HasPrefix(u, "./") || strings.HasPrefix(u, "../")
}

// localURLRoot is the prefix a local repository URL resolves against. It is the
// target root, not the host's: a repo configured as file:///opt/silicrab/repo is
// talking about the system being built or installed, so running scrab with
// --root /some/stage has to look in /some/stage/opt/silicrab/repo. Without this
// `scrab --root <stage> sync` silently looked at the host's own /opt.
var localURLRoot = "/"

func localPath(u string) string {
	p := strings.TrimPrefix(u, "file://")
	if p == "" {
		return p
	}
	if localURLRoot != "" && localURLRoot != "/" && strings.HasPrefix(p, "/") {
		return filepath.Join(localURLRoot, p)
	}
	return p
}

func urlJoin(base, name string) string {
	if strings.HasSuffix(base, "/") {
		return base + name
	}
	return base + "/" + name
}

// fetchTo downloads src into dest.
func fetchTo(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp := dest + ".part"
	if isLocalURL(src) {
		in, err := os.Open(localPath(src))
		if err != nil {
			return fmt.Errorf("%s: %w", src, err)
		}
		defer in.Close()
		out, err := os.Create(tmp)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			os.Remove(tmp)
			return err
		}
		out.Close()
		return os.Rename(tmp, dest)
	}
	req, err := http.NewRequest("GET", src, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "scrab/"+scrabVersion)
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", src, fetchHint(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("fetch %s: HTTP %d", src, resp.StatusCode)
	}
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	return os.Rename(tmp, dest)
}

// fetchHint turns the two failures people actually hit inside a fresh rootfs
// into something actionable instead of a bare TLS/DNS message.
func fetchHint(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "x509") || strings.Contains(msg, "certificate"):
		return fmt.Errorf("%w\n  hint: no usable CA bundle -- put one at /etc/ssl/certs/ca-certificates.crt "+
			"(Silicrab 0.1 rootfs images from now on ship it; older ones do not), or set SSL_CERT_FILE", err)
	case strings.Contains(msg, "no such host") || strings.Contains(msg, "server misbehaving") ||
		strings.Contains(msg, "lookup ") || strings.Contains(msg, ":53"):
		return fmt.Errorf("%w\n  hint: DNS is not working -- /etc/resolv.conf inside the container is missing or points at a dead server", err)
	}
	return err
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

func nowUnix() int64 { return time.Now().Unix() }
