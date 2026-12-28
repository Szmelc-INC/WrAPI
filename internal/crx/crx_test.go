package crx

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pack(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, c := range files {
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(c))
	}
	_ = z.Close()
	return b.Bytes()
}

func field(num uint64, data []byte) []byte {
	b := binary.AppendUvarint(nil, num<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(data))), data...)
}

func sign(t *testing.T, archive []byte) (crx, pub []byte) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ = x509.MarshalPKIXPublicKey(&k.PublicKey)
	id := sha256.Sum256(pub)
	signed := field(1, id[:16])
	h := sha256.New()
	h.Write([]byte("CRX3 SignedData\x00"))
	_ = binary.Write(h, binary.LittleEndian, uint32(len(signed)))
	h.Write(signed)
	h.Write(archive)
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	header := append(field(2, append(field(1, pub), field(2, sig)...)), field(10000, signed)...)
	crx = append([]byte("Cr24\x03\x00\x00\x00"), binary.LittleEndian.AppendUint32(nil, uint32(len(header)))...)
	return append(append(crx, header...), archive...), pub
}

const manifest = `{"manifest_version": 3, "name": "__MSG_n__", "version": "1.2", "default_locale": "en"}`

func TestSignedPackage(t *testing.T) {
	zipped := pack(t, map[string]string{"manifest.json": manifest, "_locales/en/messages.json": `{"N": {"message": "Demo"}}`, "_metadata/x": "x", "a/b.js": "1"})
	file, pub := sign(t, zipped)
	archive, key, err := Open(file)
	if err != nil || !bytes.Equal(key, pub) {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "x")
	m, err := Unpack(archive, key, dir)
	if err != nil || m.Name != "Demo" {
		t.Fatalf("%+v %v", m, err)
	}
	if _, id, err := Read(dir); err != nil || id != ID(pub) || !ValidID(id) {
		t.Errorf("id %s %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "_metadata")); err == nil {
		t.Error("_metadata was kept")
	}
	file[len(file)-3] ^= 1
	if _, _, err := Open(file); err == nil {
		t.Error("a changed package was taken")
	}
	if _, _, err := Open(file[:40]); err == nil {
		t.Error("a cut package was taken")
	}
}

func TestZip(t *testing.T) {
	base := t.TempDir()
	ids := map[string]bool{}
	for _, d := range []string{"a", "b"} {
		dir := filepath.Join(base, d)
		if _, err := Unpack(pack(t, map[string]string{"repo-main/manifest.json": `{"manifest_version":3,"name":"X","version":"1"}`, "repo-main/x.js": "1", "other": "no"}), nil, dir); err != nil {
			t.Fatal(err)
		}
		_, id, err := Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
		if _, err := os.Stat(filepath.Join(dir, "x.js")); err != nil {
			t.Error(err)
		}
	}
	if len(ids) != 1 {
		t.Error("the id depends on the directory")
	}
	for name, files := range map[string]map[string]string{
		"traversal": {"manifest.json": manifest, "../evil": "x"},
		"absolute":  {"manifest.json": manifest, "/evil": "x"},
		"backslash": {"manifest.json": manifest, `..\evil`: "x"},
		"none":      {"a/b/manifest.json": manifest},
		"mv2":       {"manifest.json": `{"manifest_version":2,"name":"X","version":"1"}`},
	} {
		if _, err := Unpack(pack(t, files), nil, filepath.Join(base, name)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "evil")); err == nil {
		t.Error("a file was written outside")
	}
}

func TestSearchPage(t *testing.T) {
	id := strings.Repeat("ab", 16)
	page := `<script class="ds:1" nonce="x">AF_initDataCallback({key: 'ds:1', hash: '2', data:[[[["` + id + `","https://x/i.png","Demo",4.5,12,"https://x/b","About it",null,1,1,null,[],1,1,3000]]]], sideChannel: {}});</script>`
	items, known := WebStore.items([]byte(page))
	if !known || len(items) != 1 || items[0].ID != id || items[0].Name != "Demo" || items[0].Users != 3000 || items[0].About != "About it" {
		t.Errorf("%+v", items)
	}
	if _, known := WebStore.items([]byte("<html>")); known {
		t.Error("an unknown page was taken for a result")
	}
	for in, want := range map[string]string{"https://chromewebstore.google.com/detail/demo/" + id + "?hl=en": id, "https://chrome.google.com/webstore/detail/" + id: id, "https://evil.example/detail/" + id: ""} {
		if got := FromURL(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
	if !Newer("1.10.2", "1.9") || Newer("1.9", "1.9.0") || Newer("1.2", "1.10") {
		t.Error("versions compare wrongly")
	}
}
