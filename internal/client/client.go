// Package client talks to a WRAPI server. Everything outside the server (the
// CLI, the agent, chains, the MCP bridge) goes through it.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client is one server.
type Client struct {
	Addr  string
	Token string
}

// Error is an error status of the server.
type Error struct {
	Status     int
	Msg        string
	Code       string        // tells errors of one status apart, e.g. CodeChatFull
	RetryAfter time.Duration // 0: the server did not say
}

// CodeChatFull: the site will not take more in this conversation; a new
// one may go on.
const CodeChatFull = "chat_full"

func (e *Error) Error() string { return e.Msg }

// ErrBusy means that another conversation uses the only chat of a site.
var ErrBusy = errors.New("another agent is using")

// ErrUnreachable means that no server answers.
var ErrUnreachable = errors.New("is the server running? `wrapi serve` or `wrapi start`")

// Do performs an API call; the caller closes the body. Error statuses become
// *Error.
func (c *Client) Do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.Addr+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w (%w)", err, ErrUnreachable)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := &Error{Status: resp.StatusCode}
	out.Msg, out.Code = errorText(raw)
	if out.Msg == "" {
		out.Msg = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(raw))
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		out.RetryAfter = time.Duration(s) * time.Second
	}
	return nil, out
}

// errorText reads both error shapes of the server.
func errorText(raw []byte) (msg, code string) {
	var plain struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(raw, &plain) == nil {
		return plain.Error, plain.Code
	}
	var openAI struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &openAI)
	code, _ = openAI.Error.Code.(string)
	return openAI.Error.Message, code
}

// Call performs an API call and decodes the reply into out (nil: ignored).
func (c *Client) Call(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.Do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Reachable reports whether a server answers at all.
func (c *Client) Reachable() bool {
	h := http.Client{Timeout: 2 * time.Second}
	resp, err := h.Get("http://" + c.Addr + "/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// Source is a citation of an answer.
type Source struct {
	Site    string `json:"site,omitempty"`
	Title   string `json:"title,omitempty"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// Answer is the reply to one prompt.
type Answer struct {
	Answer  string   `json:"answer"`
	Sources []Source `json:"sources"`
	URL     string   `json:"url,omitempty"`
	Session string   `json:"session"`
	Driver  string   `json:"driver,omitempty"`
	Mode    string   `json:"mode"`
	Partial bool     `json:"partial,omitempty"`
	Elapsed int64    `json:"elapsed_ms"`
	Error   string   `json:"error,omitempty"`
}

// Driver describes an installed site.
type Driver struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Default    bool     `json:"default"`
	LoginURL   string   `json:"login_url"`
	MaxPrompt  int      `json:"max_prompt"`
	MaxTurns   int      `json:"max_turns,omitempty"`
	MaxContext int      `json:"max_context,omitempty"`
	Opener     string   `json:"opener"`
	SingleTab  bool     `json:"single_tab"`
	Status     string   `json:"status"`     // ok | cooling | "" (not used yet)
	CooldownS  int      `json:"cooldown_s"` // while cooling
	LastError  string   `json:"last_error,omitempty"`
	AvgMS      int      `json:"avg_ms,omitempty"`
	Members    []string `json:"members,omitempty"` // of the pool
	Kind       string   `json:"kind,omitempty"`    // "chain" for chains offered as models
}

// Drivers lists the installed sites; the pool is among them.
func (c *Client) Drivers(ctx context.Context) ([]Driver, error) {
	var out struct {
		Data []struct {
			Wrapi Driver `json:"wrapi"`
		} `json:"data"`
	}
	if err := c.Call(ctx, "GET", "/v1/models", nil, &out); err != nil {
		return nil, err
	}
	list := make([]Driver, 0, len(out.Data))
	for _, d := range out.Data {
		if d.Wrapi.Kind == "" {
			list = append(list, d.Wrapi)
		}
	}
	return list, nil
}

// Pick resolves a driver choice ("" is the default, "a,b" a list in order of
// preference, "pool" the configured one). Sites that are cooling down go
// last.
func (c *Client) Pick(ctx context.Context, spec string) ([]Driver, error) {
	all, err := c.Drivers(ctx)
	if err != nil {
		return nil, err
	}
	return pick(all, spec)
}

func pick(all []Driver, spec string) ([]Driver, error) {
	byID := map[string]Driver{}
	var names []string
	for _, d := range all {
		byID[d.ID] = d
		if spec == "" && d.Default {
			names = []string{d.ID}
		}
	}
	for _, n := range strings.Split(spec, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		d, ok := byID[n]
		if !ok {
			return nil, fmt.Errorf("unknown driver %q (see wrapi drivers)", n)
		}
		if len(d.Members) > 0 {
			names = append(names, d.Members...)
		} else {
			names = append(names, n)
		}
	}
	var ready, cooling []Driver
	seen := map[string]bool{}
	for _, n := range names {
		d, ok := byID[n]
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		if d.Status == "cooling" {
			cooling = append(cooling, d)
		} else {
			ready = append(ready, d)
		}
	}
	if len(ready)+len(cooling) == 0 {
		return nil, fmt.Errorf("no driver matches %q (see wrapi drivers)", spec)
	}
	return append(ready, cooling...), nil
}

// DeleteSession drops a conversation.
func (c *Client) DeleteSession(ctx context.Context, id string) error {
	return c.Call(ctx, "DELETE", "/v1/sessions?id="+url.QueryEscape(id), nil, nil)
}
