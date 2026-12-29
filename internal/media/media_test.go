package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const jpeg, mp3, png = "\xff\xd8\xff\xe0 picture", "ID3\x04 sound", "\x89PNG\r\n\x1a\n picture"

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func fixed(id, data string, err error, calls *[]string) Provider {
	return Provider{ID: id, Kinds: []Kind{Image}, make: func(context.Context, Request) ([]byte, error) {
		*calls = append(*calls, id)
		return []byte(data), err
	}}
}

func TestAuto(t *testing.T) {
	var calls []string
	manual := fixed("manual", jpeg, nil, &calls)
	manual.Manual = true
	keyed := fixed("keyed", jpeg, nil, &calls)
	keyed.Env = []string{"WRAPI_TEST_UNSET_KEY"}
	pool1 := fixed("pool1", "", fmt.Errorf("%w (x)", ErrQuota), &calls)
	pool2 := fixed("pool2", jpeg, nil, &calls)
	pool1.Pool, pool2.Pool = "p", "p"
	html := fixed("html", "<html>oops</html>", nil, &calls)
	good := fixed("good", jpeg, nil, &calls)
	ps := []Provider{manual, keyed, pool1, pool2, html, good}

	r, err := generate(context.Background(), ps, "auto", Request{Kind: Image, Prompt: "x"})
	if err != nil || r.Provider != "good" || r.Mime != "image/jpeg" || r.Seed == 0 {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if got := strings.Join(calls, " "); got != "pool1 html good" {
		t.Errorf("called %q", got)
	}
	if _, err := generate(context.Background(), ps, "html", Request{Kind: Image, Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "text/html") {
		t.Errorf("html as a picture: %v", err)
	}
	if _, err := generate(context.Background(), ps, "keyed", Request{Kind: Image, Prompt: "x"}); !errors.Is(err, ErrKey) {
		t.Errorf("missing key: %v", err)
	}
	if _, err := generate(context.Background(), ps, "nope", Request{Kind: Image, Prompt: "x"}); !errors.Is(err, ErrUnknown) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := generate(context.Background(), ps[:1], "", Request{Kind: Image, Prompt: "x"}); err == nil {
		t.Error("only a manual provider: want an error")
	}
	if _, err := generate(context.Background(), ps, "", Request{Kind: Image, Prompt: " "}); err == nil {
		t.Error("empty prompt accepted")
	}
}

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range Providers() {
		if p.ID == "" || p.Label == "" || p.Limits == "" || len(p.Kinds) == 0 || p.make == nil || seen[p.ID] {
			t.Errorf("bad or duplicate entry %q", p.ID)
		}
		seen[p.ID] = true
	}
	for _, k := range Kinds {
		auto := 0
		for _, p := range For(k) {
			if !p.Manual && len(p.Env) == 0 {
				auto++
			}
		}
		if auto == 0 {
			t.Errorf("no keyless provider for %s", k)
		}
	}
}

// The events are what innoai/Edge-TTS and a used-up ZeroGPU sent on 2026-12-28.
func TestSpace(t *testing.T) {
	done := `{"msg":"process_completed","output":{"data":[{"path":"/tmp/gradio/ab/a b.mp3","url":"https://evil.example/x"},{"visible":false,"value":""}]},"success":true,"title":null}`
	quota := `{"msg":"process_completed","output":{"error":"You have exceeded your ZeroGPU runs limit.","title":"ZeroGPU quota exceeded"},"success":false,"title":"ZeroGPU quota exceeded"}`
	var event string
	var joined map[string]any
	u := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config":
			io.WriteString(w, `{"api_prefix":"/gradio_api","dependencies":[{"id":3,"api_name":false},{"id":7,"api_name":"go"}]}`)
		case "/gradio_api/queue/join":
			json.NewDecoder(r.Body).Decode(&joined)
			io.WriteString(w, `{"event_id":"e"}`)
		case "/gradio_api/queue/data":
			if r.URL.Query().Get("session_hash") != joined["session_hash"] {
				t.Error("another session")
			}
			fmt.Fprintf(w, "data: {\"msg\":\"estimation\"}\n\ndata: %s\n\n", event)
		case "/gradio_api/file=/tmp/gradio/ab/a b.mp3":
			io.WriteString(w, mp3)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	s := space{u, "go", func(r Request) []any { return []any{r.Prompt} }}
	event = done
	b, err := s.make(context.Background(), Request{Prompt: "hi"})
	if err != nil || string(b) != mp3 || joined["fn_index"] != 7.0 || fmt.Sprint(joined["data"]) != "[hi]" {
		t.Fatalf("b=%q err=%v joined=%v", b, err, joined)
	}
	event = quota
	if _, err := s.make(context.Background(), Request{}); !errors.Is(err, ErrQuota) {
		t.Errorf("quota: %v", err)
	}
	event = `{"msg":"process_completed","output":{"error":null},"success":false}`
	if _, err := s.make(context.Background(), Request{}); err == nil || errors.Is(err, ErrQuota) {
		t.Errorf("failure: %v", err)
	}
	event = `{"msg":"heartbeat"}`
	if _, err := s.make(context.Background(), Request{}); err == nil {
		t.Error("stream closed early: want an error")
	}
	s.API = "gone"
	if _, err := s.make(context.Background(), Request{}); err == nil {
		t.Error("missing function: want an error")
	}
	if p := filePath([]any{map[string]any{"video": map[string]any{"path": "/v.mp4"}, "subtitles": nil}, 5.0}); p != "/v.mp4" {
		t.Errorf("video path %q", p)
	}
}

func TestPollinations(t *testing.T) {
	calls := 0
	u := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 { // full, then free
			w.WriteHeader(503)
			return
		}
		if r.URL.Path != "/prompt/a/b? c" || r.URL.Query().Get("seed") != "9" || r.URL.Query().Get("width") != "64" {
			t.Errorf("asked for %s", r.URL)
		}
		io.WriteString(w, jpeg)
	})
	if b, err := pollinations(u, time.Millisecond)(context.Background(), Request{Prompt: "a/b? c", Seed: 9, Width: 64}); err != nil || string(b) != jpeg {
		t.Fatalf("%q %v", b, err)
	}
}

func TestWorkersAI(t *testing.T) {
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acc")
	t.Setenv("CLOUDFLARE_API_KEY", "k3y")
	status := 200
	u := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k3y" {
			t.Error("no key sent")
		}
		// As the live API does: anything it does not know is refused.
		if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), "seed") {
			t.Errorf("sent a seed: %s", b)
		}
		w.WriteHeader(status)
		switch {
		case status != 200:
			io.WriteString(w, `{"errors":[{"message":"used up"}]}`)
		case r.URL.Path == "/accounts/acc/ai/run/@cf/deepgram/aura-1":
			io.WriteString(w, mp3)
		default:
			fmt.Fprintf(w, `{"result":{"image":%q}}`, base64.StdEncoding.EncodeToString([]byte(jpeg)))
		}
	})
	gen := workersAI(u)
	if b, err := gen(context.Background(), Request{Kind: Image, Prompt: "x", Seed: 5}); err != nil || string(b) != jpeg {
		t.Errorf("image %q %v", b, err)
	}
	if b, err := gen(context.Background(), Request{Kind: Speech, Prompt: "x"}); err != nil || string(b) != mp3 {
		t.Errorf("speech %q %v", b, err)
	}
	if _, err := gen(context.Background(), Request{Kind: Image, Model: "@cf/../../x"}); err == nil {
		t.Error("path in the model accepted")
	}
	if _, err := gen(context.Background(), Request{Kind: Image, Prompt: "x", Width: 512}); err == nil {
		t.Error("a size it cannot make was accepted")
	}
	for code, want := range map[int]error{429: ErrQuota, 401: ErrKey} {
		status = code
		if _, err := gen(context.Background(), Request{Kind: Image}); !errors.Is(err, want) || !strings.Contains(err.Error(), "used up") || strings.Contains(err.Error(), "k3y") {
			t.Errorf("%d: %v", code, err)
		}
	}
}

func TestGeminiTTS(t *testing.T) {
	mime := "audio/wav"
	data := string(wav([]byte{1, 2}, 24000))
	u := serve(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":%q,"data":%q}}]}}]}`, mime, base64.StdEncoding.EncodeToString([]byte(data)))
	})
	want := data
	for range 2 { // a WAV file, then bare PCM
		b, err := geminiTTS(u)(context.Background(), Request{Prompt: "x"})
		if err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", mime, b, err)
		}
		mime, data = "audio/L16;codec=pcm;rate=24000", "\x01\x02"
	}
}

func TestHorde(t *testing.T) {
	checks, deleted := 0, false
	done := true
	var u string
	u = serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "DELETE":
			deleted = true
			io.WriteString(w, "{}")
		case r.URL.Path == "/generate/async":
			io.WriteString(w, `{"id":"j1"}`)
		case r.URL.Path == "/generate/check/j1":
			checks++
			fmt.Fprintf(w, `{"done":%v,"is_possible":true}`, done && checks > 1)
		case r.URL.Path == "/generate/status/j1":
			fmt.Fprintf(w, `{"generations":[{"img":%q}]}`, base64.StdEncoding.EncodeToString([]byte(png)))
		}
	})
	if b, err := horde(u, time.Millisecond, time.Minute)(context.Background(), Request{Prompt: "x"}); err != nil || string(b) != png || checks != 2 {
		t.Fatalf("%q %v after %d checks", b, err, checks)
	}
	done = false
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := horde(u, time.Millisecond, time.Minute)(ctx, Request{Prompt: "x"}); !errors.Is(err, context.DeadlineExceeded) || !deleted {
		t.Errorf("timeout: err=%v deleted=%v", err, deleted)
	}
}

func TestHordeImpossible(t *testing.T) {
	checks, back, deleted := 0, true, false
	u := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "DELETE":
			deleted = true
			io.WriteString(w, "{}")
		case r.URL.Path == "/generate/async":
			io.WriteString(w, `{"id":"j1"}`)
		case r.URL.Path == "/generate/check/j1":
			checks++
			fmt.Fprintf(w, `{"done":%v,"is_possible":%v}`, back && checks > 3, back && checks > 2)
		case r.URL.Path == "/generate/status/j1":
			fmt.Fprintf(w, `{"generations":[{"img":%q}]}`, base64.StdEncoding.EncodeToString([]byte(png)))
		}
	})
	// A volunteer comes back within the grace period.
	if b, err := horde(u, time.Millisecond, time.Minute)(context.Background(), Request{Prompt: "x"}); err != nil || string(b) != png || deleted {
		t.Fatalf("%q %v deleted=%v", b, err, deleted)
	}
	// Nobody comes back: give up and cancel the job.
	back = false
	if _, err := horde(u, time.Millisecond, 20*time.Millisecond)(context.Background(), Request{Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "no volunteer") || !deleted {
		t.Errorf("err=%v deleted=%v", err, deleted)
	}
}

func TestSave(t *testing.T) {
	dir := t.TempDir()
	r := Result{Data: []byte(jpeg), Ext: "jpg"}
	for in, want := range map[string]string{"a": "a.jpg", "b.png": "b.png"} {
		p, err := r.Save(filepath.Join(dir, in))
		if err != nil || filepath.Base(p) != want {
			t.Fatalf("%s: %q %v", in, p, err)
		}
		if b, _ := os.ReadFile(p); string(b) != jpeg {
			t.Errorf("%s: %q", in, b)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 2 {
		t.Errorf("%d files left", len(left))
	}
}

func TestSniff(t *testing.T) {
	for in, want := range map[string]string{
		"RIFF0000WEBP": "image/webp", "RIFF0000WAVE": "audio/wav", "\x00\x00\x00\x1cftypisom": "video/mp4",
		"\xff\xf3\x84": "audio/mpeg", `{"error":1}`: "text/plain", "": "text/plain",
	} {
		if got, _ := sniff([]byte(in)); got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
}
