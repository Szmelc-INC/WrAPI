package redact

import (
	"strings"
	"testing"
)

func TestScrubAndApply(t *testing.T) {
	in := "use sk-ant-api03-AbCdEf123456789012345678 to reach 192.168.1.44, " +
		"and this JWT eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	out, tokens := Scrub(in)
	if strings.Contains(out, "sk-ant-") || strings.Contains(out, "192.168.1.44") || strings.Contains(out, "eyJhbGci") {
		t.Fatalf("secrets survived:\n%s", out)
	}
	for _, want := range []string{"[[R", "use ", " to reach "} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if len(tokens) != 3 {
		t.Errorf("tokens = %d, want 3 (%v)", len(tokens), tokens)
	}

	back := tokens.Apply(out)
	if back != in {
		t.Errorf("Apply round-trip mismatch:\n%q\n%q", in, back)
	}
}

func TestScrubEnvValue(t *testing.T) {
	in := "# setup\nexport OPENAI_API_KEY=sk-abcdefabcdefabcdef1234\nAPI_TOKEN=ghp_0123456789abcdefghijklmnopqrstuv\nGITHUB_TOKEN=\"ghs_0987654321abcdefghijk\"\nPORT=8787"
	out, tokens := Scrub(in)
	for _, name := range []string{"OPENAI_API_KEY=", "API_TOKEN=", "GITHUB_TOKEN=", "PORT=8787"} {
		if !strings.Contains(out, name) {
			t.Errorf("variable name/value %q should stay readable:\n%s", name, out)
		}
	}
	for _, secret := range []string{"sk-abcdefabcdefabcdef1234", "ghp_0123456789abcdefghijklmnopqrstuv", "ghs_0987654321abcdefghijk"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q survived:\n%s", secret, out)
		}
	}
	// Quoted values: the quotes are part of the value and go into the
	// token; Apply restores them (checked by the round-trip below).
	if strings.Contains(out, "GITHUB_TOKEN=\"") {
		t.Errorf("quoted secret survived:\n%s", out)
	}
	if tokens.Apply(out) != in {
		t.Errorf("round-trip mismatch:\n%q", tokens.Apply(out))
	}
}

func TestScrubNoop(t *testing.T) {
	in := "read the config at 127.0.0.1:8787 and the docs; nothing secret here"
	out, tokens := Scrub(in)
	if out != in || len(tokens) != 0 {
		t.Errorf("clean text changed: %q %v", out, tokens)
	}
}

func TestScrubPemAndNesting(t *testing.T) {
	in := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAdummykeybodydummykeybody\n-----END RSA PRIVATE KEY-----\nJWT inside: eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.dQw4w9WgXcQ"
	out, tokens := Scrub(in)
	if strings.Contains(out, "MIIEpA") || strings.Contains(out, "eyJhbGci") {
		t.Fatalf("PEM or JWT survived:\n%s", out)
	}
	if len(tokens) != 2 {
		t.Errorf("tokens = %d, want 2", len(tokens))
	}
	if tokens.Apply(out) != in {
		t.Errorf("round-trip mismatch")
	}
}

func TestScrubDedup(t *testing.T) {
	in := "key sk-0123456789abcdef012345 and again sk-0123456789abcdef012345"
	out, tokens := Scrub(in)
	if len(tokens) != 1 {
		t.Errorf("same secret should map to one token, got %v", tokens)
	}
	if strings.Count(out, tokens.one()) != 2 {
		t.Errorf("both spots should carry the token:\n%s", out)
	}
}

// one returns the single token key (test helper for dedup).
func (t Tokens) one() string {
	for k := range t {
		return k
	}
	return ""
}
