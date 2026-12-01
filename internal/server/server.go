// Package server exposes the engine as a localhost JSON HTTP API: the
// native WRAPI endpoints plus an OpenAI-compatible /v1/chat/completions
// (with SSE streaming), so stock LLM tooling can talk to web AI chats.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/profile"

	pw "github.com/mxschmitt/playwright-go"
)

// maxBody bounds request bodies.
const maxBody = 8 << 20

// Options configures the server.
type Options struct {
	Timeout  time.Duration  // default per-request timeout
	Token    string         // bearer token; empty disables the check
	Profiles *profile.Store // for switching profiles by name
}

// Server wires engine calls to HTTP handlers.
type Server struct {
	eng *engine.Engine
	opt Options
	mux *http.ServeMux

	started time.Time
}

// New builds the handler set. All endpoints speak JSON (except the debug
// screenshot/HTML ones, which return raw bytes).
func New(e *engine.Engine, opt Options) *Server {
	s := &Server{eng: e, opt: opt, mux: http.NewServeMux(), started: time.Now()}
	s.mux.HandleFunc("GET /health", s.handleHealth)
	// OpenAI-compatible surface.
	s.mux.HandleFunc("GET /v1/models", s.handleModels)
	s.mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	// Native surface.
	s.mux.HandleFunc("POST /v1/ask", s.prompt(engine.Fresh))
	s.mux.HandleFunc("POST /v1/say", s.prompt(engine.Auto))
	s.mux.HandleFunc("POST /v1/followup", s.prompt(engine.Followup))
	s.mux.HandleFunc("GET /v1/sessions", s.handleSessions)
	s.mux.HandleFunc("POST /v1/sessions", s.handleSessionCreate)
	s.mux.HandleFunc("DELETE /v1/sessions", s.handleSessionDelete)
	s.mux.HandleFunc("POST /v1/reset", s.handleReset)
	s.mux.HandleFunc("GET /v1/window", s.handleWindowGet)
	s.mux.HandleFunc("POST /v1/window", s.handleWindowPlace)
	s.mux.HandleFunc("POST /v1/login", s.handleLogin)
	s.mux.HandleFunc("GET /v1/browser", s.handleBrowserGet)
	s.mux.HandleFunc("POST /v1/browser", s.handleBrowserControl)
	s.mux.HandleFunc("POST /v1/profile", s.handleProfileSwitch)
	s.mux.HandleFunc("GET /v1/screenshot", s.handleScreenshot)
	s.mux.HandleFunc("GET /v1/page.html", s.handlePageHTML)
	return s
}

// ServeHTTP guards the API: it controls logged-in browser sessions, so web
// pages the user happens to visit must not reach it (CSRF, DNS rebinding).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if msg := s.reject(r); msg != "" {
		respondError(w, http.StatusForbidden, msg)
		return
	}
	if t := s.opt.Token; t != "" {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(t)) != 1 {
			respondError(w, http.StatusUnauthorized, "missing or wrong bearer token")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	s.mux.ServeHTTP(w, r)
}

func (s *Server) reject(r *http.Request) string {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || !loopback(u.Hostname()) {
			return "cross-origin requests are not allowed"
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return "cross-site requests are not allowed"
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	// A rebound DNS name reaches us with its own Host; plain IPs cannot be
	// rebound, and a token makes the check redundant.
	if s.opt.Token == "" && !loopback(host) && net.ParseIP(host) == nil {
		return "unexpected Host header"
	}
	return ""
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// --- OpenAI-compatible ---

type chatMessage struct {
	Role    string      `json:"role"`
	Content chatContent `json:"content"`
}

// chatContent accepts both a plain string and the content-parts array.
type chatContent string

func (c *chatContent) UnmarshalJSON(b []byte) error {
	var text string
	if json.Unmarshal(b, &text) == nil {
		*c = chatContent(text)
		return nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(b, &parts); err != nil {
		return errors.New("message content must be a string or an array of parts")
	}
	var texts []string
	for _, p := range parts {
		if p.Type != "text" {
			return fmt.Errorf("content part type %q is not supported", p.Type)
		}
		texts = append(texts, p.Text)
	}
	*c = chatContent(strings.Join(texts, "\n"))
	return nil
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	Session  string        `json:"session"` // WRAPI extension: conversation to use
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	drivers := s.eng.Drivers().List()
	data := make([]map[string]any, 0, len(drivers))
	for _, d := range drivers {
		data = append(data, map[string]any{
			"id": d["id"], "object": "model",
			"created": 1730000000, "owned_by": "wrapi",
			"wrapi": d,
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// modelDriver maps an OpenAI model name ("wrapi/<driver>", a bare driver
// id, "wrapi" or empty) to a driver id; "" means the default.
func modelDriver(model string) string {
	if i := strings.Index(model, "/"); i >= 0 {
		return model[i+1:]
	}
	if model == "wrapi" {
		return ""
	}
	return model
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if !decode(w, r, &req) {
		return
	}
	last := -1
	for i, m := range req.Messages {
		if m.Role == "user" && strings.TrimSpace(string(m.Content)) != "" {
			last = i
		}
	}
	if last < 0 {
		respondError(w, http.StatusBadRequest, "no user message found")
		return
	}

	// An explicit session keeps site-side context via follow-ups; without
	// one the transcript is flattened into a one-shot conversation.
	var sess *engine.Session
	var err error
	if req.Session != "" {
		sess, err = s.eng.Session(req.Session, modelDriver(req.Model))
	} else {
		sess, err = s.eng.Ephemeral(modelDriver(req.Model))
	}
	if err != nil {
		respondErr(w, err)
		return
	}
	defer s.eng.Discard(sess)
	prompt := string(req.Messages[last].Content)
	if sess.Turns() == 0 && len(req.Messages) > 1 {
		prompt = flattenTranscript(req.Messages)
	}

	created := time.Now().Unix()
	id := fmt.Sprintf("chatcmpl-%s-%d", sess.ID, time.Now().UnixNano())
	model := "wrapi/" + sess.Driver
	extras := func(a *engine.Answer) map[string]any {
		return map[string]any{"sources": a.Sources, "url": a.URL, "session": sess.ID, "mode": a.Mode, "partial": a.Partial}
	}

	if !req.Stream {
		a, err := s.eng.Ask(r.Context(), sess, engine.Auto, prompt, s.opt.Timeout, nil)
		if err != nil {
			respondErr(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": model,
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": a.Answer},
				"finish_reason": finishReason(a),
			}},
			"usage": roughUsage(prompt, a.Answer),
			"wrapi": extras(a),
		})
		return
	}

	// The status line waits for the first text, so early failures still get
	// a proper HTTP status.
	out := &stream{w: w, contentType: "text/event-stream"}
	chunk := func(delta map[string]any, finish any) map[string]any {
		return map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
	}
	sse := func(v any) {
		b, _ := json.Marshal(v)
		out.write("data: " + string(b) + "\n\n")
	}
	first := true
	a, err := s.eng.Ask(r.Context(), sess, engine.Auto, prompt, s.opt.Timeout, func(d string) {
		delta := map[string]any{"content": d}
		if first {
			delta["role"], first = "assistant", false
		}
		sse(chunk(delta, nil))
	})
	if err != nil {
		if !out.started {
			respondErr(w, err)
			return
		}
		sse(map[string]any{"error": map[string]any{"message": err.Error(), "type": "wrapi_error"}})
		out.write("data: [DONE]\n\n")
		return
	}
	// The final chunk carries WRAPI extras (sources etc.) as a non-standard
	// field that OpenAI clients simply ignore.
	fin := chunk(map[string]any{}, finishReason(a))
	fin["wrapi"] = extras(a)
	sse(fin)
	out.write("data: [DONE]\n\n")
}

func finishReason(a *engine.Answer) string {
	if a.Partial {
		return "length"
	}
	return "stop"
}

// flattenTranscript renders a multi-message transcript as a single prompt
// for a fresh (context-free) query.
func flattenTranscript(msgs []chatMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case "system", "developer":
			fmt.Fprintf(&b, "[Instructions] %s\n", m.Content)
		case "assistant":
			fmt.Fprintf(&b, "Assistant: %s\n", m.Content)
		default:
			fmt.Fprintf(&b, "User: %s\n", m.Content)
		}
	}
	b.WriteString("\nUsing the conversation above as context, answer the last user message.")
	return b.String()
}

func roughUsage(prompt, completion string) map[string]any {
	pt, ct := len(prompt)/4, len(completion)/4
	return map[string]any{
		"prompt_tokens": pt, "completion_tokens": ct,
		"total_tokens": pt + ct,
	}
}

// --- native WRAPI endpoints ---

type askRequest struct {
	Prompt    string `json:"prompt"`
	Stream    bool   `json:"stream,omitempty"`
	Session   string `json:"session,omitempty"`
	Ephemeral bool   `json:"ephemeral,omitempty"` // one-shot: no session, tab closed afterwards
	Driver    string `json:"driver,omitempty"`
	TimeoutS  int    `json:"timeout_s,omitempty"`
}

// prompt serves /v1/ask, /v1/say and /v1/followup. Streaming replies are
// NDJSON: delta objects, terminated by one full result object.
func (s *Server) prompt(mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req askRequest
		if !decode(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Prompt) == "" {
			respondError(w, http.StatusBadRequest, `field "prompt" is required`)
			return
		}
		var sess *engine.Session
		var err error
		switch {
		case req.Ephemeral && mode == engine.Fresh:
			sess, err = s.eng.Ephemeral(req.Driver)
		case mode == engine.Followup:
			sess, err = s.eng.Find(req.Session)
		default:
			sess, err = s.eng.Session(req.Session, req.Driver)
		}
		if err != nil {
			respondErr(w, err)
			return
		}
		defer s.eng.Discard(sess)
		timeout := s.opt.Timeout
		if req.TimeoutS > 0 {
			timeout = time.Duration(req.TimeoutS) * time.Second
		}

		start := time.Now()
		out := &stream{w: w, contentType: "application/x-ndjson; charset=utf-8"}
		line := func(v any) {
			b, _ := json.Marshal(v)
			out.write(string(b) + "\n")
		}
		var onDelta func(string)
		if req.Stream {
			onDelta = func(d string) { line(map[string]any{"delta": d}) }
		}
		a, err := s.eng.Ask(r.Context(), sess, mode, req.Prompt, timeout, onDelta)
		if err != nil {
			if out.started {
				line(map[string]any{"error": err.Error()})
			} else {
				respondErr(w, err)
			}
			return
		}
		result := map[string]any{
			"answer": a.Answer, "sources": a.Sources, "url": a.URL, "mode": a.Mode, "partial": a.Partial,
			"session": sess.ID, "driver": sess.Driver, "elapsed_ms": time.Since(start).Milliseconds(),
		}
		if req.Stream {
			line(result)
		} else {
			respondJSON(w, http.StatusOK, result)
		}
	}
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"sessions": s.eng.Sessions()})
}

func (s *Server) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Driver string `json:"driver"`
	}
	if !decode(w, r, &req) {
		return
	}
	sess, err := s.eng.NewSession(req.ID, req.Driver)
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"session": sess.ID, "driver": sess.Driver})
}

// handleLogin opens the driver's login page in the shared browser so a
// human can authenticate once (QR scan etc.) and reports the login state.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Driver string `json:"driver"`
	}
	if !decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.opt.Timeout)
	defer cancel()
	in, session, hint, err := s.eng.OpenLogin(ctx, req.Driver)
	if err != nil {
		respondErr(w, err)
		return
	}
	status := "login page opened"
	if in {
		status = "logged in"
	}
	respondJSON(w, http.StatusOK, map[string]any{"status": status, "logged_in": in, "session": session, "hint": hint})
}

func (s *Server) handleSessionDelete(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		respondError(w, http.StatusBadRequest, "query param id is required")
		return
	}
	if err := s.eng.DeleteSession(id); err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Server) handleWindowGet(w http.ResponseWriter, r *http.Request) {
	state, err := s.eng.WindowState()
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, state)
}

func (s *Server) handleWindowPlace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !decode(w, r, &req) {
		return
	}
	state, err := s.eng.Place(req.Mode)
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, state)
}

func (s *Server) handleBrowserGet(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, s.eng.BrowserState())
}

func (s *Server) handleBrowserControl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if !decode(w, r, &req) {
		return
	}
	var err error
	switch req.Action {
	case "stop":
		err = s.eng.StopBrowser()
	case "start":
		err = s.eng.StartBrowser()
	case "restart":
		if err = s.eng.StopBrowser(); err == nil {
			err = s.eng.StartBrowser()
		}
	default:
		respondError(w, http.StatusBadRequest, "action must be start, stop or restart")
		return
	}
	if err != nil {
		respondErr(w, err)
		return
	}
	s.handleBrowserGet(w, r)
}

// handleProfileSwitch moves the running browser to another profile. It
// takes registered names only, never paths.
func (s *Server) handleProfileSwitch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := profile.ValidName(req.Name); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.opt.Profiles.Path(req.Name); err != nil {
		respondError(w, http.StatusNotFound, err.Error())
		return
	}
	_, dir, err := s.opt.Profiles.Resolve(req.Name)
	if err == nil {
		err = s.eng.SwitchProfile(req.Name, dir)
	}
	if err != nil {
		respondErr(w, err)
		return
	}
	s.handleBrowserGet(w, r)
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	if err := s.eng.Reset(r.URL.Query().Get("session")); err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	b := s.eng.BrowserState()
	respondJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "browser": b["state"], "profile": b["profile"],
		"model": "wrapi/" + s.eng.Drivers().Default().ID, "mode": s.eng.Mode(), "pid": os.Getpid(),
		"uptime_s": int(time.Since(s.started).Seconds()),
	})
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	s.debug(w, r, "image/png", s.eng.ScreenshotPNG)
}

func (s *Server) handlePageHTML(w http.ResponseWriter, r *http.Request) {
	// Plain text: the dump must never run as a page of this origin.
	s.debug(w, r, "text/plain; charset=utf-8", func(ctx context.Context, sess *engine.Session) ([]byte, error) {
		html, err := s.eng.PageHTML(ctx, sess)
		return []byte(html), err
	})
}

func (s *Server) debug(w http.ResponseWriter, r *http.Request, contentType string, get func(context.Context, *engine.Session) ([]byte, error)) {
	sess, err := s.eng.Find(r.URL.Query().Get("session"))
	if err != nil {
		respondErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.opt.Timeout)
	defer cancel()
	b, err := get(ctx, sess)
	if err != nil {
		respondErr(w, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
}

// --- helpers ---

// stream writes a flushed response whose headers go out with the first
// write.
type stream struct {
	w           http.ResponseWriter
	contentType string
	started     bool
}

func (s *stream) write(text string) {
	if !s.started {
		s.started = true
		s.w.Header().Set("Content-Type", s.contentType)
		s.w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = s.w.Write([]byte(text))
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// decode reads a JSON body. An explicit non-JSON content type that browsers
// may send without a preflight is refused.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Sec-Fetch-Mode") != "" {
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
			respondError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return false
		}
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		respondError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func respondErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, engine.ErrBlocked):
		status = http.StatusForbidden
	case errors.Is(err, engine.ErrLoggedOut):
		status = http.StatusUnauthorized
	case errors.Is(err, engine.ErrNotFound), errors.Is(err, driver.ErrUnknown):
		status = http.StatusNotFound
	case errors.Is(err, engine.ErrConflict), errors.Is(err, profile.ErrInUse):
		status = http.StatusConflict
	case errors.Is(err, engine.ErrLimit):
		status = http.StatusTooManyRequests
	case errors.Is(err, engine.ErrTooLong):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, engine.ErrNotSubmitted):
		status = http.StatusBadGateway
	case errors.Is(err, engine.ErrBadMode):
		status = http.StatusBadRequest
	case errors.Is(err, engine.ErrStopped), errors.Is(err, engine.ErrUnavailable):
		status = http.StatusServiceUnavailable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, engine.ErrNoAnswer), errors.Is(err, pw.ErrTimeout):
		status = http.StatusGatewayTimeout
	}
	if status >= 500 && !errors.Is(err, context.Canceled) {
		log.Printf("request failed: %v", err)
	}
	respondError(w, status, err.Error())
}

func respondError(w http.ResponseWriter, status int, msg string) {
	respondJSON(w, status, map[string]string{"error": msg})
}

func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
