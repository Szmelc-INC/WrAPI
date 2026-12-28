package server

// The management of the browser, POST /v1/browser/AREA/VERB: see package
// browser for the table of operations.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"wrapi/internal/browser"
	"wrapi/internal/engine"
	"wrapi/internal/profile"
)

func (s *Server) browserRoutes() {
	env := &browser.Env{Engine: s.eng, Profiles: s.opt.Profiles, Switch: s.switchProfile}
	s.mux.HandleFunc("GET /v1/browser/ops", func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(w, http.StatusOK, map[string]any{"ops": browser.Ops, "areas": browser.AreaAbout})
	})
	s.mux.HandleFunc("POST /v1/browser/{area}/{verb}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		op, err := browser.Find(r.PathValue("area"), r.PathValue("verb"))
		if err != nil {
			respondErr(w, err)
			return
		}
		args := map[string]any{}
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil && !errors.Is(err, io.EOF) {
			respondError(w, http.StatusBadRequest, "the body must be a JSON object of arguments: "+err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		out, err := op.Run(ctx, env, args)
		if err != nil {
			respondErr(w, err)
			return
		}
		if b, ok := out.(browser.Blob); ok {
			// A download, never a page of this origin.
			w.Header().Set("Content-Type", b.Type)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": b.Name}))
			_, _ = w.Write(b.Data)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"result": out})
	}))
}

// switchProfile moves the running browser to a registered profile.
func (s *Server) switchProfile(name string) error {
	if err := profile.ValidName(name); err != nil {
		return fmt.Errorf("%w: %w", errRequest, err)
	}
	if _, err := s.opt.Profiles.Path(name); err != nil {
		return fmt.Errorf("%w: %w", engine.ErrNotFound, err)
	}
	_, dir, err := s.opt.Profiles.Resolve(name)
	if err == nil {
		err = s.eng.SwitchProfile(name, dir)
	}
	if err == nil && s.opt.ProfileDir != "" {
		s.health.open(dir, "")
	}
	return err
}
