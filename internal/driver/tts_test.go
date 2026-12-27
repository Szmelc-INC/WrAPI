package driver

import (
	"strings"
	"testing"
)

func TestParseTTS(t *testing.T) {
	base := `{"id":"x","label":"X","start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e","tts":%s}`
	for _, c := range []struct{ tts, err string }{
		{`{"button":"b","capture":"mediasource"}`, ""},
		{`{"button":"b","capture":"response","url_re":"/synth"}`, ""},
		{`{"capture":"response"}`, "tts.button"},
		{`{"button":"b","capture":"tape"}`, "tts.capture"},
		{`{"button":"b","capture":"response","url_re":"("}`, "tts.url_re"},
		{`{"button":"b","capture":"response","prompt":"say it"}`, "{text}"},
	} {
		s, err := Parse([]byte(strings.Replace(base, "%s", c.tts, 1)))
		if c.err == "" {
			if err != nil {
				t.Fatalf("%s: %v", c.tts, err)
			}
			if !strings.Contains(s.TTS.Prompt, "{text}") {
				t.Fatalf("%s: no default prompt", c.tts)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Fatalf("%s: want error about %s, got %v", c.tts, c.err, err)
		}
	}
	if s, _ := Parse([]byte(strings.Replace(base, "%s", `{"button":"b","capture":"response","url_re":"/synth"}`, 1))); !s.TTS.URLMatch.MatchString("https://x/synth?a") {
		t.Fatal("url_re not compiled")
	}
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := r.Get("gemini"); g.TTS == nil || g.TTS.Capture != "mediasource" {
		t.Fatal("gemini must read aloud")
	}
}
