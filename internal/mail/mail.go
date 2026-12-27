// Package mail wraps disposable e-mail services (mail.tm, Guerrilla Mail,
// temp-mail.io, 1secmail): make an inbox, list and read what arrives, and
// pull one-time codes and verification links out of it.
//
// The contract is Provider; every implementation is listed once, in
// registry.go, so callers never change when a provider is added. Sending is
// optional (Sender): only providers that support it implement it.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Box is one mailbox. Secrets (passwords, tokens, session ids) stay in
// Secrets: they are saved with mode 0600 and never printed or logged.
type Box struct {
	Provider string            `json:"provider"`
	Address  string            `json:"address"`
	Created  time.Time         `json:"created"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// Public is what may be shown of a box: everything but its secrets.
type Public struct {
	Provider string    `json:"provider"`
	Address  string    `json:"address"`
	Created  time.Time `json:"created"`
}

// Public drops the secrets.
func (b Box) Public() Public { return Public{b.Provider, b.Address, b.Created} }

// Message is one e-mail. List fills the header fields and Intro; Read
// fills Text and HTML too.
type Message struct {
	ID      string    `json:"id"`
	From    string    `json:"from"`
	Subject string    `json:"subject"`
	Date    time.Time `json:"date,omitzero"`
	Intro   string    `json:"intro,omitempty"`
	Text    string    `json:"text,omitempty"`
	HTML    string    `json:"html,omitempty"`
	// System marks the provider's own mail (a welcome note), which never
	// carries a code anyone waits for.
	System bool `json:"system,omitempty"`
}

// Provider is a disposable mail service.
type Provider interface {
	Name() string
	// About is one line for `wrapi mail providers`.
	About() string
	New(ctx context.Context) (Box, error)
	List(ctx context.Context, b Box) ([]Message, error)
	Read(ctx context.Context, b Box, id string) (Message, error)
}

// Sender is a Provider that can also send mail from its boxes.
type Sender interface {
	Send(ctx context.Context, b Box, to, subject, body string) error
}

// ErrUnknown is returned for a provider name that is not registered.
var ErrUnknown = errors.New("unknown mail provider")

// Get returns the registered provider called name.
func Get(name string) (Provider, error) {
	for _, p := range Providers() {
		if p.Name() == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w %q (have: %s)", ErrUnknown, name, strings.Join(Names(), ", "))
}

// Names lists the registered providers in the order `auto` tries them.
func Names() []string {
	var n []string
	for _, p := range Providers() {
		n = append(n, p.Name())
	}
	return n
}

// New makes a box at the provider called name; "auto" or "" tries every
// provider in order and keeps the first that works.
func New(ctx context.Context, name string) (Box, error) {
	if name != "" && name != "auto" {
		p, err := Get(name)
		if err != nil {
			return Box{}, err
		}
		return p.New(ctx)
	}
	var errs []error
	for _, p := range Providers() {
		b, err := p.New(ctx)
		if err == nil {
			return b, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
		if ctx.Err() != nil {
			break
		}
	}
	return Box{}, fmt.Errorf("no provider made a mailbox: %w", errors.Join(errs...))
}

// For returns the provider that made b.
func For(b Box) (Provider, error) { return Get(b.Provider) }

// --- HTTP helpers shared by the providers ---

const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// call sends a request and decodes a JSON answer into out (when not nil).
// Errors name the host and path only: some providers carry their session
// token in the query, and it must not reach logs.
func call(ctx context.Context, c *http.Client, method, rawURL string, body any, header http.Header, out any) error {
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	var r io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = strings.NewReader(string(buf))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
	if err != nil {
		return fmt.Errorf("bad request to %s", where(rawURL))
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s %s: %v", method, where(rawURL), err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %v", method, where(rawURL), err)
	}
	if resp.StatusCode >= 300 {
		return &StatusError{Code: resp.StatusCode, Where: method + " " + where(rawURL)}
	}
	if out == nil || len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: unexpected answer: %v", method, where(rawURL), err)
	}
	return nil
}

// StatusError is an HTTP answer that is not a success.
type StatusError struct {
	Code  int
	Where string
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.Where, e.Code) }

// where is the host and path of a URL, without the query.
func where(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(bad url)"
	}
	return u.Host + u.Path
}

// str turns a JSON scalar (string or number) into a string.
func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return fmt.Sprintf("%.0f", t)
	case json.Number:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

// unixTime reads seconds since 1970 given as a string or number.
func unixTime(v any) time.Time {
	var n int64
	if _, err := fmt.Sscan(str(v), &n); err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

// parseTime reads the common timestamp layouts of the providers.
func parseTime(s string) time.Time {
	for _, l := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
