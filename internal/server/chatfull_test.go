package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"wrapi/internal/engine"
)

func TestChatFullCode(t *testing.T) {
	w := httptest.NewRecorder()
	respondErr(w, fmt.Errorf("A: %w: start anew", engine.ErrChatFull))
	var out struct{ Error, Code string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusUnprocessableEntity || out.Code != "chat_full" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	respondErr(w, engine.ErrTooLong)
	out.Code = ""
	if w.Code != http.StatusRequestEntityTooLarge || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
