package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"wrapi/internal/engine"
)

// Models "router/<model>" are answered by a szmelc-router
// (github.com/Szmelc-INC/szmelc-router): <model> is one of its route aliases
// (fast, free, smart, …) or a "provider/model". WRAPI forwards the request
// as it came, so tools, streaming and usage work as with the router itself.
// szmelc-router in turn has a provider "wrapi" that asks this server; the
// header X-Szmelc-Hop keeps the two from handing a request back and forth.
const (
	RouterPrefix = "router/"
	// DefaultRouter is where szmelc-router listens next to WRAPI (its own
	// default port, 8787, is WRAPI's).
	DefaultRouter = "http://127.0.0.1:8788/v1"
	// HopHeader names the Szmelc routing layers a request went through.
	HopHeader  = engine.HopHeader
	hopName    = engine.HopName
	routerName = "szmelc-router"
)

// routerError is a failure of the router or of the way to it.
type routerError struct {
	status int
	msg    string
}

func (e *routerError) Error() string { return e.msg }

// hopSeen reports whether name is among the comma-separated hops of h.
func hopSeen(h http.Header, name string) bool {
	for _, v := range h.Values(HopHeader) {
		for _, hop := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(hop), name) {
				return true
			}
		}
	}
	return false
}

// fromRouter reports whether r came from a szmelc-router (its wrapi provider).
func fromRouter(r *http.Request) bool { return hopSeen(r.Header, routerName) }

// routerURL is the router's OpenAI base URL; "" when there is none.
func (s *Server) routerURL() string {
	u := strings.TrimRight(strings.TrimSpace(s.opt.Router), "/")
	if u == "" || strings.EqualFold(u, "off") {
		return ""
	}
	return u
}

// routerModel checks a "router/<model>" name for request r and returns
// <model>.
func (s *Server) routerModel(r *http.Request, model string) (string, error) {
	switch {
	case s.routerURL() == "":
		return "", &routerError{http.StatusNotFound, errNoRouter}
	case fromRouter(r) || hopSeen(r.Header, hopName):
		return "", &routerError{http.StatusLoopDetected, "the request came through szmelc-router or WRAPI already; refusing to loop"}
	}
	return routerInner(model)
}

const errNoRouter = `no szmelc-router configured (setting "router")`

// isRouted reports whether a driver name is one of the router's.
func isRouted(id string) bool { return strings.HasPrefix(id, RouterPrefix) }

// routedAlone reports whether a driver choice is a single model of the
// router, which gets the request as it came and keeps conversations; in a
// list it is one site among others, see askRouted.
func routedAlone(choice string) bool { return isRouted(choice) && !strings.Contains(choice, ",") }

// routerInner is the <model> of a "router/<model>" name.
func routerInner(model string) (string, error) {
	inner := strings.TrimSpace(strings.TrimPrefix(model, RouterPrefix))
	switch {
	case inner == "":
		return "", &routerError{http.StatusBadRequest, `model "router/" needs a route or provider/model, e.g. router/fast`}
	case strings.HasPrefix(strings.ToLower(inner), "wrapi/"):
		return "", &routerError{http.StatusLoopDetected, "router/" + inner + " would come straight back to WRAPI; ask for " + strings.TrimPrefix(inner, "wrapi/") + " instead"}
	}
	return inner, nil
}

// routerCall posts an OpenAI chat body to the router.
func (s *Server) routerCall(ctx context.Context, r *http.Request, body []byte) (*http.Response, error) {
	base := s.routerURL()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, &routerError{http.StatusBadGateway, "szmelc-router: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if a := r.Header.Get("Accept"); a != "" {
		req.Header.Set("Accept", a)
	}
	if s.opt.RouterToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.opt.RouterToken)
	}
	hops := append(slices.Clone(r.Header.Values(HopHeader)), hopName)
	req.Header.Set(HopHeader, strings.Join(hops, ","))
	resp, err := s.routerClient().Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, &routerError{http.StatusGatewayTimeout, "szmelc-router did not answer in time"}
		}
		return nil, &routerError{http.StatusBadGateway, fmt.Sprintf("szmelc-router at %s: %v", base, err)}
	}
	return resp, nil
}

var (
	routerHTTPOnce sync.Once
	routerHTTP     *http.Client
)

// routerClient talks to the router; deadlines come from the contexts.
func (s *Server) routerClient() *http.Client {
	routerHTTPOnce.Do(func() { routerHTTP = &http.Client{} })
	return routerHTTP
}

// handleRouterChat forwards an OpenAI chat completion request (raw body)
// to the router with the model name rewritten, and streams the reply back.
func (s *Server) handleRouterChat(w http.ResponseWriter, r *http.Request, raw []byte, req chatRequest) {
	inner, err := s.routerModel(r, req.Model)
	if err != nil {
		respondRouterErr(w, err)
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		respondError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	fields["model"], _ = json.Marshal(inner)
	for _, k := range []string{"session", "run", "timeout_s", "system", "role", "context"} {
		delete(fields, k) // WRAPI's own fields
	}
	body, _ := json.Marshal(fields)
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout(req.TimeoutS))
	defer cancel()
	resp, err := s.routerCall(ctx, r, body)
	if err != nil {
		respondRouterErr(w, err)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if k == "Content-Type" || strings.HasPrefix(k, "X-Freellm-") {
			w.Header()[k] = vs
		}
	}
	w.WriteHeader(resp.StatusCode)
	flusher, _ := unwrapFlusher(w)
	buf := make([]byte, 16<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

// unwrapFlusher finds an http.Flusher behind wrappers like openAIWriter.
func unwrapFlusher(w http.ResponseWriter) (http.Flusher, bool) {
	for {
		if f, ok := w.(http.Flusher); ok {
			return f, true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil, false
		}
		w = u.Unwrap()
	}
}

// askRouter asks the router for the answer to msgs and returns it
// and the provider/model that gave it.
func (s *Server) askRouter(ctx context.Context, r *http.Request, model string, msgs []map[string]string) (answer, via string, err error) {
	inner, err := s.routerModel(r, model)
	if err != nil {
		return "", "", err
	}
	body, _ := json.Marshal(map[string]any{"model": inner, "messages": msgs, "stream": false})
	resp, err := s.routerCall(ctx, r, body)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if rerr != nil && ctx.Err() == context.DeadlineExceeded {
		return "", "", &routerError{http.StatusGatewayTimeout, "szmelc-router did not answer in time"}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Via   string `json:"freellm_via"`
		Model string `json:"model"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &out)
	if resp.StatusCode != http.StatusOK || len(out.Choices) == 0 {
		msg := strings.TrimSpace(string(data))
		if out.Error != nil && out.Error.Message != "" {
			msg = out.Error.Message
		}
		status := resp.StatusCode
		if status == http.StatusOK {
			status, msg = http.StatusBadGateway, "szmelc-router returned no answer"
		}
		return "", "", &routerError{status, "szmelc-router: " + msg}
	}
	// The header names the provider/model that answered; the body's
	// freellm_via can still name the one asked for after a fallback.
	if via = resp.Header.Get("X-Freellm-Routed-Via"); via == "" {
		if via = out.Via; via == "" {
			via = out.Model
		}
	}
	return out.Choices[0].Message.Content, via, nil
}

// promptRouter serves /v1/ask, /v1/say and /v1/followup for a
// "router/<model>" driver; WRAPI keeps the conversation, see routerTurn.
func (s *Server) promptRouter(w http.ResponseWriter, r *http.Request, req askRequest, mode string, start time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout(req.TimeoutS))
	defer cancel()
	answer, via, err := s.routerTurn(ctx, r, req, mode)
	if err != nil {
		respondRouterErr(w, err)
		return
	}
	result := map[string]any{
		"answer": answer, "sources": []any{}, "url": "", "mode": "router", "partial": false,
		"session": req.Session, "driver": req.Driver, "via": via, "elapsed_ms": time.Since(start).Milliseconds(),
	}
	if !req.Stream {
		respondJSON(w, http.StatusOK, result)
		return
	}
	out := &stream{w: w, contentType: "application/x-ndjson; charset=utf-8"}
	for _, v := range []any{map[string]any{"delta": answer}, result} {
		b, _ := json.Marshal(v)
		out.write(string(b) + "\n")
	}
}

func respondRouterErr(w http.ResponseWriter, err error) {
	if re, ok := err.(*routerError); ok {
		respondCode(w, re.status, "router", re.msg)
		return
	}
	respondErr(w, err)
}

// poolFor are the members of the pool that request r can use: without a
// router, or for a request that came from it, those of the router are not.
func (s *Server) poolFor(r *http.Request) []string {
	if s.routerURL() != "" && !fromRouter(r) {
		return s.opt.Pool
	}
	return slices.DeleteFunc(slices.Clone(s.opt.Pool), isRouted)
}

// routedModels are the routerModels with the state of those in the pool,
// and the members of the pool that the router does not list as routes.
func (s *Server) routedModels(r *http.Request) []map[string]any {
	list := slices.Clone(s.routerModels(r))
	seen := map[string]bool{}
	for _, id := range s.poolFor(r) {
		if !isRouted(id) || seen[id] {
			continue
		}
		seen[id] = true
		i := slices.IndexFunc(list, func(m map[string]any) bool { return m["id"] == id })
		if i < 0 {
			i, list = len(list), append(list, routerModel(id, s.routerURL()))
		}
		// The listed maps are the cached ones: describe copies.
		m, d := maps.Clone(list[i]), maps.Clone(list[i]["wrapi"].(map[string]any))
		s.health.describe(id, d)
		d["in_pool"], d["auto"] = true, routedAuto
		m["wrapi"] = d
		list[i] = m
	}
	return list
}

// routerModel is the /v1/models entry of a "router/<model>" id.
func routerModel(id, base string) map[string]any {
	return map[string]any{
		"id": id, "object": "model", "created": 1730000000, "owned_by": routerName,
		"wrapi": map[string]any{"id": id, "label": "szmelc-router route " + strings.TrimPrefix(id, RouterPrefix), "kind": "router", "router": base},
	}
}

// routerModels lists the router's route aliases (the models it owns itself)
// as "router/<alias>" models.
// The list is cached and refreshed in the background, so that a slow or
// absent router does not hold up /v1/models; only the first call waits.
func (s *Server) routerModels(r *http.Request) []map[string]any {
	base := s.routerURL()
	if base == "" || fromRouter(r) {
		return nil // the router must not see its own routes again
	}
	s.routerMu.Lock()
	first := s.routerAt.IsZero() && !s.routerBusy
	stale := !s.routerAt.IsZero() && time.Since(s.routerAt) >= routerModelsTTL && !s.routerBusy
	if first || stale {
		s.routerBusy = true
	}
	list := s.routerList
	s.routerMu.Unlock()
	switch {
	case first:
		return s.fetchRouterModels(base, 5*time.Second)
	case stale:
		go s.fetchRouterModels(base, 30*time.Second)
	}
	return list
}

// fetchRouterModels reads the router's /models into the cache.
func (s *Server) fetchRouterModels(base string, wait time.Duration) []map[string]any {
	list, err := s.readRouterModels(base, wait)
	s.routerMu.Lock()
	defer s.routerMu.Unlock()
	s.routerBusy = false
	if err != nil {
		s.routerAt = time.Now().Add(routerRetry - routerModelsTTL) // try again soon, keep the old list
		return s.routerList
	}
	s.routerList, s.routerAt = list, time.Now()
	return list
}

func (s *Server) readRouterModels(base string, wait time.Duration) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(HopHeader, hopName)
	if s.opt.RouterToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.opt.RouterToken)
	}
	resp, err := s.routerClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var payload struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("szmelc-router models: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	list := []map[string]any{}
	for _, m := range payload.Data {
		if m.ID == "" || (m.OwnedBy != routerName && !strings.HasPrefix(m.OwnedBy, routerName+"/")) {
			continue // its providers' models work too (router/PROVIDER/MODEL), but are too many to list
		}
		list = append(list, routerModel(RouterPrefix+m.ID, base))
	}
	return list, nil
}

const (
	routerModelsTTL = 5 * time.Minute
	routerRetry     = 30 * time.Second // after a failed fetch
)
