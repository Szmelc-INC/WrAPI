package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wrapi/internal/driver"
)

// timeoutServer is a server whose registry carries one driver with its own
// "timeout_s" default, next to the builtin ones without one.
func timeoutServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	body := `{"id":"slow-site","label":"Slow","timeout_s":150,"start":{"url":"u","wait_selector":"w"},"state_js":"s","extract_js":"e"}`
	if err := os.WriteFile(filepath.Join(dir, "slow.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string]string{"gpu-plain": "", "gpu-own": `"timeout_s":200,`} {
		gpu := `{"id":"` + name + `","label":"GPU",` + extra + `"api":{"kind":"openai","url":"http://127.0.0.1:1/v1","home":"http://127.0.0.1:1","model":"m","gpu":true}}`
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(gpu), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := driver.Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{opt: Options{Timeout: 90 * time.Second}, drivers: reg}
}

func TestTimeoutFor(t *testing.T) {
	s := timeoutServer(t)

	cases := []struct {
		name               string
		seconds, promptLen int
		driverIDs          string
		want               time.Duration
	}{
		{"explicit wins over everything", 30, 999_999, "slow-site", 30 * time.Second},
		{"driver default", 0, 0, "slow-site", 150 * time.Second},
		{"slowest of a list wins", 0, 0, "meta-ai,slow-site", 150 * time.Second},
		{"reversed list too", 0, 0, "slow-site,meta-ai", 150 * time.Second},
		{"server default for a short prompt", 0, 5_000, "meta-ai", 90 * time.Second},
		{"stretch at 12k chars", 0, 12_000, "meta-ai", 120 * time.Second},
		{"stretch at 30k chars", 0, 30_000, "meta-ai", 240 * time.Second},
		{"stretch at 60k chars (lumo size)", 0, 60_000, "meta-ai", 360 * time.Second},
		{"stretch beats a smaller driver default", 0, 60_000, "slow-site", 360 * time.Second},
		{"a GPU driver without its own waits for a model swap", 0, 12_000, "gpu-plain", driver.GPUTimeoutS * time.Second},
		{"a GPU driver's own default wins", 0, 0, "gpu-own", 200 * time.Second},
		{"unknown driver (auto/pool member) falls back", 0, 0, "auto", 90 * time.Second},
	}
	for _, c := range cases {
		if got := s.timeoutFor(c.seconds, c.promptLen, c.driverIDs); got != c.want {
			t.Errorf("%s: timeoutFor(%d, %d, %q) = %v, want %v", c.name, c.seconds, c.promptLen, c.driverIDs, got, c.want)
		}
	}

	// A nil registry (tests, minimal servers) must not panic and must still
	// stretch by prompt length.
	bare := &Server{opt: Options{Timeout: 90 * time.Second}}
	if got := bare.timeoutFor(0, 60_000, "slow-site"); got != 360*time.Second {
		t.Errorf("nil registry: got %v, want 360s", got)
	}
}

// Clients that time replies themselves learn what a GPU driver needs.
func TestModelsMinReply(t *testing.T) {
	s := timeoutServer(t)
	s.health = newHealth()
	w := httptest.NewRecorder()
	s.handleModels(w, httptest.NewRequest("GET", "/v1/models", nil))
	var out struct {
		Data []struct {
			Wrapi struct {
				ID        string `json:"id"`
				MinReplyS int    `json:"min_reply_s"`
			} `json:"wrapi"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, d := range out.Data {
		got[d.Wrapi.ID] = d.Wrapi.MinReplyS
	}
	if got["gpu-plain"] != 600 || got["gpu-own"] != 200 || got["slow-site"] != 0 {
		t.Errorf("min_reply_s: %v", got)
	}
}
