// Package sms wraps free receive-SMS sites: public phone numbers whose
// incoming messages anyone can read on the site's page. It only reads
// those public pages; it never sends anything.
//
// The contract is Receiver; every implementation is listed once, in
// registry.go. Sending is a separate contract (Sender, see gateways.go)
// with no implementation yet.
package sms

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Number is one public phone number. ID is what the provider needs to
// find its page again.
type Number struct {
	Provider string    `json:"provider"`
	Number   string    `json:"number"`
	Country  string    `json:"country,omitempty"`
	ID       string    `json:"id"`
	Added    time.Time `json:"added,omitzero"`
}

// Message is one SMS as the site shows it. Age is the site's own wording
// ("44 minutes ago"); Code is the one-time code the site found, if any.
type Message struct {
	From string `json:"from"`
	Text string `json:"text"`
	Code string `json:"code,omitempty"`
	Age  string `json:"age,omitempty"`
}

// Receiver is a receive-SMS site.
type Receiver interface {
	Name() string
	// About is one line for `wrapi sms providers`.
	About() string
	// Numbers lists the numbers the site shows now.
	Numbers(ctx context.Context) ([]Number, error)
	// Inbox lists the messages of one of them, newest first.
	Inbox(ctx context.Context, n Number) ([]Message, error)
}

// ErrUnknown is returned for a provider name that is not registered.
var ErrUnknown = errors.New("unknown sms provider")

// ErrNoNumber is returned when no provider lists the number asked for.
var ErrNoNumber = errors.New("no provider lists that number")

// Get returns the registered receiver called name.
func Get(name string) (Receiver, error) {
	for _, r := range Receivers() {
		if r.Name() == name {
			return r, nil
		}
	}
	return nil, fmt.Errorf("%w %q (have: %s)", ErrUnknown, name, strings.Join(Names(), ", "))
}

// Names lists the registered receivers.
func Names() []string {
	var n []string
	for _, r := range Receivers() {
		n = append(n, r.Name())
	}
	return n
}

// pick is the receivers called name, or all of them for "auto" or "".
func pick(name string) ([]Receiver, error) {
	if name == "" || name == "auto" {
		return Receivers(), nil
	}
	r, err := Get(name)
	if err != nil {
		return nil, err
	}
	return []Receiver{r}, nil
}

// Numbers lists the numbers of the provider called name, or of every
// provider for "auto"; providers that fail are skipped unless all do.
func Numbers(ctx context.Context, name string) ([]Number, error) {
	rs, err := pick(name)
	if err != nil {
		return nil, err
	}
	var all []Number
	var errs []error
	for _, r := range rs {
		ns, err := r.Numbers(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name(), err))
			continue
		}
		all = append(all, ns...)
	}
	if len(all) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return all, nil
}

// Find looks a number up by its digits ("+49 491 5586218322",
// "494915586218322") or by provider:ID ("receivesms:de/22820").
func Find(ctx context.Context, name, number string) (Number, Receiver, error) {
	if p, id, ok := strings.Cut(number, ":"); ok && !strings.ContainsAny(p, "+0123456789 ") {
		r, err := Get(p)
		if err != nil {
			return Number{}, nil, err
		}
		return Number{Provider: p, ID: id}, r, nil
	}
	want := digits(number)
	if want == "" {
		return Number{}, nil, fmt.Errorf("%q is not a phone number", number)
	}
	ns, err := Numbers(ctx, name)
	if err != nil {
		return Number{}, nil, err
	}
	for _, n := range ns {
		if digits(n.Number) == want {
			r, err := Get(n.Provider)
			return n, r, err
		}
	}
	return Number{}, nil, fmt.Errorf("%w: %s", ErrNoNumber, number)
}

func digits(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// --- HTTP and HTML helpers shared by the providers ---

const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// page fetches one HTML page.
func page(ctx context.Context, c *http.Client, rawURL string) (string, error) {
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("bad request to %s", rawURL)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html")
	resp, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("GET %s: %v", rawURL, err)
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET %s: HTTP %d", rawURL, resp.StatusCode)
	}
	return string(data), nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

// text is an HTML fragment as plain text on one line.
func text(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(s, " "))), " ")
}
