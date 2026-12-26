// Package redact scrubs secrets out of prompts before they travel to free
// web AIs, and puts them back into the answers: a prompt keeps its shape
// with each secret replaced by a short token ([[R1]], [[R2]]…), and the
// same token in an answer (the AI quoting it back) is restored locally.
// The secrets never leave the machine; the tokens do.
package redact

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Tokens maps a placeholder ([[R1]]) back to the secret it hides. The zero
// value is a no-op: Apply returns its input unchanged.
type Tokens map[string]string

type finding struct {
	start, end int
	secret     string
}

var (
	// JWTs: three base64url segments, first two starting with eyJ.
	jwt = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	// PEM private key blocks.
	pem = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	// Well-known key formats. Long and structured enough that plain prose
	// never matches.
	keyed = regexp.MustCompile(
		`(?:sk-ant-[A-Za-z0-9-]{16,}|sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|ghs_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16})`)
	// Bearer tokens of any substantial shape.
	bearer = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/-]{20,}`)
	// .env style assignments: the *value* of SECRET/TOKEN/PASSWORD/KEY
	// variables (also `export VAR=`), the name stays readable.
	envValue = regexp.MustCompile(`(?im)^([ \t]*(?:export[ \t]+)?[A-Za-z0-9_]*(?:SECRET|TOKEN|PASSWD|PASSWORD|API_?KEY|PRIVATE_KEY)[A-Za-z0-9_]*[ \t]*=[ \t]*)(\S[^\n]*)$`)
	// RFC1918 addresses. Loopback is left alone on purpose: prompts about
	// local software say 127.0.0.1 constantly and leak nothing.
	privateIP = regexp.MustCompile(`\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b`)
)

// Scrub replaces every secret in s with a [[Rn]] token and returns the
// tokens. The same secret found twice maps to one token; input without
// secrets comes back unchanged with empty Tokens.
func Scrub(s string) (string, Tokens) {
	var found []finding
	for _, re := range []*regexp.Regexp{pem, jwt, keyed, bearer, privateIP} {
		for _, m := range re.FindAllStringIndex(s, -1) {
			found = append(found, finding{m[0], m[1], s[m[0]:m[1]]})
		}
	}
	// The env pattern keeps its prefix (name and '=') and hides only the
	// value; capture 2 is the secret.
	for _, m := range envValue.FindAllStringSubmatchIndex(s, -1) {
		found = append(found, finding{m[4], m[5], s[m[4]:m[5]]})
	}

	// Drop findings nested inside an earlier one (a JWT inside a PEM block,
	// a bearer value matching the keyed pattern).
	var clean []finding
	sort.Slice(found, func(i, j int) bool { return found[i].start < found[j].start })
	last := -1
	for _, f := range found {
		if f.start < last {
			continue // inside the previous finding
		}
		clean = append(clean, f)
		last = f.end
	}
	if len(clean) == 0 {
		return s, Tokens{}
	}

	t := Tokens{}
	var b strings.Builder
	prev := 0
	for i, f := range clean {
		tok, seen := "", false
		for k, v := range t {
			if v == f.secret {
				tok, seen = k, true
				break
			}
		}
		if !seen {
			tok = "[[R" + strconv.Itoa(i+1) + "]]"
			t[tok] = f.secret
		}
		b.WriteString(s[prev:f.start])
		b.WriteString(tok)
		prev = f.end
	}
	b.WriteString(s[prev:])
	return b.String(), t
}

// Apply restores every token it knows; anything else passes through.
func (t Tokens) Apply(s string) string {
	for tok, secret := range t {
		s = strings.ReplaceAll(s, tok, secret)
	}
	return s
}
