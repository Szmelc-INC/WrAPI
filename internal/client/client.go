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

	"wrapi/internal/driver"
)

// AdminHeader carries the key of the management endpoints.
const AdminHeader = "X-Wrapi-Admin"

// Client is one server.
type Client struct {
	Addr  string
	Token string
	// Admin is the key of the management endpoints (package admin); "": not
	// sent.
	Admin string
	// NoLocal keeps refusals away from the local model that takes what the
	// sites decline.
	NoLocal bool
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
	if c.NoLocal {
		req.Header.Set("X-Wrapi-No-Local", "1")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Admin != "" {
		req.Header.Set(AdminHeader, c.Admin)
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
	Members    []string `json:"members,omitempty"` // of the pool, and of "auto" with the best first
	Kind       string   `json:"kind,omitempty"`    // "chain" for chains offered as models, "router" for router/MODEL
	InPool     bool     `json:"in_pool,omitempty"` // of a router/MODEL: the pool has it
	// RefusalLocal marks the driver that gets what others decline: "open",
	// or "quiet" while the GPU must stay quiet.
	RefusalLocal string `json:"refusal_local,omitempty"`
	// MinReplyS is the least time a reply gets, in seconds: a model on the
	// local GPU may first wait for another one and then load.
	MinReplyS int `json:"min_reply_s,omitempty"`

	// What "auto" goes by, see driver.AutoSpec.
	Auto     *driver.AutoSpec    `json:"auto,omitempty"`      // nil: never chosen
	Score    float64             `json:"score,omitempty"`     // about 0 to 1
	RecentOK int                 `json:"recent_ok,omitempty"` // answers among the Recent results
	Recent   int                 `json:"recent,omitempty"`
	Today    int                 `json:"today,omitempty"`    // answers
	CappedS  int                 `json:"capped_s,omitempty"` // until its daily cap ends
	Excluded string              `json:"excluded,omitempty"` // why "auto" does not choose it now
	Tagged   map[string][]string `json:"tagged,omitempty"`   // of "auto": its members by tag
}

// Drivers lists the installed sites; "auto" and the pool are among them, and
// so are the router/MODEL members of the pool, which cool down like sites.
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
		if d.Wrapi.Kind == "" || d.Wrapi.InPool {
			list = append(list, d.Wrapi)
		}
	}
	return list, nil
}

// Routes lists the router/ROUTE drivers: the route aliases of the
// szmelc-router behind the server, as far as it could read them.
func (c *Client) Routes(ctx context.Context) ([]string, error) {
	var out struct {
		Data []struct {
			Wrapi Driver `json:"wrapi"`
		} `json:"data"`
	}
	if err := c.Call(ctx, "GET", "/v1/models", nil, &out); err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range out.Data {
		if d.Wrapi.Kind == "router" {
			ids = append(ids, d.Wrapi.ID)
		}
	}
	return ids, nil
}

// Pick resolves a driver choice ("" is the default, "a,b" a list in order of
// preference, "pool" the configured one, "auto" the best of it). Sites that
// are cooling down go last.
func (c *Client) Pick(ctx context.Context, spec string) ([]Driver, error) {
	all, err := c.Drivers(ctx)
	if err != nil {
		return nil, err
	}
	return pick(all, spec)
}

// Cooldown is how long no site of a driver choice can be used: 0 when one is
// usable now. An error means that the choice names no installed site.
func Cooldown(all []Driver, spec string) (time.Duration, error) {
	list, err := pick(all, spec)
	if err != nil {
		return 0, err
	}
	wait := time.Duration(-1)
	for _, d := range list {
		if d.Status != "cooling" {
			return 0, nil
		}
		if left := time.Duration(max(1, d.CooldownS)) * time.Second; wait < 0 || left < wait {
			wait = left
		}
	}
	return wait, nil
}

func pick(all []Driver, spec string) ([]Driver, error) {
	byID := map[string]Driver{}
	def := ""
	for _, d := range all {
		byID[d.ID] = d
		if d.Default {
			def = d.ID
		}
	}
	if strings.TrimSpace(spec) == "" {
		spec = def
	}
	var usable, cooling, capped []Driver
	seen := map[string]bool{}
	add := func(id string, auto bool) {
		d, ok := byID[id]
		if !ok && routed(id) {
			d, ok = Driver{ID: id, Label: id, Kind: "router"}, true
		}
		switch {
		case !ok || seen[id]:
			return
		case auto && d.CappedS > 0:
			// Only "auto" keeps to the cap: the list may still name the site.
			capped = append(capped, d)
			return
		case d.Status == "cooling":
			cooling = append(cooling, d)
		default:
			usable = append(usable, d)
		}
		seen[id] = true
	}
	for _, n := range strings.Split(spec, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		tag, auto, err := driver.ParseAuto(n)
		if err != nil {
			return nil, err
		}
		if auto {
			n = driver.AutoID
		}
		d, ok := byID[n]
		if !ok && routed(n) {
			d, ok = Driver{ID: n}, true
		}
		if !ok {
			return nil, fmt.Errorf("unknown driver %q (see wrapi drivers)", n)
		}
		members := d.Members
		if tag != "" {
			members = d.Tagged[tag]
		}
		if len(members) == 0 {
			members = []string{n}
		}
		for _, m := range members {
			add(m, auto)
		}
	}
	for _, d := range capped {
		if !seen[d.ID] {
			d.Status, d.CooldownS = "cooling", max(d.CooldownS, d.CappedS)
			cooling = append(cooling, d)
		}
	}
	if len(usable)+len(cooling) == 0 {
		return nil, fmt.Errorf("no driver matches %q (see wrapi drivers)", spec)
	}
	return append(usable, cooling...), nil
}

// RouterPrefix starts the drivers that a szmelc-router behind the server
// answers ("router/fast", "router/groq/MODEL"). /v1/models lists only the
// router's own routes, so any such name is taken; the server checks it.
const RouterPrefix = "router/"

func routed(id string) bool {
	return strings.HasPrefix(id, RouterPrefix) && len(id) > len(RouterPrefix)
}

// DeleteSession drops a conversation.
func (c *Client) DeleteSession(ctx context.Context, id string) error {
	return c.Call(ctx, "DELETE", "/v1/sessions?id="+url.QueryEscape(id), nil, nil)
}
