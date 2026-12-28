package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
)

func ttsServer(t *testing.T) *Server {
	t.Helper()
	r, err := driver.Load("")
	if err != nil {
		t.Fatal(err)
	}
	return &Server{drivers: r, opt: Options{Pool: []string{"router/fast", "chatgpt", "gemini"}}}
}

func TestTTSDrivers(t *testing.T) {
	s := ttsServer(t)
	for _, choice := range []string{"", "pool", " pool "} {
		ids, err := s.ttsDrivers(choice)
		if err != nil || len(ids) == 0 || ids[0] != "gemini" || slices.Contains(ids, "chatgpt") {
			t.Fatalf("%q: %v %v", choice, ids, err)
		}
	}
	if ids, err := s.ttsDrivers("wrapi/gemini"); err != nil || !slices.Equal(ids, []string{"gemini"}) {
		t.Fatalf("named: %v %v", ids, err)
	}
	if _, err := s.ttsDrivers("chatgpt"); !errors.Is(err, engine.ErrNoTTS) {
		t.Fatalf("chatgpt does not read aloud yet: %v", err)
	}
	if _, err := s.ttsDrivers("router/fast"); !errors.Is(err, engine.ErrNoTTS) {
		t.Fatalf("the router does not read aloud: %v", err)
	}
	if _, err := s.ttsDrivers("nope"); !errors.Is(err, driver.ErrUnknown) {
		t.Fatalf("unknown driver: %v", err)
	}
}

func TestSpeechRequestChecks(t *testing.T) {
	s := ttsServer(t)
	for body, want := range map[string]string{
		`{"input":"  "}`:                         "input is empty",
		`{"input":"hi","response_format":"ogg"}`: "response_format",
		`{"input":"hi","model":"wrapi/chatgpt"}`: "read-aloud",
		`{"input":"hi","driver":"nope"}`:         "nope",
	} {
		rr := post(s.handleSpeech, "/v1/audio/speech", body, nil)
		if rr.Code < http.StatusBadRequest || !strings.Contains(rr.Body.String(), want) {
			t.Fatalf("%s: %d %s", body, rr.Code, rr.Body.String())
		}
	}
}
