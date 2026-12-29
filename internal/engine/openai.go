package engine

// The "openai" API kind: any OpenAI-compatible /chat/completions endpoint
// (OpenRouter, Groq, Gemini, DeepSeek, a szmelc-router …).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"wrapi/internal/driver"
)

// Szmelc routing layers name themselves in HopHeader (comma-separated) on
// every request they hand on; each refuses a request that already has its
// own name, so no request goes round between WRAPI and szmelc-router.
const (
	HopHeader = "X-Szmelc-Hop"
	HopName   = "wrapi"
)

type hopsKey struct{}

// WithHops records the routing layers a request already went through.
func WithHops(ctx context.Context, hops []string) context.Context {
	return context.WithValue(ctx, hopsKey{}, hops)
}

// Hops returns the layers recorded by WithHops.
func Hops(ctx context.Context) []string {
	h, _ := ctx.Value(hopsKey{}).([]string)
	return h
}

// ParseHops splits HopHeader values into names.
func ParseHops(values []string) []string {
	var out []string
	for _, v := range values {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				out = append(out, h)
			}
		}
	}
	return out
}

var envRefRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expandEnv fills ${NAME} and ${NAME:-default} from the environment;
// missing names the variables that are unset and have no default.
func expandEnv(s string) (out string, missing []string) {
	out = envRefRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := envRefRE.FindStringSubmatch(m)
		if v := os.Getenv(sub[1]); v != "" {
			return v
		}
		if !strings.Contains(m, ":-") {
			missing = append(missing, "$"+sub[1])
		}
		return sub[2]
	})
	return out, missing
}

// sendsHops tells whether requests to base carry HopHeader: those to a
// Szmelc layer and to this machine, never those to outside APIs.
func sendsHops(a *driver.APISpec, base string) bool {
	if a.Layer != "" {
		return true
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// openaiPost is apiPost for the "openai" protocol.
func openaiPost(ctx context.Context, spec *driver.Spec, msgs []Message, onDelta func(string)) (text string, retry bool, err error) {
	a := spec.API
	base, missing := expandEnv(a.URL)
	base = strings.TrimRight(base, "/")
	if len(missing) > 0 {
		return "", false, fmt.Errorf("%s: %w: set %s (api.url %s)", spec.Label, ErrLoggedOut, strings.Join(missing, ", "), a.URL)
	}
	key := driver.APIKey(a)
	if a.KeyEnv != "" && key == "" {
		return "", false, fmt.Errorf("%s: %w: set $%s to its API key", spec.Label, ErrLoggedOut, strings.ReplaceAll(a.KeyEnv, "|", " or $"))
	}
	// A local GPU model may take a minute to load and longer to write a
	// whole answer: streamed, its first bytes come long before the response
	// header timeout.
	stream := (onDelta != nil || a.GPU) && !a.NoStream
	fields := map[string]any{}
	for k, v := range a.Params {
		fields[k] = v
	}
	all := msgs
	if a.SystemPrompt != "" {
		all = append([]Message{{Role: "system", Content: a.SystemPrompt}}, msgs...)
	}
	fields["model"], fields["messages"], fields["stream"] = a.Model, all, stream
	body, err := json.Marshal(fields)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	for k, v := range a.Headers {
		v, _ = expandEnv(v)
		req.Header.Set(k, v)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if sendsHops(a, base) {
		req.Header.Set(HopHeader, strings.Join(append(Hops(ctx), HopName), ","))
	}
	resp, err := clientFor(a).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, fmt.Errorf("%s: %w", spec.ID, ctx.Err())
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return "", false, fmt.Errorf("%s: %w: %w: %v", spec.Label, ErrUnavailable, errNoHost, err)
		}
		return "", true, fmt.Errorf("%s: %w: %v", spec.Label, ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg := apiErrorText(resp.Body)
		switch {
		case TooLong(resp.StatusCode, msg):
			if len(msgs) > 1 {
				return "", false, fmt.Errorf("%s: %w (HTTP %d: %s); start a new conversation", spec.Label, ErrChatFull, resp.StatusCode, msg)
			}
			return "", false, fmt.Errorf("%s: %w (HTTP %d: %s); send a long input in parts with `wrapi digest`, or set api.context_tokens to what the model takes in a copy of the driver in the drivers directory (~/.config/wrapi/drivers/%s.json)",
				spec.Label, ErrTooLong, resp.StatusCode, msg, spec.ID)
		case resp.StatusCode == http.StatusTooManyRequests:
			return "", false, fmt.Errorf("%s: %w (HTTP 429: %s)", spec.Label, ErrLimit, msg)
		case resp.StatusCode == http.StatusLoopDetected:
			return "", false, fmt.Errorf("%s: %w: %s", spec.Label, ErrLoop, msg)
		case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
			return "", false, fmt.Errorf("%s: %w: HTTP %d: %s (check $%s)", spec.Label, ErrLoggedOut, resp.StatusCode, msg, a.KeyEnv)
		case resp.StatusCode == http.StatusPaymentRequired:
			return "", false, fmt.Errorf("%s: %w (HTTP 402: %s)", spec.Label, ErrLimit, msg)
		case resp.StatusCode >= 500:
			// 503 is an overloaded model: asking it again at once rarely
			// helps, and another driver may answer meanwhile.
			retry := resp.StatusCode != http.StatusServiceUnavailable
			return "", retry, fmt.Errorf("%s: %w (HTTP %d: %s)", spec.Label, ErrUnavailable, resp.StatusCode, msg)
		}
		return "", false, fmt.Errorf("%s: HTTP %d: %s", spec.Label, resp.StatusCode, msg)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		// Not streamed (asked so, or the API does not stream).
		text, err := openaiWhole(resp.Body)
		if err != nil {
			return "", false, fmt.Errorf("%s: %w: %v", spec.Label, ErrUnavailable, err)
		}
		if onDelta != nil && text != "" {
			onDelta(text)
		}
		return text, false, nil
	}
	return openaiStream(ctx, spec, resp.Body, onDelta)
}

var tooLongRE = regexp.MustCompile(`(?i)context[ _](?:length|window|size)|maximum context|(?:prompt|input|request) is too (?:long|large)|too many (?:input )?tokens`)

// TooLong tells whether an API refused a request for its length.
func TooLong(status int, msg string) bool {
	switch status {
	case http.StatusRequestEntityTooLarge:
		return true
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return tooLongRE.MatchString(msg)
	}
	return false
}

// openaiChunk holds the fields WRAPI reads of a completion or of one of its
// streamed chunks.
type openaiChunk struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func openaiWhole(r io.Reader) (string, error) {
	var c openaiChunk
	if err := json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&c); err != nil {
		return "", fmt.Errorf("reading the answer: %v", err)
	}
	if c.Error != nil && c.Error.Message != "" {
		return "", errors.New(c.Error.Message)
	}
	if len(c.Choices) == 0 {
		return "", errors.New("the answer has no choices")
	}
	return strings.TrimSpace(c.Choices[0].Message.Content), nil
}

// openaiStream reads server-sent events up to "data: [DONE]".
func openaiStream(ctx context.Context, spec *driver.Spec, r io.Reader, onDelta func(string)) (string, bool, error) {
	var sb strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var c openaiChunk
		if json.Unmarshal([]byte(data), &c) != nil {
			continue
		}
		if c.Error != nil && c.Error.Message != "" {
			return "", sb.Len() == 0, fmt.Errorf("%s: %w: %s", spec.Label, ErrUnavailable, c.Error.Message)
		}
		for _, ch := range c.Choices {
			d := ch.Delta.Content
			if d == "" {
				d = ch.Message.Content
			}
			if d == "" {
				continue
			}
			if sb.Len() == 0 {
				d = strings.TrimLeft(d, " \t\r\n")
			}
			sb.WriteString(d)
			if onDelta != nil && d != "" {
				onDelta(d)
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return "", false, fmt.Errorf("%s: %w", spec.ID, ctx.Err())
		}
		// Retrying after text went out would stream it twice.
		return "", sb.Len() == 0, fmt.Errorf("%s: %w: the answer broke off: %v", spec.Label, ErrUnavailable, err)
	}
	return strings.TrimSpace(sb.String()), false, nil
}

// apiErrorText is the message of an error body, short.
func apiErrorText(r io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(r, 4<<10))
	var list []json.RawMessage // Gemini wraps its error in a list
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		raw = list[0]
	}
	var e struct {
		Error json.RawMessage `json:"error"`
		Msg   string          `json:"message"`
	}
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &e) == nil {
		var inner struct {
			Message string `json:"message"`
		}
		var s string
		switch {
		case json.Unmarshal(e.Error, &inner) == nil && inner.Message != "":
			msg = inner.Message
		case json.Unmarshal(e.Error, &s) == nil && s != "":
			msg = s
		case e.Msg != "":
			msg = e.Msg
		}
	}
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}
