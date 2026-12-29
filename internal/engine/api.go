package engine

// API drivers: AIs reached over plain HTTP instead of through a web page.
// The engine keeps the conversation itself (Session.history) and sends all
// of it with every prompt; no browser is launched for them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"wrapi/internal/driver"
	"wrapi/internal/refusal"
)

// Message is one turn of a conversation an API driver keeps.
type Message struct {
	Role    string `json:"role"` // user | assistant
	Content string `json:"content"`
}

// apiRetries is how many times a request that failed on the server side
// (5xx, a dropped connection) goes out again, after 0.25, 0.5 and 1 s.
const apiRetries = 3

// apiClient fails fast on hosts it cannot reach: a dead endpoint must not
// eat the whole timeout of the ask.
var apiClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 2 * time.Minute,
	MaxIdleConnsPerHost:   8,
	IdleConnTimeout:       90 * time.Second,
}}

// gpuClient serves models on the local GPU: loading one from disk may take
// longer than any header timeout, so only the deadline of the ask bounds it.
var gpuClient = &http.Client{Transport: &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	MaxIdleConnsPerHost: 2,
	IdleConnTimeout:     90 * time.Second,
}}

// clientFor is the HTTP client of a driver's API.
func clientFor(a *driver.APISpec) *http.Client {
	if a.GPU {
		return gpuClient
	}
	return apiClient
}

// errNoHost marks a request that never reached the host of the API.
var errNoHost = errors.New("the host could not be reached")

// errNoPage answers requests that need a browser page of an API driver.
func errNoPage(s *Session) error {
	return fmt.Errorf("%s talks to an API and has no page: %w", s.spec.ID, ErrConflict)
}

// apiSlot holds one of the driver's request slots until release is called.
func (e *Engine) apiSlot(ctx context.Context, spec *driver.Spec) (release func(), err error) {
	e.mu.Lock()
	if e.apiSem == nil {
		e.apiSem = map[string]chan struct{}{}
	}
	sem := e.apiSem[spec.ID]
	if sem == nil {
		sem = make(chan struct{}, max(spec.API.Concurrency, 1))
		e.apiSem[spec.ID] = sem
	}
	e.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for a free %s request slot: %w", spec.ID, ctx.Err())
	}
}

// apiPace waits until the driver may start its next request, see
// APISpec.MinIntervalMS.
func (e *Engine) apiPace(ctx context.Context, spec *driver.Spec) error {
	gap := time.Duration(spec.API.MinIntervalMS) * time.Millisecond
	if gap <= 0 {
		return nil
	}
	for {
		e.mu.Lock()
		now := time.Now()
		wait := e.apiNext[spec.ID].Sub(now)
		if wait <= 0 {
			if e.apiNext == nil {
				e.apiNext = map[string]time.Time{}
			}
			e.apiNext[spec.ID] = now.Add(gap)
			e.mu.Unlock()
			return nil
		}
		e.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("waiting for the next %s request: %w", spec.ID, ctx.Err())
		}
	}
}

// askAPI is Ask for an API driver.
func (e *Engine) askAPI(ctx context.Context, s *Session, mode, prompt string, onDelta func(string)) (*Answer, error) {
	spec := s.spec
	if spec.API.GPU {
		// Nothing goes out while the GPU must stay quiet.
		if err := quietGPU(spec); err != nil {
			return nil, err
		}
	}
	if err := s.tab.lock(ctx); err != nil {
		return nil, err
	}
	defer s.tab.unlock()
	if s.gone.Err() != nil {
		return nil, s.deletedErr()
	}
	size := units(prompt)
	if limit := spec.Followup.MaxChars; limit > 0 && size > limit {
		return nil, fmt.Errorf("%s: %w: %d characters, %s takes %d in one message; %s",
			spec.ID, ErrTooLong, size, spec.API.Model, limit, tooLongHint(spec))
	}
	s.mu.Lock()
	history := slices.Clone(s.history)
	s.mu.Unlock()
	switch mode {
	case Auto:
		mode = Fresh
		if len(history) > 0 {
			mode = Followup
		}
	case Followup:
		if len(history) == 0 {
			return nil, fmt.Errorf("%s: no conversation to continue (run a fresh ask first): %w", spec.ID, ErrConflict)
		}
	}
	if mode == Fresh {
		history = nil
	}
	if window := spec.API.WindowChars(); window > 0 && len(history) > 0 {
		for _, m := range history {
			size += units(m.Content)
		}
		if size > window {
			return nil, fmt.Errorf("%s: %w: %d characters with this message, the context window of %d tokens holds about %d; start a new conversation",
				spec.ID, ErrChatFull, size, spec.API.ContextTokens, window)
		}
	}
	msgs := append(history, Message{Role: "user", Content: prompt})
	if l := spec.API.Layer; l != "" && slices.ContainsFunc(Hops(ctx), func(h string) bool { return strings.EqualFold(h, l) }) {
		return nil, fmt.Errorf("%s: %w: the request already went through %s", spec.ID, ErrLoop, l)
	}

	queued := time.Now()
	release, err := e.apiSlot(ctx, spec)
	if err != nil {
		return nil, err
	}
	defer release()
	// The request before this one found the host dead: do not wait for the
	// same timeout again, one after the other.
	e.mu.Lock()
	down := e.apiDown[spec.ID].After(queued)
	e.mu.Unlock()
	if down {
		return nil, fmt.Errorf("%s: %w: %w a moment ago", spec.Label, ErrUnavailable, errNoHost)
	}
	if spec.API.GPU {
		done, err := e.gpuTurn(ctx, spec)
		if err != nil {
			return nil, err
		}
		defer done()
	}
	var text string
	for attempt := 0; ; attempt++ {
		if err = e.apiPace(ctx, spec); err != nil {
			break
		}
		var retry bool
		text, retry, err = e.apiPost(ctx, spec, msgs, onDelta)
		if err == nil || !retry || attempt == apiRetries || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(250 * time.Millisecond << attempt):
		case <-ctx.Done():
		}
	}
	if err != nil {
		if errors.Is(err, errNoHost) {
			e.mu.Lock()
			if e.apiDown == nil {
				e.apiDown = map[string]time.Time{}
			}
			e.apiDown[spec.ID] = time.Now()
			e.mu.Unlock()
		}
		return nil, err
	}
	if text == "" {
		if mode == Followup && spec.API.Kind == "jimmy" {
			// Jimmy answers nothing once the context is past its window.
			return nil, fmt.Errorf("%s: %w (the answer is empty)", spec.Label, ErrChatFull)
		}
		return nil, fmt.Errorf("%s: %w (it is empty)", spec.ID, ErrNoAnswer)
	}
	if re := spec.Unavailable; re != nil && re.MatchString(text) {
		return nil, fmt.Errorf("%s: %w: %s", spec.Label, ErrUnavailable, text)
	}
	if chatFull(spec, mode, text) {
		return nil, fmt.Errorf("%s: %w: %s", spec.Label, ErrChatFull, text)
	}
	if re := spec.Declined; re != nil && re.MatchString(text) {
		return nil, fmt.Errorf("%s: %w", spec.Label, ErrWebResults)
	}
	// A refusal that already streamed to the client is its answer: it
	// cannot be taken back to be asked elsewhere.
	if onDelta == nil && e.refused(text) {
		return nil, fmt.Errorf("%s: %w", spec.Label, ErrDeclined)
	}
	s.mu.Lock()
	s.history = append(msgs, Message{Role: "assistant", Content: text})
	s.turns = len(s.history) / 2
	s.url = spec.API.Home
	s.mu.Unlock()
	return &Answer{Answer: text, Sources: []Source{}, URL: spec.API.Home, Mode: mode}, nil
}

// units is the length of a text as driver limits count it, in UTF-16 units.
func units(s string) int { return len(utf16.Encode([]rune(s))) }

// tooLongHint says what to do about a prompt an API model does not take.
func tooLongHint(spec *driver.Spec) string {
	field := "followup.max_chars"
	if spec.API.ContextTokens > 0 {
		field = fmt.Sprintf("api.context_tokens (now %d)", spec.API.ContextTokens)
	}
	return fmt.Sprintf("send a long input in parts with `wrapi digest`, or, if the model is served with a larger context, raise %s in a copy of the driver in the drivers directory (~/.config/wrapi/drivers/%s.json)", field, spec.ID)
}

// refused reports whether an answer reads as a refusal, when the engine
// looks for those (Config.Refusals).
func (e *Engine) refused(text string) bool { return e.cfg.Refusals && refusal.Is(text) }

// DetectRefusals sets Config.Refusals; call it before the first ask.
func (e *Engine) DetectRefusals(on bool) { e.cfg.Refusals = on }

// apiPost sends one request and reads the answer back, streaming its text
// to onDelta. retry tells whether the failure may pass when tried again.
func (e *Engine) apiPost(ctx context.Context, spec *driver.Spec, msgs []Message, onDelta func(string)) (text string, retry bool, err error) {
	if spec.API.Kind == driver.KindWrapper {
		return e.wrapperPost(ctx, spec, msgs, onDelta)
	}
	if spec.API.Kind == "openai" {
		return openaiPost(ctx, spec, msgs, onDelta)
	}
	return jimmyPost(ctx, spec, msgs, onDelta)
}

// jimmyPost is apiPost for the "jimmy" protocol.
func jimmyPost(ctx context.Context, spec *driver.Spec, msgs []Message, onDelta func(string)) (text string, retry bool, err error) {
	a := spec.API
	body, err := json.Marshal(map[string]any{
		"messages": msgs,
		"chatOptions": map[string]any{
			"selectedModel": a.Model, "systemPrompt": a.SystemPrompt, "topK": a.TopK,
		},
		"attachment": nil,
	})
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range a.Headers {
		req.Header.Set(k, v)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, fmt.Errorf("%s: %w", spec.ID, ctx.Err())
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			// Not reachable at all: trying again at once will not help.
			return "", false, fmt.Errorf("%s: %w: %w: %v", spec.Label, ErrUnavailable, errNoHost, err)
		}
		return "", true, fmt.Errorf("%s: %w: %v", spec.Label, ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", false, fmt.Errorf("%s: %w (HTTP 429)", spec.Label, ErrLimit)
	case resp.StatusCode >= 500:
		return "", true, fmt.Errorf("%s: %w (HTTP %d)", spec.Label, ErrUnavailable, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return "", false, fmt.Errorf("%s: HTTP %d: %s", spec.Label, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	st := &statsStream{onDelta: onDelta}
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		st.write(buf[:n])
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return "", false, fmt.Errorf("%s: %w", spec.ID, ctx.Err())
			}
			// Retrying after text went out would stream it twice.
			return "", st.emitted == "", fmt.Errorf("%s: %w: the answer broke off: %v", spec.Label, ErrUnavailable, rerr)
		}
	}
	text, stats := splitStats(st.raw.String())
	if stats != "" {
		log.Printf("%s: %s", spec.ID, stats)
	}
	if onDelta != nil && strings.HasPrefix(text, st.emitted) && len(text) > len(st.emitted) {
		onDelta(text[len(st.emitted):])
	}
	return text, false, nil
}

const (
	statsOpen  = "<|stats|>"
	statsClose = "<|/stats|>"
)

// splitStats cuts the <|stats|> block off a Jimmy answer.
func splitStats(raw string) (text, stats string) {
	i := strings.Index(raw, statsOpen)
	if i < 0 {
		return strings.TrimSpace(raw), ""
	}
	stats = raw[i+len(statsOpen):]
	rest := ""
	if j := strings.Index(stats, statsClose); j >= 0 {
		stats, rest = stats[:j], stats[j+len(statsClose):]
	}
	return strings.TrimSpace(raw[:i] + rest), strings.TrimSpace(stats)
}

// statsStream collects a streamed answer and hands its text on as it
// grows, holding back whatever may be the start of the stats block or of
// a character that is not complete yet.
type statsStream struct {
	raw     strings.Builder
	emitted string
	onDelta func(string)
}

func (st *statsStream) write(b []byte) {
	if len(b) == 0 {
		return
	}
	st.raw.Write(b)
	if st.onDelta == nil {
		return
	}
	raw := st.raw.String()
	visible := raw
	if i := strings.Index(raw, statsOpen); i >= 0 {
		visible = raw[:i]
	} else {
		for k := min(len(statsOpen)-1, len(raw)); k > 0; k-- {
			if strings.HasSuffix(raw, statsOpen[:k]) {
				visible = raw[:len(raw)-k]
				break
			}
		}
	}
	for cut := len(visible); cut > 0 && cut > len(visible)-utf8.UTFMax; cut-- {
		if utf8.ValidString(visible[:cut]) {
			visible = visible[:cut]
			break
		}
	}
	visible = strings.TrimLeft(visible, " \t\r\n")
	if !utf8.ValidString(visible) || !strings.HasPrefix(visible, st.emitted) || len(visible) == len(st.emitted) {
		return
	}
	st.onDelta(visible[len(st.emitted):])
	st.emitted = visible
}
