package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/chain"
	"wrapi/internal/prompts"
)

// Chains can be used as models: "chain/NAME" or "chain/a+b". The last user
// message is the input. Such runs have no directory and end by themselves.

const (
	chainPrefix     = "chain/"
	chainMaxRounds  = 10
	chainMaxAsks    = 100
	chainPatience   = 5 * time.Minute
	chainHeartbeat  = 15 * time.Second
	chainTimeoutMax = time.Hour
)

// Chains configures chains as models.
type Chains struct {
	Library *chain.Library
	Open    func(ctx context.Context, driver, tag string, timeout time.Duration, p prompts.Choice) (chain.Chat, error)
}

func (s *Server) chainModels() []map[string]any {
	var out []map[string]any
	if s.opt.Chains == nil {
		return nil
	}
	for _, e := range s.opt.Chains.Library.List() {
		if e.Error != "" {
			continue
		}
		c, err := s.opt.Chains.Library.Load(e.Name)
		if err != nil || s.refuseChain(c) != nil {
			continue
		}
		out = append(out, map[string]any{
			"id": chainPrefix + e.Name, "object": "model", "created": 1730000000, "owned_by": "wrapi",
			"wrapi": map[string]any{"id": chainPrefix + e.Name, "label": e.About, "kind": "chain"},
		})
	}
	return out
}

func (s *Server) refuseChain(c *chain.Chain) error {
	switch dir, _, forever := s.opt.Chains.Library.Needs(c); {
	case dir:
		return fmt.Errorf("%s works on a directory; use `wrapi chain run`", c.Name)
	case forever:
		return fmt.Errorf("%s runs until it is stopped; use `wrapi chain start`", c.Name)
	}
	return nil
}

func (s *Server) handleChainModel(w http.ResponseWriter, r *http.Request, req chatRequest) {
	name := strings.TrimPrefix(req.Model, chainPrefix)
	if s.opt.Chains == nil {
		respondError(w, http.StatusNotFound, "chains are not available")
		return
	}
	c, err := s.opt.Chains.Library.Load(name)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, chain.ErrUnknown) {
			status = http.StatusNotFound
		}
		respondError(w, status, err.Error())
		return
	}
	if err := s.refuseChain(c); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	input := ""
	for _, m := range req.Messages {
		if m.Role == "user" {
			input = string(m.Content)
		}
	}
	timeout := chainTimeoutMax
	if req.TimeoutS > 0 {
		timeout = min(timeout, s.timeout(req.TimeoutS))
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	run := &chain.Runner{
		Lib: s.opt.Chains.Library, Open: s.opt.Chains.Open, Prompts: s.opt.Prompts, Choice: req.Choice,
		MaxAsks: chainMaxAsks, Patience: chainPatience,
		Rounds: 0, RunID: "api",
	}
	if c.Rounds > chainMaxRounds {
		run.Rounds = chainMaxRounds
	}
	id := "chatcmpl-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	created := time.Now().Unix()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := run.Start(ctx, c, map[string]string{"input": input})
		done <- result{out, err}
	}()

	if !req.Stream {
		res := <-done
		if res.err != nil {
			respondErr(w, res.err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": req.Model,
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": res.out}, "finish_reason": "stop"}},
			"usage":   roughUsage(input, res.out),
		})
		return
	}
	// Chains take minutes: comments keep the connection open.
	out := &stream{w: w, contentType: "text/event-stream"}
	sse := func(delta map[string]any, finish any) {
		b, _ := json.Marshal(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		out.write("data: " + string(b) + "\n\n")
	}
	tick := time.NewTicker(chainHeartbeat)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			out.write(": working\n\n")
			continue
		case res := <-done:
			if res.err != nil {
				if !out.started {
					respondErr(w, res.err)
					return
				}
				b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": agent.Clip(res.err.Error(), 2000), "type": "wrapi_error"}})
				out.write("data: " + string(b) + "\n\n")
			} else {
				sse(map[string]any{"role": "assistant", "content": res.out}, nil)
				sse(map[string]any{}, "stop")
			}
			out.write("data: [DONE]\n\n")
			return
		}
	}
}
