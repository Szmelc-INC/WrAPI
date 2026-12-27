// Package filehost wraps free anonymous file hosts (Litterbox, 0x0.st,
// tmpfiles.org, temp.sh, Catbox): send a file, get back a public link.
//
// The contract is Host; every implementation is listed once, in
// registry.go, so callers never change when a host is added. Everything
// uploaded is public to anyone who has the link.
package filehost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// File is what gets uploaded.
type File struct {
	Name string
	Data []byte
}

// Result is one upload. Expires is zero when the host keeps files for
// good (or decides by itself, as 0x0.st does by size).
type Result struct {
	Host    string    `json:"host"`
	URL     string    `json:"url"`
	Name    string    `json:"name"`
	Size    int       `json:"size"`
	Expires time.Time `json:"expires,omitzero"`
}

// Host is a free file host.
type Host interface {
	Name() string
	// About is one line for `wrapi upload --hosts`.
	About() string
	// Upload sends f. expire is how long the file should live: 0 means
	// the host's default; hosts round it up to the nearest lifetime they
	// offer and return ErrExpiry when they offer none that long.
	Upload(ctx context.Context, f File, expire time.Duration) (Result, error)
}

var (
	// ErrUnknown is returned for a host name that is not registered.
	ErrUnknown = errors.New("unknown file host")
	// ErrExpiry is returned by a host that cannot keep a file for the
	// lifetime asked for.
	ErrExpiry = errors.New("host cannot keep the file for that lifetime")
)

// Get returns the registered host called name.
func Get(name string) (Host, error) {
	for _, h := range Hosts() {
		if h.Name() == name {
			return h, nil
		}
	}
	return nil, fmt.Errorf("%w %q (have: %s)", ErrUnknown, name, strings.Join(Names(), ", "))
}

// Names lists the registered hosts in the order `auto` tries them.
func Names() []string {
	var n []string
	for _, h := range Hosts() {
		n = append(n, h.Name())
	}
	return n
}

// Upload sends f to the host called name; "auto" or "" tries every host
// in order and keeps the first that takes the file.
func Upload(ctx context.Context, name string, f File, expire time.Duration) (Result, error) {
	if name != "" && name != "auto" {
		h, err := Get(name)
		if err != nil {
			return Result{}, err
		}
		return h.Upload(ctx, f, expire)
	}
	return uploadAny(ctx, Hosts(), f, expire)
}

func uploadAny(ctx context.Context, hosts []Host, f File, expire time.Duration) (Result, error) {
	var errs []error
	for _, h := range hosts {
		r, err := h.Upload(ctx, f, expire)
		if err == nil {
			return r, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", h.Name(), err))
		if ctx.Err() != nil {
			break
		}
	}
	return Result{}, fmt.Errorf("no host took the file: %w", errors.Join(errs...))
}

// ParseExpiry reads a lifetime: a Go duration (90m, 12h) or whole days
// (3d). Empty is 0, the host's default.
func ParseExpiry(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("bad expiry %q (want e.g. 1h, 90m, 3d)", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("bad expiry %q (want e.g. 1h, 90m, 3d)", s)
	}
	return d, nil
}

// --- HTTP helpers shared by the hosts ---

// userAgent names the client: some hosts (0x0.st) turn browser-looking
// agents away, and none of these needs one.
const userAgent = "wrapi-upload/1 (+https://github.com/Szmelc-INC/WrAPI)"

// post sends a multipart form with the file under fileField and returns
// the answer body.
func post(ctx context.Context, c *http.Client, rawURL string, fields map[string]string, fileField string, f File) ([]byte, error) {
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Minute}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return nil, err
		}
	}
	name := f.Name
	if name == "" {
		name = "file"
	}
	fw, err := mw.CreateFormFile(fileField, name)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(f.Data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, &buf)
	if err != nil {
		return nil, fmt.Errorf("bad request to %s", where(rawURL))
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("POST %s: %v", where(rawURL), err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("POST %s: %v", where(rawURL), err)
	}
	if resp.StatusCode >= 300 {
		return nil, &StatusError{Code: resp.StatusCode, Where: "POST " + where(rawURL), Body: snippet(data)}
	}
	return data, nil
}

// StatusError is an HTTP answer that is not a success.
type StatusError struct {
	Code  int
	Where string
	Body  string
}

func (e *StatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", e.Where, e.Code, e.Body)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Where, e.Code)
}

// link checks that a plain-text answer is one http(s) link.
func link(where string, data []byte) (string, error) {
	s := strings.TrimSpace(string(data))
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(s, " \n<") {
		return "", fmt.Errorf("%s: unexpected answer: %s", where, snippet(data))
	}
	return s, nil
}

func where(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(bad url)"
	}
	return u.Host + u.Path
}

// snippet is the start of an answer, on one line, for error messages.
func snippet(data []byte) string {
	s := strings.Join(strings.Fields(string(data)), " ")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// roundUp picks the shortest of the offered lifetimes (ascending) that is
// at least want; want 0 picks def.
func roundUp(want, def time.Duration, offered ...time.Duration) (time.Duration, error) {
	if want == 0 {
		return def, nil
	}
	for _, o := range offered {
		if o >= want {
			return o, nil
		}
	}
	return 0, ErrExpiry
}

func base(b, def string) string {
	if b == "" {
		return def
	}
	return strings.TrimRight(b, "/")
}
