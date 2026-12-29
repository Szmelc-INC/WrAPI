package driver

import (
	"strings"
	"testing"
)

func TestOnHosts(t *testing.T) {
	hosts := []string{"agnai.chat"}
	for raw, want := range map[string]bool{
		"https://agnai.chat/chat/1":        true,
		"https://AGNAI.chat:443/":          true,
		"https://www.agnai.chat/":          true,
		"https://notagnai.chat/":           false,
		"https://agnai.chat.example.com/":  false,
		"https://ads.example/?agnai.chat":  false,
		"https://agnai.chat@ads.example/x": false,
		"%":                                false,
	} {
		if got := OnHosts(raw, hosts); got != want {
			t.Errorf("OnHosts(%q) = %v", raw, got)
		}
	}
}

func TestStayOnField(t *testing.T) {
	const web = `{"id":"x","label":"x","start":{"url":"https://a.example/"},"state_js":"s","extract_js":"e","stay_on":HOSTS}`
	const spec = `"wait_selector":"#x","url"`
	for hosts, ok := range map[string]bool{
		`["a.example"]`: true, `["example"]`: true, `["b.example","a.example"]`: true, `[]`: true,
		`["b.example"]`: false, `[""]`: false, `["https://a.example"]`: false, `["A.example"]`: false, `["a.example/"]`: false,
	} {
		b := strings.Replace(strings.Replace(web, `"url"`, spec, 1), "HOSTS", hosts, 1)
		if _, err := Parse([]byte(b)); (err == nil) != ok {
			t.Errorf("stay_on %s: %v", hosts, err)
		}
	}
}
