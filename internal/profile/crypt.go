package profile

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Chromium on Linux encrypts cookie values, saved passwords and sign-in
// tokens with AES-128-CBC. The value carries a 3-byte prefix naming the key:
//
//	v10  key derived from the fixed password "peanuts" (the "basic" store,
//	     used by Playwright's --password-store=basic and so by WrAPI)
//	v11  key derived from a random password kept in the desktop keyring
//	     (libsecret item "<Browser> Safe Storage", attribute application=<app>)
//
// Every Linux Chromium decrypts v10 whatever store it uses, so WrAPI writes
// v10 and only has to re-encrypt the v11 values of a keyring-backed source.
// Keys and plaintext stay in memory: they are never printed, logged or
// written anywhere but the target database.

// ErrNoKey means a value is encrypted with a key that is not available.
var ErrNoKey = errors.New("encryption key not available")

// Keyring yields the "Safe Storage" password of a browser.
type Keyring interface {
	// Password returns the password stored for the application name
	// ("chromium", "chrome", "brave", …), or ErrNoKey.
	Password(app string) ([]byte, error)
}

// SecretTool reads the desktop keyring through libsecret's secret-tool.
type SecretTool struct{}

// Password implements Keyring.
func (SecretTool) Password(app string) ([]byte, error) {
	bin, err := exec.LookPath("secret-tool")
	if err != nil {
		return nil, fmt.Errorf("%w: secret-tool (libsecret) is not installed", ErrNoKey)
	}
	for _, schema := range []string{"chrome_libsecret_os_crypt_password_v2", "chrome_libsecret_os_crypt_password_v1"} {
		out, err := exec.Command(bin, "lookup", "xdg:schema", schema, "application", app).Output()
		if err == nil && len(out) > 0 {
			return bytes.TrimSuffix(out, []byte("\n")), nil
		}
	}
	return nil, fmt.Errorf("%w: no %q Safe Storage item in the keyring", ErrNoKey, app)
}

// keyringApp guesses the keyring application name of a user-data directory.
func keyringApp(userData string) string {
	base := strings.ToLower(lastElem(userData))
	switch {
	case strings.HasPrefix(base, "google-chrome"), base == "chrome":
		return "chrome"
	case strings.HasPrefix(base, "brave"):
		return "brave"
	case strings.HasPrefix(base, "microsoft-edge"):
		return "Microsoft Edge"
	case strings.HasPrefix(base, "vivaldi"):
		return "vivaldi"
	case strings.HasPrefix(base, "opera"):
		return "opera"
	}
	return base
}

func lastElem(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func deriveKey(password string) []byte {
	k, err := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), 1, 16)
	if err != nil {
		panic(err) // only fails for invalid parameters
	}
	return k
}

var v10Key = deriveKey("peanuts")

var iv = bytes.Repeat([]byte{' '}, aes.BlockSize)

// osCrypt holds the keys for decrypting one browser's values.
type osCrypt struct {
	// v11 are candidate keys, tried in order. Chromium falls back to an
	// empty password when the keyring was unavailable, so that key is a
	// candidate too.
	v11     [][]byte
	keyring func() ([][]byte, error) // fetches v11 lazily, once
	err     error
}

func newOSCrypt(kr Keyring, app string) *osCrypt {
	c := &osCrypt{}
	c.keyring = func() ([][]byte, error) {
		var keys [][]byte
		var err error
		if kr != nil {
			var pw []byte
			if pw, err = kr.Password(app); err == nil {
				keys = append(keys, deriveKey(string(pw)))
				clear(pw)
			}
		}
		return append(keys, deriveKey("")), err
	}
	return c
}

func (c *osCrypt) v11Keys() [][]byte {
	if c.keyring != nil {
		c.v11, c.err = c.keyring()
		c.keyring = nil
	}
	return c.v11
}

// decrypt returns the plaintext of an encrypted value. valid, when set,
// rejects a plaintext that decrypted with the wrong key but happened to
// have valid padding.
func (c *osCrypt) decrypt(v []byte, valid func([]byte) bool) ([]byte, error) {
	if len(v) < 3 {
		return nil, errors.New("value too short")
	}
	switch string(v[:3]) {
	case "v10":
		return aesDecrypt(v10Key, v[3:])
	case "v11":
		for _, k := range c.v11Keys() {
			if p, err := aesDecrypt(k, v[3:]); err == nil && (valid == nil || valid(p)) {
				return p, nil
			}
		}
		if c.err != nil {
			return nil, c.err
		}
		return nil, ErrNoKey
	}
	return nil, fmt.Errorf("unknown encryption scheme %q", v[:3])
}

// encryptV10 encrypts for the basic store.
func encryptV10(plain []byte) []byte {
	block, _ := aes.NewCipher(v10Key)
	n := aes.BlockSize - len(plain)%aes.BlockSize
	buf := make([]byte, len(plain)+n)
	copy(buf, plain)
	for i := len(plain); i < len(buf); i++ {
		buf[i] = byte(n)
	}
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)
	return append([]byte("v10"), buf...)
}

func aesDecrypt(key, ct []byte) ([]byte, error) {
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ct)
	n := int(out[len(out)-1])
	if n == 0 || n > aes.BlockSize || n > len(out) {
		return nil, errors.New("bad padding")
	}
	for _, b := range out[len(out)-n:] {
		if int(b) != n {
			return nil, errors.New("bad padding")
		}
	}
	return out[:len(out)-n], nil
}

// hostHash is the prefix Chromium puts before a cookie value since cookie
// database version 24: SHA-256 of the cookie's host_key.
func hostHash(host string) []byte {
	h := sha256.Sum256([]byte(host))
	return h[:]
}

// hashedCookies is the first cookie database version with hostHash.
const hashedCookies = 24
