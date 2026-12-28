package server

// Wrappers: anything callable as a part of the API (package wrapper), and the
// guard of the management endpoints.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"wrapi/internal/admin"
	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/wrapper"
)

// errRequest marks requests that cannot be carried out as they are.
var errRequest = errors.New("bad request")

// admin lets only requests with the admin key through.
func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !admin.Match(s.opt.AdminKey, r.Header.Get(client.AdminHeader)) {
			respondCode(w, http.StatusForbidden, "admin", "this endpoint manages the browser or installs code: send the key in "+
				"~/.local/state/wrapi/"+admin.File+" of the server's user as "+client.AdminHeader+" (the wrapi command does)")
			return
		}
		next(w, r)
	}
}

// wrappers is what the store held when it was read last.
type wrappers struct {
	mu     sync.Mutex
	stamp  string
	byID   map[string]*wrapper.Spec
	order  []*wrapper.Spec
	broken []wrapper.Broken
}

func (s *Server) wrapperRoutes() {
	s.eng.OnWrapper(s.answerWrapped)
	s.syncWrappers()
	s.mux.HandleFunc("GET /v1/wrappers", s.handleWrappers)
	s.mux.HandleFunc("GET /v1/wrappers/{id}", s.handleWrapper)
	s.mux.HandleFunc("POST /v1/wrappers", s.admin(s.handleWrapperAdd))
	s.mux.HandleFunc("DELETE /v1/wrappers/{id}", s.admin(s.handleWrapperRemove))
	s.mux.HandleFunc("DELETE /v1/wrappers/{id}/{action}", s.admin(s.handleWrapperRemove))
	s.mux.HandleFunc("POST /v1/w/{id}", s.handleWrapperRun)
	s.mux.HandleFunc("POST /v1/w/{id}/{action}", s.handleWrapperRun)
}

// syncWrappers reads the store again when a file in it changed, so that
// edits count at once.
func (s *Server) syncWrappers() {
	if s.opt.Wrappers.Dir == "" {
		return
	}
	s.wrap.mu.Lock()
	defer s.wrap.mu.Unlock()
	stamp := s.opt.Wrappers.Stamp()
	if s.wrap.byID != nil && stamp == s.wrap.stamp {
		return
	}
	specs, broken := s.opt.Wrappers.Load()
	byID, drivers := map[string]*wrapper.Spec{}, map[string]bool{}
	var order []*wrapper.Spec
	for _, w := range specs {
		if w.Is(wrapper.TypeDriver) {
			if err := s.driverFree(w.ID); err != nil {
				broken = append(broken, wrapper.Broken{File: w.ID + ".json", Error: err.Error()})
				continue
			}
			d, err := w.DriverSpec()
			if err != nil { // Load checked it
				continue
			}
			s.drivers.Set(d)
			s.health.cap(d)
			drivers[w.ID] = true
		}
		byID[w.ID] = w
		order = append(order, w)
	}
	for _, d := range s.drivers.Specs() {
		if d.Wrapped && !drivers[d.ID] {
			s.drivers.Remove(d.ID)
		}
	}
	for _, b := range broken {
		log.Printf("wrapper %s: %s", b.File, b.Error)
	}
	s.wrap.stamp, s.wrap.byID, s.wrap.order, s.wrap.broken = stamp, byID, order, broken
}

// driverFree reports an error when a driver that is no wrapper has the id.
func (s *Server) driverFree(id string) error {
	if d, err := s.drivers.Get(id); err == nil && !d.Wrapped {
		return fmt.Errorf("a driver called %s %w; choose another name", id, wrapper.ErrExists)
	}
	return nil
}

func (s *Server) wrapperByID(id string) (*wrapper.Spec, error) {
	s.wrap.mu.Lock()
	defer s.wrap.mu.Unlock()
	if w := s.wrap.byID[id]; w != nil {
		return w, nil
	}
	for _, b := range s.wrap.broken {
		if b.File == id+".json" {
			return nil, fmt.Errorf("%w: the wrapper %s is broken: %s", wrapper.ErrArgs, id, b.Error)
		}
	}
	return nil, fmt.Errorf("%w %q (see `wrapi wrap list`)", wrapper.ErrUnknown, id)
}

// shown is a wrapper as the sender of a request may see it.
func (s *Server) shown(r *http.Request, w *wrapper.Spec) *wrapper.Spec {
	if admin.Match(s.opt.AdminKey, r.Header.Get(client.AdminHeader)) {
		return w.Masked()
	}
	return w.Public()
}

func (s *Server) handleWrappers(w http.ResponseWriter, r *http.Request) {
	s.wrap.mu.Lock()
	list, broken := []*wrapper.Spec{}, append([]wrapper.Broken{}, s.wrap.broken...)
	for _, v := range s.wrap.order {
		list = append(list, s.shown(r, v))
	}
	s.wrap.mu.Unlock()
	respondJSON(w, http.StatusOK, map[string]any{"wrappers": list, "broken": broken, "dir": s.opt.Wrappers.Dir})
}

func (s *Server) handleWrapper(w http.ResponseWriter, r *http.Request) {
	v, err := s.wrapperByID(r.PathValue("id"))
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, s.shown(r, v))
}

// handleWrapperAdd builds a wrapper of a source and saves it. A wrapper that
// is there gets the new actions and types.
func (s *Server) handleWrapperAdd(w http.ResponseWriter, r *http.Request) {
	var src wrapper.Source
	if !decode(w, r, &src) {
		return
	}
	if s.opt.Wrappers.Dir == "" {
		respondError(w, http.StatusServiceUnavailable, "this server has no wrappers")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	built, err := wrapper.Build(ctx, src, s.learnChat)
	if err != nil {
		if ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", errRequest, err)
		}
		respondErr(w, err)
		return
	}
	s.wrap.mu.Lock()
	spec, err := s.mergeWrapper(built.Spec, src.Force)
	if err == nil && !src.Dry {
		err = s.opt.Wrappers.Save(spec)
	}
	s.wrap.mu.Unlock()
	if err != nil {
		respondErr(w, err)
		return
	}
	if !src.Dry {
		s.syncWrappers()
	}
	respondJSON(w, http.StatusOK, map[string]any{"wrapper": spec.Masked(), "notes": append([]string{}, built.Notes...), "saved": !src.Dry})
}

// mergeWrapper joins a new wrapper with the one of its name. The caller holds
// wrap.mu.
func (s *Server) mergeWrapper(add *wrapper.Spec, force bool) (*wrapper.Spec, error) {
	if add.Is(wrapper.TypeDriver) {
		if err := s.driverFree(add.ID); err != nil {
			return nil, err
		}
	}
	old, err := s.opt.Wrappers.Get(add.ID)
	if errors.Is(err, wrapper.ErrUnknown) {
		return add, nil
	}
	if err != nil {
		if force {
			return add, nil
		}
		return nil, fmt.Errorf("%w: %s is there and broken (%w); force replaces it", wrapper.ErrExists, add.ID, err)
	}
	out, err := wrapper.Merge(old, add, force)
	if err != nil {
		return nil, err
	}
	if out.Is(wrapper.TypeDriver) {
		err = s.driverFree(out.ID)
	}
	return out, err
}

func (s *Server) handleWrapperRemove(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	s.wrap.mu.Lock()
	err := func() error {
		if action == "" {
			return s.opt.Wrappers.Remove(id)
		}
		spec, err := s.opt.Wrappers.Get(id)
		if err != nil {
			return err
		}
		if _, _, err := spec.Action(action); err != nil {
			return err
		}
		delete(spec.Actions, action)
		if err := spec.Check(); err != nil {
			return fmt.Errorf("%w: without %s: %w", errRequest, action, err)
		}
		return s.opt.Wrappers.Save(spec)
	}()
	s.wrap.mu.Unlock()
	if err != nil {
		respondErr(w, err)
		return
	}
	s.syncWrappers()
	respondJSON(w, http.StatusOK, map[string]any{"removed": strings.TrimSuffix(id+"/"+action, "/")})
}

// handleWrapperRun calls an action: the body is the object of its arguments.
// ?raw=1 returns the bare result instead of an envelope.
func (s *Server) handleWrapperRun(w http.ResponseWriter, r *http.Request) {
	args := map[string]any{}
	if r.Header.Get("Sec-Fetch-Mode") != "" && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		respondError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil && !errors.Is(err, io.EOF) {
		respondError(w, http.StatusBadRequest, "the body must be a JSON object of arguments: "+err.Error())
		return
	}
	spec, err := s.wrapperByID(r.PathValue("id"))
	if err != nil {
		respondErr(w, err)
		return
	}
	start := time.Now()
	name, out, err := s.runWrapper(r.Context(), spec, r.PathValue("action"), args)
	if err != nil {
		respondErr(w, err)
		return
	}
	if r.URL.Query().Get("raw") == "" {
		respondJSON(w, http.StatusOK, map[string]any{"wrapper": spec.ID, "action": name, "result": out, "elapsed_ms": time.Since(start).Milliseconds()})
		return
	}
	if t, ok := out.(string); ok {
		// Never a page of this origin, whatever the action returned.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, t)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (s *Server) runWrapper(ctx context.Context, spec *wrapper.Spec, action string, args map[string]any) (string, any, error) {
	name, a, err := spec.Action(action)
	if err != nil {
		if len(spec.Actions) == 0 && len(spec.Driver) > 0 {
			err = fmt.Errorf("%w: ask it as a site: POST /v1/ask with \"driver\": %q", err, spec.ID)
		}
		return "", nil, err
	}
	out, err := a.Run(ctx, s.eng, spec.ID+"/"+name, args)
	return name, out, err
}

// answerWrapped is the engine's way to the action behind a driver.
func (s *Server) answerWrapped(ctx context.Context, target string, msgs []engine.Message) (string, error) {
	id, action, _ := strings.Cut(target, "/")
	spec, err := s.wrapperByID(id)
	if err != nil {
		return "", err
	}
	_, a, err := spec.Action(action)
	if err != nil {
		return "", err
	}
	args, err := a.PromptArgs(msgs)
	if err != nil {
		return "", err
	}
	_, out, err := s.runWrapper(ctx, spec, action, args)
	if err != nil {
		return "", err
	}
	return wrapper.Text(out), nil
}

// learnChat finds out how to drive a chat site, and asks it once through the
// new driver before it counts.
func (s *Server) learnChat(ctx context.Context, id, label, url string) (json.RawMessage, error) {
	raw, err := s.eng.LearnChat(ctx, id, label, url)
	if err != nil {
		return nil, err
	}
	d, err := driver.Parse(raw)
	if err != nil {
		return nil, err
	}
	return raw, s.eng.TryDriver(ctx, d)
}
