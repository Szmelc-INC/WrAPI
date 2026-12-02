package cloud

import (
	"slices"
	"strings"
	"testing"
)

func TestCatalogValid(t *testing.T) {
	ps, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	backends := map[string]bool{}
	for _, p := range ps {
		if p.Backend == "tunnel" {
			backends[p.ID] = true
		}
	}
	// Every tunnel backend has a catalog entry and the reverse.
	for _, tn := range Tunnels {
		if !backends[tn.ID] {
			t.Errorf("tunnel %s has no catalog entry with backend tunnel", tn.ID)
		}
		delete(backends, tn.ID)
	}
	if len(backends) > 0 {
		t.Errorf("catalog entries without a tunnel backend: %v", backends)
	}
}

func TestValidateRejects(t *testing.T) {
	ok := Provider{ID: "x", Label: "X", Category: "static", Account: "none", Status: "active", Runs: "r", Limits: "l", URL: "https://x"}
	for name, mut := range map[string]func(*Provider){
		"category":     func(p *Provider) { p.Category = "nope" },
		"account":      func(p *Provider) { p.Account = "maybe" },
		"status":       func(p *Provider) { p.Status = "dead" },
		"url":          func(p *Provider) { p.URL = "http://x" },
		"missing":      func(p *Provider) { p.Limits = "" },
		"dead backend": func(p *Provider) { p.Status, p.Backend = "gone", "tunnel" },
	} {
		p := ok
		mut(&p)
		if validate([]Provider{p}) == nil {
			t.Errorf("%s: invalid entry accepted", name)
		}
	}
	if err := validate([]Provider{ok, ok}); err == nil {
		t.Error("duplicate id accepted")
	}
	if err := validate([]Provider{ok}); err != nil {
		t.Error(err)
	}
}

func TestFilter(t *testing.T) {
	ps, _ := Catalog()
	var none []string
	for _, p := range ps {
		if (Filter{Account: "none"}).Match(p) {
			none = append(none, p.ID)
		}
		if (Filter{}).Match(p) && (p.Status == "gone" || p.Status == "trial") {
			t.Errorf("%s (%s) listed without -all", p.ID, p.Status)
		}
	}
	if !slices.Contains(none, "pinggy") || slices.Contains(none, "ngrok") {
		t.Errorf("account=none gave %v", none)
	}
	if !(Filter{Account: "account"}).Match(Provider{Account: "none", Status: "active"}) {
		t.Error("account filter must include offers that need less")
	}
}

// Output captured from a real `ssh … free.pinggy.io` session.
const pinggyOutput = `Allocated port 1 for remote forward to 127.0.0.1:18999
You are not authenticated.
Your tunnel will expire in 60 minutes. Upgrade to Pinggy Pro to get unrestricted tunnels. https://dashboard.pinggy.io
https://vdglz-79-241-16-186.free.pinggy.net
https://wkpbx-79-241-16-186.run.pinggy-free.link`

func urls(t *testing.T, id, out string) []string {
	tn, err := FindTunnel(id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if u := tn.URL(l); u != "" {
			got = append(got, u)
		}
	}
	return got
}

func TestPinggyURLs(t *testing.T) {
	got := urls(t, "pinggy", pinggyOutput)
	want := []string{"https://vdglz-79-241-16-186.free.pinggy.net", "https://wkpbx-79-241-16-186.run.pinggy-free.link"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTryCloudflareURLs(t *testing.T) {
	out := `2026-12-02T10:00:00Z INF Requesting new quick Tunnel on trycloudflare.com...
2026-12-02T10:00:01Z INF +--------------------------------------------------------------------------------------------+
2026-12-02T10:00:01Z INF |  Your quick Tunnel has been created! Visit it at (it may take some time to be reachable):  |
2026-12-02T10:00:01Z INF |  https://lazy-river-moon-stone.trycloudflare.com                                           |
2026-12-02T10:00:01Z INF +--------------------------------------------------------------------------------------------+
2026-12-02T10:00:02Z ERR failed to reach https://api.trycloudflare.com`
	got := urls(t, "trycloudflare", out)
	if !slices.Equal(got, []string{"https://lazy-river-moon-stone.trycloudflare.com"}) {
		t.Errorf("got %v", got)
	}
}

func TestPinggyArgsHideUserIdentity(t *testing.T) {
	tn, _ := FindTunnel("pinggy")
	args := strings.Join(tn.args("/state", "::1", 8787), " ")
	for _, want := range []string{"-F /dev/null", "-i /state/tunnel_ed25519", "IdentitiesOnly=yes", "IdentityAgent=none", "UserKnownHostsFile=/state/known_hosts", "-R 0:[::1]:8787"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
}

func TestFindTunnelUnknown(t *testing.T) {
	if _, err := FindTunnel("nope"); err == nil {
		t.Error("unknown tunnel accepted")
	}
}
