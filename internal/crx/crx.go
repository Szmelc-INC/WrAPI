// Package crx gets browser extensions from the Chrome Web Store, from .crx
// and .zip files and from directories, checks them and unpacks them.
//
// A package from the store is only taken when its publisher's signature
// holds and belongs to the id that was asked for. Its public key goes into
// the manifest, so the unpacked extension keeps its id, and with it its data.
package crx

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxPacked   = 256 << 20
	maxUnpacked = 1 << 30
	maxFiles    = 50000
)

// Manifest is what WRAPI reads of a manifest.json.
type Manifest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	MV          int    `json:"manifest_version"`
	Key         string `json:"key,omitempty"`
	OptionsPage string `json:"options_page,omitempty"`
	OptionsUI   struct {
		Page string `json:"page"`
	} `json:"options_ui"`
	Action struct {
		Popup string `json:"default_popup"`
	} `json:"action"`
	Permissions     []any    `json:"permissions,omitempty"`
	HostPermissions []string `json:"host_permissions,omitempty"`
	DefaultLocale   string   `json:"default_locale,omitempty"`
}

// ErrBad marks packages that are not taken.
var ErrBad = errors.New("not a usable extension")

var idRE = regexp.MustCompile(`^[a-p]{32}$`)

// ValidID reports whether s is an extension id.
func ValidID(s string) bool { return idRE.MatchString(s) }

// ID is the extension id of a public key: the first half of its SHA-256 in
// the letters a to p.
func ID(key []byte) string {
	h := sha256.Sum256(key)
	return letters(h[:16])
}

func letters(b []byte) string {
	out := make([]byte, 0, 32)
	for _, c := range b {
		out = append(out, 'a'+c>>4, 'a'+c&15)
	}
	return string(out)
}

// Open splits a .crx (version 3) or a .zip into its archive and the
// publisher's key, nil for a .zip. The signature of a .crx must hold.
func Open(b []byte) (archive, key []byte, err error) {
	if bytes.HasPrefix(b, []byte("PK\x03\x04")) {
		return b, nil, nil
	}
	if len(b) < 12 || string(b[:4]) != "Cr24" {
		return nil, nil, fmt.Errorf("%w: neither a .crx nor a .zip file", ErrBad)
	}
	if v := binary.LittleEndian.Uint32(b[4:]); v != 3 {
		return nil, nil, fmt.Errorf("%w: .crx version %d (only 3 is safe to check)", ErrBad, v)
	}
	n := uint64(binary.LittleEndian.Uint32(b[8:]))
	if 12+n > uint64(len(b)) {
		return nil, nil, fmt.Errorf("%w: the .crx is cut short", ErrBad)
	}
	header, archive := b[12:12+n], b[12+n:]
	// message CrxFileHeader { repeated AsymmetricKeyProof sha256_with_rsa = 2;
	//   repeated AsymmetricKeyProof sha256_with_ecdsa = 3; bytes signed_header_data = 10000; }
	fields, err := protoFields(header)
	if err != nil {
		return nil, nil, err
	}
	var signed []byte
	for _, f := range fields {
		if f.num == 10000 {
			signed = f.data
		}
	}
	inner, err := protoFields(signed)
	if err != nil {
		return nil, nil, err
	}
	var crxID []byte
	for _, f := range inner {
		if f.num == 1 {
			crxID = f.data
		}
	}
	if len(crxID) != 16 {
		return nil, nil, fmt.Errorf("%w: the .crx names no id", ErrBad)
	}
	h := sha256.New()
	h.Write([]byte("CRX3 SignedData\x00"))
	_ = binary.Write(h, binary.LittleEndian, uint32(len(signed)))
	h.Write(signed)
	h.Write(archive)
	digest := h.Sum(nil)
	for _, f := range fields {
		if f.num != 2 && f.num != 3 {
			continue
		}
		proof, err := protoFields(f.data) // { bytes public_key = 1; bytes signature = 2; }
		if err != nil {
			return nil, nil, err
		}
		var pub, sig []byte
		for _, p := range proof {
			switch p.num {
			case 1:
				pub = p.data
			case 2:
				sig = p.data
			}
		}
		if sum := sha256.Sum256(pub); !bytes.Equal(sum[:16], crxID) {
			continue // the store's own signature, not the publisher's
		}
		k, err := x509.ParsePKIXPublicKey(pub)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrBad, err)
		}
		ok := false
		switch k := k.(type) {
		case *rsa.PublicKey:
			ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, digest, sig) == nil
		case *ecdsa.PublicKey:
			ok = ecdsa.VerifyASN1(k, digest, sig)
		}
		if !ok {
			return nil, nil, fmt.Errorf("%w: the signature of the .crx is wrong; the file was changed or damaged", ErrBad)
		}
		return archive, pub, nil
	}
	return nil, nil, fmt.Errorf("%w: the .crx is not signed by its publisher", ErrBad)
}

type protoField struct {
	num  uint64
	data []byte
}

// protoFields reads the length-delimited fields of a protobuf message.
func protoFields(b []byte) ([]protoField, error) {
	bad := fmt.Errorf("%w: the header of the .crx is damaged", ErrBad)
	var out []protoField
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, bad
		}
		b = b[n:]
		switch tag & 7 {
		case 0:
			if _, n = binary.Uvarint(b); n <= 0 {
				return nil, bad
			}
			b = b[n:]
		case 2:
			size, n := binary.Uvarint(b)
			if n <= 0 || size > uint64(len(b)-n) {
				return nil, bad
			}
			out = append(out, protoField{tag >> 3, b[n : n+int(size)]})
			b = b[n+int(size):]
		default:
			return nil, bad
		}
	}
	return out, nil
}

// Unpack writes an archive to dir, which must not exist, and returns the
// manifest. An archive may hold everything in one directory, as downloads of
// repositories do. key becomes the manifest's; without one, an extension
// whose manifest has none gets one derived from its name, so that its id
// does not depend on where it lies.
func Unpack(archive, key []byte, dir string) (*Manifest, error) {
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBad, err)
	}
	if len(z.File) > maxFiles {
		return nil, fmt.Errorf("%w: more than %d files", ErrBad, maxFiles)
	}
	prefix, found := "", false
	for _, f := range z.File {
		if path.Base(f.Name) == "manifest.json" && strings.Count(f.Name, "/") <= 1 {
			if p := strings.TrimSuffix(f.Name, "manifest.json"); !found || len(p) < len(prefix) {
				prefix, found = p, true
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: there is no manifest.json", ErrBad)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir) // no path leaves it, whatever the names say
	if err != nil {
		return nil, err
	}
	defer root.Close()
	left := int64(maxUnpacked)
	for _, f := range z.File {
		name, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if !fs.ValidPath(name) || strings.Contains(name, `\`) {
			return nil, fmt.Errorf("%w: the file name %q", ErrBad, f.Name)
		}
		if !f.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s is a link", ErrBad, f.Name)
		}
		if strings.HasPrefix(name, "_metadata/") {
			continue // the store's hashes; unpacked extensions must not have any
		}
		n, err := writeFile(root, name, f.Open, left)
		if err != nil {
			return nil, err
		}
		left -= n
	}
	return finish(dir, key)
}

func writeFile(root *os.Root, name string, open func() (io.ReadCloser, error), left int64) (int64, error) {
	if d := path.Dir(name); d != "." {
		if err := root.MkdirAll(d, 0o700); err != nil {
			return 0, err
		}
	}
	r, err := open()
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %w", ErrBad, name, err)
	}
	defer r.Close()
	w, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %w", ErrBad, name, err)
	}
	n, err := io.Copy(w, io.LimitReader(r, left+1))
	if err = errors.Join(err, w.Close()); err != nil {
		return n, fmt.Errorf("%w: %s: %w", ErrBad, name, err)
	}
	if n > left {
		return n, fmt.Errorf("%w: it is larger than %d MB unpacked", ErrBad, maxUnpacked>>20)
	}
	return n, nil
}

// Copy takes an unpacked extension from a directory.
func Copy(src, dir string) (*Manifest, error) {
	if _, err := os.Stat(filepath.Join(src, "manifest.json")); err != nil {
		return nil, fmt.Errorf("%w: there is no manifest.json in %s", ErrBad, src)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	from, err := os.OpenRoot(src) // links that lead out of it are not followed
	if err != nil {
		return nil, err
	}
	defer from.Close()
	left, files := int64(maxUnpacked), 0
	err = fs.WalkDir(from.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "node_modules" || p == "_metadata" {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if files++; files > maxFiles {
			return fmt.Errorf("%w: more than %d files", ErrBad, maxFiles)
		}
		n, err := writeFile(root, p, func() (io.ReadCloser, error) { return from.Open(p) }, left)
		left -= n
		return err
	})
	if err != nil {
		return nil, err
	}
	return finish(dir, nil)
}

// finish checks the manifest and puts the key into it.
func finish(dir string, key []byte) (*Manifest, error) {
	file := filepath.Join(dir, "manifest.json")
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(clean(b), &raw); err != nil {
		return nil, fmt.Errorf("%w: manifest.json: %w", ErrBad, err)
	}
	m, err := parseManifest(clean(b))
	if err != nil {
		return nil, err
	}
	if m.Name == "" || m.Version == "" {
		return nil, fmt.Errorf("%w: the manifest has no name or version", ErrBad)
	}
	if m.MV < 3 {
		return nil, fmt.Errorf("%w: it is made for Manifest V%d, which Chromium no longer runs", ErrBad, m.MV)
	}
	switch {
	case key != nil:
		m.Key = base64.StdEncoding.EncodeToString(key)
	case m.Key == "":
		sum := sha256.Sum256([]byte("wrapi extension: " + m.Name))
		m.Key = base64.StdEncoding.EncodeToString(sum[:])
	}
	raw["key"], _ = json.Marshal(m.Key)
	// The store's update address would only mislead: WRAPI updates it.
	delete(raw, "update_url")
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, out, 0o600); err != nil {
		return nil, err
	}
	m.localize(dir)
	return m, nil
}

// clean drops a byte order mark and whole-line comments, which Chromium
// allows in a manifest.
func clean(b []byte) []byte {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	return commentRE.ReplaceAll(b, nil)
}

var commentRE = regexp.MustCompile(`(?m)^\s*//.*$`)

func parseManifest(b []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%w: manifest.json: %w", ErrBad, err)
	}
	return &m, nil
}

// Read returns the manifest of an unpacked extension and its id.
func Read(dir string) (*Manifest, string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, "", err
	}
	m, err := parseManifest(clean(b))
	if err != nil {
		return nil, "", err
	}
	key, err := base64.StdEncoding.DecodeString(m.Key)
	if err != nil || len(key) == 0 {
		return nil, "", fmt.Errorf("%w: the manifest has no key", ErrBad)
	}
	m.localize(dir)
	return m, ID(key), nil
}

// localize fills in names such as __MSG_appName__.
func (m *Manifest) localize(dir string) {
	if !strings.Contains(m.Name+m.Description, "__MSG_") {
		return
	}
	msgs := map[string]struct {
		Message string `json:"message"`
	}{}
	for _, l := range []string{"en", "en_US", m.DefaultLocale} {
		b, err := os.ReadFile(filepath.Join(dir, "_locales", filepath.Base(l), "messages.json"))
		if l == "" || err != nil || json.Unmarshal(clean(b), &msgs) != nil {
			continue
		}
		break
	}
	for _, f := range []*string{&m.Name, &m.Description} {
		*f = msgRE.ReplaceAllStringFunc(*f, func(s string) string {
			for k, v := range msgs {
				if strings.EqualFold(k, s[len("__MSG_"):len(s)-2]) {
					return v.Message
				}
			}
			return s
		})
	}
}

var msgRE = regexp.MustCompile(`__MSG_[A-Za-z0-9_@]+?__`)

// Peek reads the manifest of an archive of the store.
func Peek(archive []byte) (*Manifest, error) {
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBad, err)
	}
	f, err := z.Open("manifest.json")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBad, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseManifest(clean(b))
}
