// Package media makes images, videos, music and speech with free tiers and
// returns the file itself.
//
// The contract is Provider; every implementation is listed once, in
// registry.go. What a provider sends back is checked against the kind asked
// for, so an error page never ends up saved as a picture.
package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Kind is what gets made.
type Kind string

const (
	Image  Kind = "image"
	Video  Kind = "video"
	Music  Kind = "music"
	Speech Kind = "speech"
)

// Kinds is every kind, in the order the help lists them.
var Kinds = []Kind{Image, Video, Music, Speech}

// Request is one thing to make. Zero values mean the provider's default.
type Request struct {
	Kind          Kind
	Prompt        string // the text to read, for Speech
	Model         string
	Voice         string
	Width, Height int
	Seconds       int
	Seed          int64 // Generate fills in a random one when 0
}

// Provider is one free source of media.
type Provider struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kinds []Kind `json:"kinds"`
	// Limits is the free allowance; Note is what to know before using it.
	Limits string `json:"limits"`
	Note   string `json:"note,omitempty"`
	// Env are the environment variables needed, all of them; A|B means
	// either one.
	Env []string `json:"env,omitempty"`
	// Manual keeps the provider out of auto: slow or unverified.
	Manual bool `json:"manual,omitempty"`
	// Pool names an allowance several providers share: once it is used up,
	// auto skips the rest of them.
	Pool string `json:"pool,omitempty"`

	make func(ctx context.Context, r Request) ([]byte, error)
}

// Result is a finished file.
type Result struct {
	Provider string `json:"provider"`
	Kind     Kind   `json:"kind"`
	Mime     string `json:"mime"`
	Ext      string `json:"-"`
	Seed     int64  `json:"seed"`
	Data     []byte `json:"-"`
}

var (
	ErrUnknown = errors.New("unknown media provider")
	// ErrQuota is a free allowance that is used up.
	ErrQuota = errors.New("free allowance used up")
	// ErrKey is a missing or rejected API key.
	ErrKey = errors.New("API key needed")
	// ErrBusy is a service that is full right now.
	ErrBusy = errors.New("busy")
)

// maxFile caps what one provider may send.
const maxFile = 256 << 20

// Ready reports whether the keys p needs are set.
func (p Provider) Ready() error {
	for _, e := range p.Env {
		if env(e) == "" {
			return fmt.Errorf("%w: set $%s", ErrKey, strings.ReplaceAll(e, "|", " or $"))
		}
	}
	return nil
}

// env returns the first set variable of a list written A|B.
func env(names string) string {
	for _, n := range strings.Split(names, "|") {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

// For returns the providers that make k, in the order auto tries them.
func For(k Kind) []Provider {
	var ps []Provider
	for _, p := range Providers() {
		if slices.Contains(p.Kinds, k) {
			ps = append(ps, p)
		}
	}
	return ps
}

// Names lists every provider id.
func Names() []string {
	var n []string
	for _, p := range Providers() {
		n = append(n, p.ID)
	}
	return n
}

// Generate makes r with the provider called name; "auto" or "" tries every
// provider of the kind that is ready and not manual, in order.
func Generate(ctx context.Context, name string, r Request) (Result, error) {
	return generate(ctx, For(r.Kind), name, r)
}

func generate(ctx context.Context, ps []Provider, name string, r Request) (Result, error) {
	if strings.TrimSpace(r.Prompt) == "" {
		return Result{}, errors.New("empty prompt")
	}
	if r.Seed == 0 {
		r.Seed = randomSeed()
	}
	if name != "" && name != "auto" {
		for _, p := range ps {
			if p.ID == name {
				return run(ctx, p, r)
			}
		}
		var have []string
		for _, p := range ps {
			have = append(have, p.ID)
		}
		return Result{}, fmt.Errorf("%w %q for %s (have: %s)", ErrUnknown, name, r.Kind, strings.Join(have, ", "))
	}
	var errs []error
	spent := map[string]bool{}
	for _, p := range ps {
		if p.Manual || spent[p.Pool] {
			continue
		}
		res, err := run(ctx, p, r)
		if err == nil {
			return res, nil
		}
		errs = append(errs, err)
		if p.Pool != "" && errors.Is(err, ErrQuota) {
			spent[p.Pool] = true
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return Result{}, fmt.Errorf("no provider makes %s by itself: name one with --provider (see `wrapi media providers`)", r.Kind)
	}
	return Result{}, fmt.Errorf("no provider made the %s: %w", r.Kind, errors.Join(errs...))
}

func run(ctx context.Context, p Provider, r Request) (Result, error) {
	if err := p.Ready(); err != nil {
		return Result{}, fmt.Errorf("%s: %w", p.ID, err)
	}
	data, err := p.make(ctx, r)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", p.ID, err)
	}
	mime, ext := sniff(data)
	if !fits(r.Kind, mime) {
		return Result{}, fmt.Errorf("%s: sent %s instead of %s", p.ID, orUnknown(mime), r.Kind)
	}
	return Result{Provider: p.ID, Kind: r.Kind, Mime: mime, Ext: ext, Seed: r.Seed, Data: data}, nil
}

func orUnknown(mime string) string {
	if mime == "" {
		return "something unreadable"
	}
	return mime
}

func fits(k Kind, mime string) bool {
	want := "audio/"
	if k == Image || k == Video {
		want = string(k) + "/"
	}
	return strings.HasPrefix(mime, want)
}

// sniff names the type of data by its content, never by what the server
// claims.
func sniff(b []byte) (mime, ext string) {
	has := func(at int, s string) bool { return len(b) >= at+len(s) && string(b[at:at+len(s)]) == s }
	switch {
	case has(0, "\xff\xd8\xff"):
		return "image/jpeg", "jpg"
	case has(0, "\x89PNG\r\n\x1a\n"):
		return "image/png", "png"
	case has(0, "GIF8"):
		return "image/gif", "gif"
	case has(0, "RIFF") && has(8, "WEBP"):
		return "image/webp", "webp"
	case has(0, "RIFF") && has(8, "WAVE"):
		return "audio/wav", "wav"
	case has(4, "ftypavif"):
		return "image/avif", "avif"
	case has(4, "ftypM4A"):
		return "audio/mp4", "m4a"
	case has(4, "ftyp"):
		return "video/mp4", "mp4"
	case has(0, "\x1a\x45\xdf\xa3"):
		return "video/webm", "webm"
	case has(0, "fLaC"):
		return "audio/flac", "flac"
	case has(0, "OggS"):
		return "audio/ogg", "ogg"
	case has(0, "ID3"), len(b) > 1 && b[0] == 0xff && b[1]&0xe6 == 0xe2: // MPEG layer III
		return "audio/mpeg", "mp3"
	}
	mime, _, _ = strings.Cut(http.DetectContentType(b), ";")
	return mime, ""
}

// Save writes the file to path, through a temporary file next to it so a
// failure leaves nothing half-written. A path without an extension gets the
// one of the content. It returns the path written.
func (r Result) Save(path string) (string, error) {
	if filepath.Ext(path) == "" && r.Ext != "" {
		path += "." + r.Ext
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".wrapi-media-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, bytes.NewReader(r.Data))
	if e := f.Chmod(0o644); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	return path, os.Rename(f.Name(), path)
}
