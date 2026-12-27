package filehost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fake answers one upload and records the form it got.
func fake(t *testing.T, answer string, code int) (*httptest.Server, *map[string]string) {
	t.Helper()
	got := map[string]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("form: %v", err)
		}
		got["path"] = r.URL.Path
		for k, v := range r.MultipartForm.Value {
			got[k] = v[0]
		}
		for k, fs := range r.MultipartForm.File {
			f, _ := fs[0].Open()
			b, _ := io.ReadAll(f)
			got["file:"+k] = fs[0].Filename + "=" + string(b)
		}
		w.WriteHeader(code)
		io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s, &got
}

var testFile = File{Name: "a.txt", Data: []byte("wrapi test")}

func TestCatbox(t *testing.T) {
	s, got := fake(t, "https://files.catbox.moe/abc.txt\n", 200)
	r, err := (&Catbox{Base: s.URL}).Upload(context.Background(), testFile, 0)
	if err != nil || r.URL != "https://files.catbox.moe/abc.txt" || !r.Expires.IsZero() {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	g := *got
	if g["path"] != "/user/api.php" || g["reqtype"] != "fileupload" || g["file:fileToUpload"] != "a.txt=wrapi test" {
		t.Fatalf("form = %v", g)
	}
	if _, err := (&Catbox{Base: s.URL}).Upload(context.Background(), testFile, time.Hour); !errors.Is(err, ErrExpiry) {
		t.Fatalf("expire on catbox: %v", err)
	}
}

func TestLitterboxRoundsUp(t *testing.T) {
	s, got := fake(t, "https://litter.catbox.moe/x.txt", 200)
	r, err := (&Litterbox{Base: s.URL}).Upload(context.Background(), testFile, 2*time.Hour)
	if err != nil || (*got)["time"] != "12h" || time.Until(r.Expires) < 11*time.Hour {
		t.Fatalf("r=%+v err=%v form=%v", r, err, *got)
	}
	if _, err := (&Litterbox{Base: s.URL}).Upload(context.Background(), testFile, 96*time.Hour); !errors.Is(err, ErrExpiry) {
		t.Fatalf("96h: %v", err)
	}
}

func TestZeroX0Hours(t *testing.T) {
	s, got := fake(t, "https://0x0.st/abc.txt\n", 200)
	if _, err := (&ZeroX0{Base: s.URL}).Upload(context.Background(), testFile, 90*time.Minute); err != nil {
		t.Fatal(err)
	}
	if (*got)["expires"] != "2" || (*got)["file:file"] != "a.txt=wrapi test" {
		t.Fatalf("form = %v", *got)
	}
}

func TestTmpFilesJSON(t *testing.T) {
	s, _ := fake(t, `{"status":"success","data":{"url":"http://tmpfiles.org/123/a.txt"}}`, 200)
	r, err := (&TmpFiles{Base: s.URL}).Upload(context.Background(), testFile, 0)
	if err != nil || r.URL != "https://tmpfiles.org/123/a.txt" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func TestBadAnswers(t *testing.T) {
	s, _ := fake(t, "<html>oops</html>", 200)
	if _, err := (&TempSh{Base: s.URL}).Upload(context.Background(), testFile, 0); err == nil {
		t.Fatal("HTML taken as a link")
	}
	s2, _ := fake(t, "uploads disabled", 503)
	_, err := (&ZeroX0{Base: s2.URL}).Upload(context.Background(), testFile, 0)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 503 || !strings.Contains(err.Error(), "uploads disabled") {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoFallsThrough(t *testing.T) {
	bad, _ := fake(t, "No file!", 412)
	good, _ := fake(t, "https://temp.sh/x/a.txt", 200)
	r, err := uploadAny(context.Background(), []Host{&Litterbox{Base: bad.URL}, &TempSh{Base: good.URL}}, testFile, 0)
	if err != nil || r.Host != "tempsh" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	_, err = uploadAny(context.Background(), []Host{&Litterbox{Base: bad.URL}}, testFile, 0)
	if err == nil || !strings.Contains(err.Error(), "litterbox") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseExpiry(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "90m": 90 * time.Minute, "3d": 72 * time.Hour, "12h": 12 * time.Hour} {
		if got, err := ParseExpiry(in); err != nil || got != want {
			t.Errorf("%q = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"x", "-1h", "0d", "1.5d"} {
		if _, err := ParseExpiry(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestRegistry(t *testing.T) {
	if _, err := Get("nope"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, n := range Names() {
		if seen[n] {
			t.Fatalf("duplicate %s", n)
		}
		seen[n] = true
	}
}
