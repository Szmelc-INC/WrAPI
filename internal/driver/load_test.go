package driver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Default().ID != DefaultID {
		t.Fatalf("default %s", r.Default().ID)
	}
	meta, err := r.Get("meta-ai")
	if err != nil || meta.GuardJS == "" || !meta.SingleTab {
		t.Fatalf("meta-ai must be guarded and single-tab: %v", err)
	}
	if _, err := r.Get("nope"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := Load("nope"); err == nil {
		t.Fatal("unknown default driver accepted")
	}

	dir := t.TempDir()
	body := `{"id":"meta-ai","label":"Mine","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e"}`
	if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Load("", filepath.Join(dir, "missing"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := r.Get("meta-ai"); s.Label != "Mine" || s.Followup.InputMode != "fill" {
		t.Fatalf("override not applied: %+v", s)
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w","reload":true},"state_js":"s","extract_js":"e"}`)); err == nil {
		t.Fatal("reload accepted with the url strategy")
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","unavailable_re":"("}`)); err == nil {
		t.Fatal("broken unavailable_re accepted")
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","declined_re":"("}`)); err == nil {
		t.Fatal("broken declined_re accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "y.json"), []byte(`{"id":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dir); err == nil {
		t.Fatal("broken spec accepted")
	}
}

// Google AI Mode sometimes lists web results instead of answering.
func TestGoogleDeclined(t *testing.T) {
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	g, err := r.Get("google-ai")
	if err != nil {
		t.Fatal(err)
	}
	const list = "#### Here are top web results for exploring this topic:\n\nGitHub·https://github.com"
	for text, want := range map[string]bool{
		list:                                 true,
		"1 site\n\n" + list:                  true,
		"10 sites\n\n" + list:                true,
		"Here are the top web results for x": true,
		"10 sites worth a visit:\n\n- a":     false,
		"It printed this:\n\n" + list:        false,
		"3":                                  false,
	} {
		if got := g.Declined.MatchString(text); got != want {
			t.Errorf("%q: declined %t, want %t", text, got, want)
		}
	}
}

func TestAutoSpec(t *testing.T) {
	spec := func(auto string) error {
		_, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","auto":` + auto + `}`))
		return err
	}
	for _, ok := range []string{`null`, `{}`, `{"quality":100,"long_quality":1,"daily":3,"good":["code"],"weak":["search","bulk"]}`} {
		if err := spec(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`{"quality":101}`, `{"quality":-1}`, `{"long_quality":101}`, `{"daily":-1}`, `{"good":["cooking"]}`, `{"weak":["cooking"]}`,
		`{"good":["code"],"weak":["code"]}`, `{"loud_cap":true}`, `{"daily":3,"loud_cap":true}`,
	} {
		if err := spec(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := Parse([]byte(`{"id":"x","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","limit_selector":"l","auto":{"daily":3,"loud_cap":true}}`)); err != nil {
		t.Errorf("loud_cap with limit_selector: %v", err)
	}
	if _, err := Parse([]byte(`{"id":"auto","label":"x","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e"}`)); err == nil {
		t.Error("the id auto accepted")
	}

	a := AutoSpec{Quality: 90, LongQuality: 40}
	if a.Expect(LongChars) != 90 || a.Expect(LongChars+1) != 40 || !a.Follows(LongChars) || a.Follows(LongChars+1) {
		t.Error("long prompts")
	}
	if a = (AutoSpec{Quality: 60}); a.Expect(LongChars+1) != 60 || !a.Follows(LongChars+1) {
		t.Error("long_quality defaults to quality")
	}
}

func TestAutoAsDefault(t *testing.T) {
	r, err := Load("auto:code")
	if err != nil {
		t.Fatal(err)
	}
	if r.Choice() != "auto:code" || r.Default().ID != DefaultID {
		t.Fatalf("%s, %s", r.Choice(), r.Default().ID)
	}
	if _, err := Load("auto:cooking"); err == nil {
		t.Fatal("unknown tag accepted")
	}
	if r, _ = Load("mercury"); r.Choice() != "mercury" {
		t.Fatal(r.Choice())
	}
	// These may be private or were never up: a choice made for the user must
	// not end there.
	for _, id := range []string{"meta-ai", "bsc-alia"} {
		if s, _ := r.Get(id); s.Auto != nil {
			t.Errorf("auto may choose %s", id)
		}
	}
}

func TestParseOpenAI(t *testing.T) {
	ok := `{"id":"x","label":"X","api":{"kind":"openai","url":"https://a/v1","model":"m","key_env":"A_KEY|B_KEY"}}`
	if _, err := Parse([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"literal key": `{"id":"x","label":"X","api":{"kind":"openai","url":"https://a/v1","model":"m","key_env":"sk-or-v1-abc"}}`,
		"no model":    `{"id":"x","label":"X","api":{"kind":"openai","url":"https://a/v1"}}`,
		"own field":   `{"id":"x","label":"X","api":{"kind":"openai","url":"https://a/v1","model":"m","params":{"stream":true}}}`,
		"top_k":       `{"id":"x","label":"X","api":{"kind":"openai","url":"https://a/v1","model":"m","top_k":3}}`,
		"bad kind":    `{"id":"x","label":"X","api":{"kind":"grpc","url":"https://a/v1","model":"m"}}`,
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestContextTokens(t *testing.T) {
	parse := func(api, rest string) (*Spec, error) {
		return Parse([]byte(`{"id":"x","label":"X","api":{"kind":"openai","url":"http://127.0.0.1/v1","model":"m"` + api + `}` + rest + `}`))
	}
	for _, c := range []struct {
		api, rest      string
		chars, context int
	}{
		{"", "", 0, 0},
		{`,"context_tokens":65536`, "", 98304, 147456},
		{`,"context_tokens":65536`, `,"followup":{"max_chars":5000},"max_context":9000`, 5000, 9000},
	} {
		s, err := parse(c.api, c.rest)
		if err != nil || s.Followup.MaxChars != c.chars || s.MaxContext != c.context {
			t.Errorf("%s%s: %+v, %v", c.api, c.rest, s, err)
		}
	}
	if _, err := parse(`,"context_tokens":-1`, ""); err == nil {
		t.Error("a negative context_tokens passed")
	}
	if _, err := parse(`,"min_interval_ms":-1`, ""); err == nil {
		t.Error("a negative min_interval_ms passed")
	}
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.Specs() {
		if s.API != nil && s.API.GPU && s.Followup.MaxChars <= 8000 {
			t.Errorf("%s: a local model without its context window", s.ID)
		}
	}
}
