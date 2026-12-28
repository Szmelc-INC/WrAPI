package profile

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Firefox keeps its secrets with NSS. key4.db holds the keys, each wrapped
// with a key derived from the primary password (empty unless the user set
// one) and a global salt. Two stores of logins use them:
//
//	logins.json  every field is an "SDR" value: DER with a key id, a cipher
//	             (3DES, or AES-256 since Firefox 144) and the ciphertext
//	logins.db    newer builds: username and password together as JSON in a
//	             compact JWE ("dir", A256GCM) under the key "as-logins-key"
//
// As in crypt.go, keys and plaintext stay in memory.

// ErrPrimaryPassword means key4.db is locked with a primary password that
// was not given or is wrong.
var ErrPrimaryPassword = errors.New("the Firefox primary password is missing or wrong")

const loginsKeyLabel = "as-logins-key"

var (
	oidPBES2      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidHMACSHA256 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 9}
	oidPBESHA3DES = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 12, 5, 1, 3}
	oidAES256CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
	oid3DESCBC    = asn1.ObjectIdentifier{1, 2, 840, 113549, 3, 7}
)

type algorithm struct {
	OID    asn1.ObjectIdentifier
	Params asn1.RawValue `asn1:"optional"`
}

// nssKey is one unwrapped secret key of key4.db.
type nssKey struct {
	id, label string
	value     []byte
}

type nssKeys []nssKey

// openNSS unwraps the secret keys of a key4.db (a private copy: sqlite may
// write to it).
func openNSS(db, primary string) (nssKeys, error) {
	rows, err := sqlRows(db, "SELECT hex(item1), hex(item2) FROM metaData WHERE id='password'")
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || len(rows[0]) != 2 {
		return nil, fmt.Errorf("%w: key4.db has no password entry", ErrNoKey)
	}
	salt, check := unhex(rows[0][0]), unhex(rows[0][1])
	if p, err := nssUnwrap(check, salt, primary); err != nil || string(p) != "password-check" {
		var unsupported *unsupportedError
		if errors.As(err, &unsupported) {
			return nil, err
		}
		return nil, ErrPrimaryPassword
	}
	// a0 is CKA_CLASS (4 = secret key), a3 the label, a11 the wrapped
	// value, a102 the key id.
	rows, err = sqlRows(db, "SELECT hex(a102), hex(a3), hex(a11) FROM nssPrivate WHERE hex(a0)='00000004'")
	if err != nil {
		return nil, err
	}
	var keys nssKeys
	for _, r := range rows {
		if len(r) != 3 {
			continue
		}
		v, err := nssUnwrap(unhex(r[2]), salt, primary)
		if err != nil {
			continue // another kind of key; values that need it count as lost
		}
		keys = append(keys, nssKey{id: string(unhex(r[0])), label: string(unhex(r[1])), value: v})
	}
	return keys, nil
}

func unhex(s string) []byte { b, _ := hex.DecodeString(s); return b }

type unsupportedError struct{ oid asn1.ObjectIdentifier }

func (e *unsupportedError) Error() string { return "unsupported NSS encryption " + e.oid.String() }

// unmarshal parses DER that must be a single value.
func unmarshal(der []byte, v any) error {
	rest, err := asn1.Unmarshal(der, v)
	if err == nil && len(rest) > 0 {
		err = errors.New("trailing data")
	}
	return err
}

// nssUnwrap decrypts a value of key4.db with the primary password.
func nssUnwrap(der, globalSalt []byte, primary string) ([]byte, error) {
	var w struct {
		Alg  algorithm
		Data []byte
	}
	if err := unmarshal(der, &w); err != nil {
		return nil, err
	}
	// NSS picks the hash by the length of the salt: newer versions write 48
	// bytes when a primary password is set.
	h := sha1.New()
	if len(globalSalt) == sha512.Size384 {
		h = sha512.New384()
	}
	h.Write(globalSalt)
	h.Write([]byte(primary))
	pw := h.Sum(nil)
	switch {
	case w.Alg.OID.Equal(oidPBES2):
		var p struct{ KDF, Enc algorithm }
		if err := unmarshal(w.Alg.Params.FullBytes, &p); err != nil {
			return nil, err
		}
		if !p.KDF.OID.Equal(oidPBKDF2) {
			return nil, &unsupportedError{p.KDF.OID}
		}
		var k struct {
			Salt   []byte
			Iter   int
			KeyLen int `asn1:"optional"`
			PRF    algorithm
		}
		if err := unmarshal(p.KDF.Params.FullBytes, &k); err != nil {
			return nil, err
		}
		if !k.PRF.OID.Equal(oidHMACSHA256) {
			return nil, &unsupportedError{k.PRF.OID}
		}
		if !p.Enc.OID.Equal(oidAES256CBC) {
			return nil, &unsupportedError{p.Enc.OID}
		}
		if k.Iter < 1 || k.Iter > 10_000_000 {
			return nil, errors.New("bad iteration count")
		}
		key, err := pbkdf2.Key(sha256.New, string(pw), k.Salt, k.Iter, 32)
		if err != nil {
			return nil, err
		}
		// NSS writes 14 IV bytes and uses their whole DER encoding
		// (04 0E …) as the 16-byte IV.
		iv := p.Enc.Params.Bytes
		if len(iv) == 14 {
			iv = p.Enc.Params.FullBytes
		}
		return cbcDecrypt(oidAES256CBC, key, iv, w.Data)
	case w.Alg.OID.Equal(oidPBESHA3DES):
		var p struct {
			Salt []byte
			Iter int
		}
		if err := unmarshal(w.Alg.Params.FullBytes, &p); err != nil {
			return nil, err
		}
		s := p.Salt
		c := sha1.Sum(append(bytes.Clone(pw), s...))
		mac := func(parts ...[]byte) []byte {
			m := hmac.New(sha1.New, c[:])
			for _, b := range parts {
				m.Write(b)
			}
			return m.Sum(nil)
		}
		pad := make([]byte, max(20, len(s)))
		copy(pad, s)
		k := append(mac(pad, s), mac(mac(pad), s)...)
		return cbcDecrypt(oid3DESCBC, k[:24], k[len(k)-8:], w.Data)
	}
	return nil, &unsupportedError{w.Alg.OID}
}

// cbcDecrypt decrypts and strips the PKCS#7 padding.
func cbcDecrypt(alg asn1.ObjectIdentifier, key, iv, ct []byte) ([]byte, error) {
	var block cipher.Block
	var err error
	switch {
	case alg.Equal(oidAES256CBC):
		block, err = aes.NewCipher(key)
	case alg.Equal(oid3DESCBC):
		block, err = des.NewTripleDESCipher(key)
	default:
		return nil, &unsupportedError{alg}
	}
	if err != nil {
		return nil, err
	}
	bs := block.BlockSize()
	if len(iv) != bs || len(ct) == 0 || len(ct)%bs != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ct)
	n := int(out[len(out)-1])
	if n < 1 || n > bs || !bytes.Equal(out[len(out)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
		return nil, errors.New("bad padding")
	}
	return out[:len(out)-n], nil
}

// sdr decrypts one base64 field of logins.json.
func (ks nssKeys) sdr(field string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(field)
	if err != nil {
		return "", err
	}
	var v struct {
		KeyID []byte
		Alg   struct {
			OID asn1.ObjectIdentifier
			IV  []byte
		}
		Data []byte
	}
	if err := unmarshal(der, &v); err != nil {
		return "", err
	}
	size := 24 // 3DES
	if v.Alg.OID.Equal(oidAES256CBC) {
		size = 32
	}
	// After the move to AES the old and the new key share one id.
	for _, k := range ks {
		if k.id == string(v.KeyID) && len(k.value) == size {
			var p []byte
			if p, err = cbcDecrypt(v.Alg.OID, k.value, v.Alg.IV, v.Data); err == nil {
				return string(p), nil
			}
		}
	}
	if err == nil {
		err = ErrNoKey
	}
	return "", err
}

// jwe decrypts the secFields of a logins.db row.
func (ks nssKeys) jwe(token string) (user, pass string, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 5 || parts[1] != "" {
		return "", "", errors.New("not a direct-key JWE")
	}
	var raw [5][]byte
	for i, p := range parts {
		if raw[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
			return "", "", err
		}
	}
	var head struct{ Alg, Enc string }
	if err := json.Unmarshal(raw[0], &head); err != nil {
		return "", "", err
	}
	if head.Alg != "dir" || head.Enc != "A256GCM" || len(raw[2]) != 12 || len(raw[4]) != 16 {
		return "", "", fmt.Errorf("unsupported JWE %q/%q", head.Alg, head.Enc)
	}
	err = ErrNoKey
	for _, k := range ks {
		if k.label != loginsKeyLabel || len(k.value) != 32 {
			continue
		}
		block, e := aes.NewCipher(k.value)
		if e != nil {
			return "", "", e
		}
		gcm, e := cipher.NewGCM(block)
		if e != nil {
			return "", "", e
		}
		var plain []byte
		if plain, err = gcm.Open(nil, raw[2], append(raw[3], raw[4]...), []byte(parts[0])); err != nil {
			continue
		}
		var f struct {
			U *string `json:"u"`
			P *string `json:"p"`
		}
		if err = json.Unmarshal(plain, &f); err != nil {
			return "", "", errors.New("login is not JSON")
		}
		if f.U == nil || f.P == nil {
			return "", "", errors.New("login without username or password field")
		}
		return *f.U, *f.P, nil
	}
	return "", "", err
}
