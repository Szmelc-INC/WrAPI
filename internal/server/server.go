// Package server exposes the engine as a localhost JSON HTTP API: the
// native WRAPI endpoints plus an OpenAI-compatible /v1/chat/completions
// (with SSE streaming), so stock LLM tooling can talk to web AI chats.
package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"wrapi/internal/browser"
	"wrapi/internal/client"
	"wrapi/internal/crx"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/gpugate"
	"wrapi/internal/history"
	"wrapi/internal/profile"
	"wrapi/internal/prompts"
	"wrapi/internal/redact"
	"wrapi/internal/wrapper"

	pw "github.com/mxschmitt/playwright-go"
)

// maxBody bounds request bodies.
const maxBody = 8 << 20

// Options configures the server.
type Options struct {
	Timeout  time.Duration  // default per-request timeout
	Token    string         // bearer token; empty disables the check
	Profiles *profile.Store // for switching profiles by name
	Pool     []string       // drivers behind the name "pool"
	Chains   *Chains        // nil: no chains as models
	// Prompts are put before the first message of conversations; nil: none.
	Prompts *prompts.Library
	// System is the default system prompt of conversations: "" or auto,
	// none, or names (see prompts.Compose).
	System string
	// History keeps every exchange on disk; nil: none.
	History *history.Store
	// Cache is how long answers to one-shot queries are reused (0: never).
	Cache time.Duration
	// Redact scrubs secrets (keys, JWTs, .env values, private IPs) out of
	// prompts before they reach web AIs; the tokens are restored in the
	// answers. Off by default — it is a privacy gate, not a habit.
	Redact bool
	// ProfileDir is the directory of the engine's first profile. The state of
	// the sites is remembered in the active profile; "": only in memory.
	ProfileDir string
	// OldHealth is the file that remembered it for all profiles together. It
	// is read when ProfileDir has no ledger yet, and never written; "": none.
	OldHealth string
	// Router is the OpenAI base URL of a szmelc-router that answers the
	// models "router/<model>"; "" or "off": none.
	Router string
	// RouterToken is the router's bearer token, if it wants one.
	RouterToken string
	// Fallback is the driver that gets a prompt once more when every site
	// asked declined it ("I can't help with that"), normally the local
	// uncensored model; "": none. Answers that read as a refusal count as
	// declined on every site while it is set.
	Fallback string
	// AdminKey opens the management endpoints (package admin); "": they stay
	// closed.
	AdminKey string
	// Wrappers is the store behind /v1/wrappers and /v1/w; "": none.
	Wrappers wrapper.Store
}

// Server wires engine calls to HTTP handlers.
type Server struct {
	eng     *engine.Engine
	drivers *driver.Registry // of eng
	opt     Options
	mux     *http.ServeMux

	health   *health
	choosing sync.Mutex // held while a request chooses its site
	cache    *answerCache
	started  time.Time

	pendMu  sync.Mutex
	pending map[string]bool // sessions whose preamble waits for the message after the opener

	routerMu   sync.Mutex // guards the cached router models
	routerAt   time.Time  // when they were read; zero: never
	routerBusy bool       // a read is under way
	routerList []map[string]any
	rsess      routerSessions // conversations of "router/<model>" drivers

	wrap wrappers
}

// New builds the handler set. All endpoints speak JSON (except the debug
// screenshot/HTML ones, which return raw bytes).
func New(e *engine.Engine, opt Options) (*Server, error) {
	if opt.Fallback != "" {
		if _, err := e.Drivers().Get(opt.Fallback); err != nil {
			return nil, fmt.Errorf("refusal fallback: %w", err)
		}
		e.DetectRefusals(true)
	}
	if err := checkPool(e.Drivers(), opt.Pool); err != nil {
		return nil, err
	}
	s := &Server{eng: e, drivers: e.Drivers(), opt: opt, mux: http.NewServeMux(), health: newHealth(), cache: newAnswerCache(opt.Cache), started: time.Now()}
	if driver.HasAuto(s.drivers.Choice()) && len(s.candidates()) == 0 {
		return nil, fmt.Errorf("driver: %w", errNoAuto)
	}
	for _, d := range s.drivers.Specs() {
		s.health.capped[d.ID] = d.Auto != nil && d.Auto.Daily > 0 && !d.Auto.LoudCap
	}
	if opt.ProfileDir != "" {
		s.health.open(opt.ProfileDir, opt.OldHealth)
	}
	s.mux.HandleFunc("GET /health", s.handleHealth)
	// OpenAI-compatible surface.
	s.mux.HandleFunc("GET /v1/models", s.handleModels)
	s.mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	s.mux.HandleFunc("POST /v1/audio/speech", s.handleSpeech)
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
	s.wrapperRoutes()
	s.browserRoutes()
	return s, nil
}

// Close writes what is still in memory only.
func (s *Server) Close() { s.health.flush() }

// timeout is the time limit of a request that asks for the given seconds.
func (s *Server) timeout(seconds int) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return s.opt.Timeout
}

// timeoutFor is the time limit of a request whose caller left timeout_s
// unset: a driver's own default (spec "timeout_s") wins over the server
// default, and a long prompt stretches the result, because slow sites
// answer those in minutes, not seconds (measured on lumo: ~90k-char
// prompts, 10/21 answers within 90 s, 21/21 within 320 s). An explicit
// timeout_s is taken as-is and never stretched. driverIDs is the request's
// driver field: a single name, a comma list, or "auto"/"pool", whose
// members are looked up one by one and the slowest default wins.
func (s *Server) timeoutFor(seconds, promptLen int, driverIDs string) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	base := s.opt.Timeout
	if s.drivers != nil {
		for _, id := range strings.Split(driverIDs, ",") {
			spec, err := s.drivers.Get(strings.TrimSpace(id))
			if err != nil || spec.DefaultTimeoutS() <= 0 {
				continue
			}
			if d := time.Duration(spec.DefaultTimeoutS()) * time.Second; d > base {
				base = d
			}
		}
	}
	for _, step := range [][2]int{{12000, 120}, {30000, 240}, {60000, 360}} {
		if promptLen >= step[0] {
			if d := time.Duration(step[1]) * time.Second; d > base {
				base = d
			}
		}
	}
	return base
}

// openAIWriter marks replies that need the OpenAI error shape.
type openAIWriter struct{ http.ResponseWriter }

func (w openAIWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeHTTP guards the API: it controls logged-in browser sessions, so web
// pages the user happens to visit must not reach it (CSRF, DNS rebinding).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/audio/speech" {
		w = openAIWriter{w}
	}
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
	// Each Szmelc routing layer refuses a request that already went
	// through it and hands the hops on (engine.WithHops), so a request can
	// not go round WRAPI -> szmelc-router -> WRAPI.
	if hopSeen(r.Header, hopName) {
		respondCode(w, http.StatusLoopDetected, "loop", "the request already went through WRAPI ("+HopHeader+"); refusing to loop")
		return
	}
	if hops := engine.ParseHops(r.Header.Values(HopHeader)); len(hops) > 0 {
		r = r.WithContext(engine.WithHops(r.Context(), hops))
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	s.syncWrappers()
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
	Role       string      `json:"role"`
	Content    chatContent `json:"content"`
	Name       string      `json:"name"`
	ToolCalls  []toolCall  `json:"tool_calls"`
	ToolCallID string      `json:"tool_call_id"`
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
	Model         string          `json:"model"`
	Messages      []chatMessage   `json:"messages"`
	Stream        bool            `json:"stream"`
	Tools         []toolDef       `json:"tools"`
	ToolChoice    json.RawMessage `json:"tool_choice"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	// WRAPI extensions: the conversation to use, a time limit, and the
	// system prompt, role and context of a new conversation.
	Session  string `json:"session"`
	TimeoutS int    `json:"timeout_s"`
	Run      string `json:"run"`
	prompts.Choice
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	drivers := s.drivers.List()
	// A layer does not see the drivers that would hand its requests back.
	hops := engine.Hops(r.Context())
	drivers = slices.DeleteFunc(drivers, func(d map[string]any) bool {
		spec, err := s.drivers.Get(d["id"].(string))
		return err == nil && spec.API != nil && spec.API.Layer != "" &&
			slices.ContainsFunc(hops, func(h string) bool { return strings.EqualFold(h, spec.API.Layer) })
	})
	for _, d := range drivers {
		s.health.describe(d["id"].(string), d)
		if spec, err := s.drivers.Get(d["id"].(string)); err == nil && spec.API != nil && spec.API.GPU {
			d["min_reply_s"] = spec.DefaultTimeoutS() // clients send a timeout_s of their own
		}
		if d["id"] == s.opt.Fallback {
			d["refusal_local"] = "quiet"
			if gpugate.Read().Open {
				d["refusal_local"] = "open"
			}
		}
	}
	// "auto" goes before the pool: older clients take the last list for it.
	routed := s.routedModels(r)
	sites := slices.Clone(drivers)
	for _, m := range routed {
		if d := m["wrapi"].(map[string]any); d["in_pool"] == true {
			sites = append(sites, d) // a copy of the cached entry
		}
	}
	if auto := s.describeAuto(sites, !fromRouter(r)); auto != nil {
		drivers = append(drivers, auto)
	}
	if pool := s.poolFor(r); len(pool) > 0 {
		drivers = append(drivers, map[string]any{
			"id": PoolID, "label": "first usable of " + strings.Join(pool, ", "), "default": false, "members": pool,
		})
	}
	data := make([]map[string]any, 0, len(drivers))
	for _, d := range drivers {
		data = append(data, map[string]any{
			"id": d["id"], "object": "model",
			"created": 1730000000, "owned_by": "wrapi",
			"wrapi": d,
		})
	}
	data = append(data, s.chainModels()...)
	data = append(data, routed...)
	respondJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// modelDriver maps an OpenAI model name ("wrapi/<driver>", a bare driver
// id, "wrapi" or empty) to a driver id; "" means the default. A list may
// have router/MODEL among its names.
func modelDriver(model string) string {
	names := strings.Split(model, ",")
	for i, n := range names {
		names[i] = strings.TrimPrefix(strings.TrimSpace(n), "wrapi/")
	}
	if slices.ContainsFunc(names, isRouted) {
		return strings.Join(names, ",")
	}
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
	raw, err := io.ReadAll(r.Body) // kept for requests that go on to the router
	if err != nil {
		respondError(w, http.StatusBadRequest, "reading the body: "+err.Error())
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if !decode(w, r, &req) {
		return
	}
	if !slices.ContainsFunc(req.Messages, func(m chatMessage) bool {
		return m.Role == "user" && strings.TrimSpace(string(m.Content)) != ""
	}) {
		respondError(w, http.StatusBadRequest, "no user message found")
		return
	}
	if req.Model = strings.TrimPrefix(req.Model, "wrapi/"); strings.HasPrefix(req.Model, chainPrefix) {
		s.handleChainModel(w, r, req)
		return
	}
	if routedAlone(req.Model) {
		s.handleRouterChat(w, r, raw, req)
		return
	}
	tools := req.Tools
	if string(req.ToolChoice) == `"none"` {
		tools = nil
	}

	// An explicit session keeps site-side context via follow-ups; without
	// one the transcript is flattened into a one-shot conversation.
	prompt := ""
	// With Redact on, the prompt that leaves is tokenized and the tokens
	// are put back into the answer before it is served.
	var unredact redact.Tokens
	job := request{
		session: req.Session, ephemeral: req.Session == "", driver: modelDriver(req.Model), run: req.Run,
		noLocal: noLocal(r),
		mode:    engine.Auto, timeout: s.timeoutFor(req.TimeoutS, chatLen(req.Messages), modelDriver(req.Model)),
		choice: req.Choice, ownSystem: slices.ContainsFunc(req.Messages, func(m chatMessage) bool {
			return m.Role == "system" || m.Role == "developer"
		}),
		plain: func(goesOn bool) string {
			prompt = chatPrompt(req.Messages, goesOn, tools, req.ToolChoice)
			return prompt
		},
		tokens: func(t redact.Tokens) { unredact = t },
		prompt: func(goesOn bool) string {
			prompt = chatPrompt(req.Messages, goesOn, tools, req.ToolChoice)
			if s.opt.Redact {
				prompt, unredact = redact.Scrub(prompt)
			}
			return prompt
		},
	}

	if job.ephemeral {
		job.oneShot = chatPrompt(req.Messages, false, tools, req.ToolChoice)
		if s.opt.Redact {
			job.oneShot, unredact = redact.Scrub(job.oneShot)
		}
	}
	created := time.Now().Unix()
	tag := strconv.FormatInt(time.Now().UnixNano(), 36)
	id := "chatcmpl-" + tag
	extras := func(a *engine.Answer, sess *engine.Session) map[string]any {
		x := map[string]any{"sources": a.Sources, "url": a.URL, "session": sess.ID, "mode": a.Mode, "partial": a.Partial}
		if a.Fallback != "" {
			x["fallback"], x["reason"] = a.Fallback, a.Reason
		}
		if a.Via != "" {
			x["via"] = a.Via
		}
		return x
	}

	if !req.Stream {
		a, sess, err := s.ask(r.Context(), job)
		if err != nil {
			respondErr(w, err)
			return
		}
		a.Answer = unredact.Apply(a.Answer)
		message := map[string]any{"role": "assistant", "content": a.Answer}
		finish := finishReason(a)
		if len(tools) > 0 {
			if text, calls := parseCalls(a.Answer, tag, tools); len(calls) > 0 {
				message["content"], message["tool_calls"], finish = nil, calls, "tool_calls"
				if text != "" {
					message["content"] = text
				}
			}
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": "wrapi/" + sess.Driver,
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   roughUsage(prompt, a.Answer),
			"wrapi":   extras(a, sess),
		})
		return
	}

	// The status line waits for the first text, so early failures still get
	// a proper HTTP status.
	out := &stream{w: w, contentType: "text/event-stream"}
	model := "wrapi"
	if ids, err := s.members(job.driver); err == nil && job.driver != "" {
		model = "wrapi/" + strings.Join(ids, ",")
	}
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
	send := func(delta map[string]any) {
		if first {
			delta["role"], first = "assistant", false
		}
		sse(chunk(delta, nil))
	}
	if len(tools) == 0 {
		job.onDelta = func(d string) { send(map[string]any{"content": unredact.Apply(d)}) }
	}
	a, sess, err := s.ask(r.Context(), job)
	if err != nil {
		if !out.started {
			respondErr(w, err)
			return
		}
		sse(map[string]any{"error": map[string]any{"message": err.Error(), "type": "wrapi_error"}})
		out.write("data: [DONE]\n\n")
		return
	}
	a.Answer = unredact.Apply(a.Answer)
	model = "wrapi/" + sess.Driver
	finish := finishReason(a)
	if len(tools) > 0 {
		// Whether text is a call shows only at its end.
		text, calls := parseCalls(a.Answer, tag, tools)
		if text != "" {
			send(map[string]any{"content": text})
		}
		for i := range calls {
			calls[i].Index = &i
		}
		if len(calls) > 0 {
			send(map[string]any{"tool_calls": calls})
			finish = "tool_calls"
		}
	}
	// The final chunk carries WRAPI extras (sources etc.) as a non-standard
	// field that OpenAI clients simply ignore.
	fin := chunk(map[string]any{}, finish)
	fin["wrapi"] = extras(a, sess)
	sse(fin)
	if req.StreamOptions.IncludeUsage {
		usage := chunk(nil, nil)
		usage["choices"], usage["usage"] = []any{}, roughUsage(prompt, a.Answer)
		sse(usage)
	}
	out.write("data: [DONE]\n\n")
}

func finishReason(a *engine.Answer) string {
	if a.Partial {
		return "length"
	}
	return "stop"
}

// chatLen is the total size of the request's messages — the cheap stand-in
// for prompt length that timeoutFor uses to stretch the default timeout.
func chatLen(messages []chatMessage) int {
	n := 0
	for _, m := range messages {
		n += len(m.Content)
	}
	return n
}

// chatPrompt is the text to send for a list of messages. A conversation that
// goes on at the site gets only what the client added since the last answer.
func chatPrompt(msgs []chatMessage, goesOn bool, tools []toolDef, choice json.RawMessage) string {
	if goesOn {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "assistant" {
				msgs = msgs[i+1:]
				break
			}
		}
		var added []chatMessage
		for _, m := range msgs {
			if m.Role == "user" || m.Role == "tool" {
				added = append(added, m)
			}
		}
		// Clients may repeat the whole history without its answers.
		if len(added) > 0 && added[len(added)-1].Role == "user" {
			return string(added[len(added)-1].Content)
		}
		if len(added) > 0 {
			return transcript(added) + "\nContinue with the results above."
		}
	}
	if len(msgs) == 1 && len(tools) == 0 {
		return string(msgs[0].Content)
	}
	text := transcript(msgs)
	if len(tools) > 0 {
		text = toolPrompt(tools, choice) + "\n" + text
	}
	if msgs[len(msgs)-1].Role == "tool" {
		return text + "\nUsing the conversation above as context, continue with the results of your calls."
	}
	return text + "\nUsing the conversation above as context, answer the last user message."
}

// transcript renders messages as text.
func transcript(msgs []chatMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case "system", "developer":
			fmt.Fprintf(&b, "[Instructions] %s\n", m.Content)
		case "assistant":
			text := []string{string(m.Content)}
			for _, c := range m.ToolCalls {
				text = append(text, renderCall(c))
			}
			fmt.Fprintf(&b, "Assistant: %s\n", strings.TrimSpace(strings.Join(text, "\n")))
		case "tool":
			name := m.Name
			for _, o := range msgs {
				for _, c := range o.ToolCalls {
					if c.ID == m.ToolCallID {
						name = c.Function.Name
					}
				}
			}
			fmt.Fprintf(&b, "Result of %s: %s\n", name, m.Content)
		default:
			fmt.Fprintf(&b, "User: %s\n", m.Content)
		}
	}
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
	Run       string `json:"run,omitempty"` // the agent or chain run that asks, for the history
	// The system prompt, role and context of a new conversation.
	prompts.Choice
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
		start := time.Now()
		if routedAlone(req.Driver) {
			s.promptRouter(w, r, req, mode, start)
			return
		}
		out := &stream{w: w, contentType: "application/x-ndjson; charset=utf-8"}
		line := func(v any) {
			b, _ := json.Marshal(v)
			out.write(string(b) + "\n")
		}
		// With Redact on, the prompt that leaves is tokenized and the
		// tokens are put back into the answer before it is served.
		var unredact redact.Tokens
		promptText := req.Prompt
		if s.opt.Redact {
			promptText, unredact = redact.Scrub(promptText)
		}
		var onDelta func(string)
		if req.Stream {
			onDelta = func(d string) { line(map[string]any{"delta": unredact.Apply(d)}) }
		}
		job := request{
			session: req.Session, ephemeral: req.Ephemeral && mode == engine.Fresh, driver: req.Driver, mode: mode, noLocal: noLocal(r),
			timeout: s.timeoutFor(req.TimeoutS, len(promptText), req.Driver), onDelta: onDelta, choice: req.Choice, run: req.Run,
			prompt: func(bool) string { return promptText },
			plain:  func(bool) string { return req.Prompt },
			tokens: func(t redact.Tokens) { unredact = t },
		}
		if job.ephemeral {
			job.oneShot = promptText
		}
		a, sess, err := s.ask(r.Context(), job)
		if err != nil {
			if out.started {
				line(map[string]any{"error": err.Error()})
			} else {
				respondErr(w, err)
			}
			return
		}
		a.Answer = unredact.Apply(a.Answer)
		result := map[string]any{
			"answer": a.Answer, "sources": a.Sources, "url": a.URL, "mode": a.Mode, "partial": a.Partial,
			"session": sess.ID, "driver": sess.Driver, "elapsed_ms": time.Since(start).Milliseconds(),
		}
		if sess.ID == cachedSession {
			result["cached"] = true
		}
		if a.Fallback != "" {
			result["fallback"], result["reason"] = a.Fallback, a.Reason
		}
		if a.Via != "" {
			result["via"] = a.Via
		}
		if req.Stream {
			line(result)
		} else {
			respondJSON(w, http.StatusOK, result)
		}
	}
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"sessions": s.sessions()})
}

func (s *Server) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Driver string `json:"driver"`
	}
	if !decode(w, r, &req) {
		return
	}
	if d, turns := s.rsess.state(req.ID); d != "" {
		members, err := s.members(req.Driver)
		if req.Driver == "" || err == nil && slices.Contains(members, d) {
			respondJSON(w, http.StatusOK, map[string]any{"session": req.ID, "driver": d})
			return
		}
		if turns > 0 {
			respondErr(w, conflict(req.ID, d, req.Driver))
			return
		}
		s.rsess.drop(req.ID)
	}
	site, err := s.sessionSite(req.ID, req.Driver)
	if err != nil {
		respondErr(w, err)
		return
	}
	sess, err := s.eng.NewSession(req.ID, site)
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"session": sess.ID, "driver": sess.Driver})
}

// sessionSite settles a choice that is left to "auto" when a session is
// created: it needs its site before any prompt is known.
func (s *Server) sessionSite(id, choice string) (string, error) {
	if id != "" {
		if old, err := s.eng.Find(id); err == nil {
			members, err := s.members(choice)
			if choice == "" || err == nil && slices.Contains(members, old.Driver) {
				return old.Driver, nil
			}
		}
	}
	if choice == "" {
		choice = s.drivers.Choice()
	}
	if !driver.HasAuto(choice) {
		return choice, nil
	}
	ids, err := s.order(choice, 0, false)
	if err != nil {
		return "", err
	}
	return ids[0], nil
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
	routed := s.rsess.drop(id)
	if s.eng != nil {
		if err := s.eng.DeleteSession(id); err != nil && !(routed && errors.Is(err, engine.ErrNotFound)) {
			respondErr(w, err)
			return
		}
	}
	s.setPending(id, false)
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
	if err := s.switchProfile(req.Name); err != nil {
		respondErr(w, err)
		return
	}
	s.handleBrowserGet(w, r)
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	routed := s.rsess.reset(sessionID(r.URL.Query().Get("session")))
	if err := s.eng.Reset(r.URL.Query().Get("session")); err != nil && !(routed && errors.Is(err, engine.ErrNotFound)) {
		respondErr(w, err)
		return
	}
	s.setPending(r.URL.Query().Get("session"), false)
	respondJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	b := s.eng.BrowserState()
	respondJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "browser": b["state"], "profile": b["profile"],
		"model": "wrapi/" + s.drivers.Choice(), "mode": s.eng.Mode(), "pid": os.Getpid(),
		"uptime_s": int(time.Since(s.started).Seconds()), "router": s.routerURL(),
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
	sess, err := s.eng.ClaimExisting(r.URL.Query().Get("session"))
	if err != nil {
		respondErr(w, err)
		return
	}
	defer s.eng.Release(sess)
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
	_ = http.NewResponseController(s.w).Flush()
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
	status, code := http.StatusInternalServerError, ""
	var api *client.Error // from a step of a chain
	var routed *routerError
	switch {
	case errors.As(err, &routed):
		status, code = routed.status, "router"
	case errors.As(err, &api):
		status, code = api.Status, api.Code
	case errors.Is(err, engine.ErrBlocked):
		status = http.StatusForbidden
	case errors.Is(err, engine.ErrLoggedOut):
		status = http.StatusUnauthorized
	case errors.Is(err, engine.ErrNotFound), errors.Is(err, driver.ErrUnknown), errors.Is(err, wrapper.ErrUnknown), errors.Is(err, wrapper.ErrNoAction), errors.Is(err, browser.ErrNone):
		status = http.StatusNotFound
	case errors.Is(err, wrapper.ErrArgs), errors.Is(err, browser.ErrArgs), errors.Is(err, crx.ErrBad), errors.Is(err, errRequest):
		status = http.StatusBadRequest
	case errors.Is(err, engine.ErrScript):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, engine.ErrNoManage):
		status = http.StatusNotImplemented
	case errors.Is(err, wrapper.ErrFailed), errors.Is(err, crx.ErrStore):
		status = http.StatusBadGateway
	case errors.Is(err, wrapper.ErrExists), errors.Is(err, engine.ErrConflict), errors.Is(err, profile.ErrInUse):
		status = http.StatusConflict
	case errors.Is(err, engine.ErrLimit):
		status = http.StatusTooManyRequests
	case errors.Is(err, engine.ErrTooLong):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, engine.ErrChatFull):
		// Not 413: another site would not help, a new conversation does.
		status, code = http.StatusUnprocessableEntity, client.CodeChatFull
	case errors.Is(err, engine.ErrNotSubmitted), errors.Is(err, engine.ErrDeclined):
		status = http.StatusBadGateway
	case errors.Is(err, engine.ErrBadMode), errors.Is(err, engine.ErrNoTTS):
		status = http.StatusBadRequest
	case errors.Is(err, engine.ErrLoop):
		status, code = http.StatusLoopDetected, "loop"
	case errors.Is(err, engine.ErrStopped), errors.Is(err, engine.ErrClosed), errors.Is(err, engine.ErrUnavailable), errors.Is(err, engine.ErrGPUQuiet):
		status = http.StatusServiceUnavailable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, engine.ErrNoAnswer), errors.Is(err, pw.ErrTimeout):
		status = http.StatusGatewayTimeout
	}
	if status >= 500 && !errors.Is(err, context.Canceled) {
		log.Printf("request failed: %v", err)
	}
	var cooling *coolingError
	if errors.As(err, &cooling) {
		w.Header().Set("Retry-After", strconv.Itoa(int(cooling.wait.Seconds())+1))
	}
	respondCode(w, status, code, err.Error())
}

func respondError(w http.ResponseWriter, status int, msg string) { respondCode(w, status, "", msg) }

// respondCode reports an error; code tells errors of one status apart.
func respondCode(w http.ResponseWriter, status int, code, msg string) {
	if _, ok := w.(openAIWriter); ok {
		kind := "wrapi_error"
		switch {
		case status == http.StatusTooManyRequests:
			kind = "rate_limit_error"
		case status < 500:
			kind = "invalid_request_error"
		}
		var c any = status
		if code != "" {
			c = code
		}
		respondJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": kind, "param": nil, "code": c}})
		return
	}
	if code != "" {
		respondJSON(w, status, map[string]string{"error": msg, "code": code})
		return
	}
	respondJSON(w, status, map[string]string{"error": msg})
}

func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
