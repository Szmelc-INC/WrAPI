package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
)

const userAgent = "wrapi-media/1 (+https://github.com/Szmelc-INC/WrAPI)"

func randomSeed() int64 { return rand.Int64N(1<<31-2) + 1 }

// send makes one request (a JSON POST when body is not nil) and returns the
// response of a success; the caller closes it.
func send(ctx context.Context, method, u string, head map[string]string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, errors.New("bad request address")
	}
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range head {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// The address may hold the prompt or an account id: name the host only.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("%s: %w", req.URL.Host, err)
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	msg := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, errorText(b))
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusPaymentRequired:
		return nil, fmt.Errorf("%w (%s)", ErrQuota, msg)
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%w (%s)", ErrKey, msg)
	case http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w (%s)", ErrBusy, msg)
	}
	return nil, errors.New(msg)
}

// fetch is send that reads the whole answer.
func fetch(ctx context.Context, method, u string, head map[string]string, body any) ([]byte, error) {
	resp, err := send(ctx, method, u, head, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFile+1))
	if err == nil && len(b) > maxFile {
		err = fmt.Errorf("answer over %d MiB", maxFile>>20)
	}
	return b, err
}

// fetchJSON is fetch into out.
func fetchJSON(ctx context.Context, method, u string, head map[string]string, body, out any) error {
	b, err := fetch(ctx, method, u, head, body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("unreadable answer: %w", err)
	}
	return nil
}

// errorText finds the message in an error answer, one short line of it.
func errorText(b []byte) string {
	var v struct {
		Error   any
		Message string
		Errors  []struct{ Message string }
	}
	s := string(b)
	if json.Unmarshal(b, &v) == nil {
		switch e := v.Error.(type) {
		case string:
			s = e
		case map[string]any:
			if m, ok := e["message"].(string); ok {
				s = m
			}
		}
		if len(v.Errors) > 0 {
			s = v.Errors[0].Message
		}
		if v.Message != "" {
			s = v.Message
		}
	}
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	if r := []rune(s); len(r) > 240 {
		s = string(r[:240]) + "…"
	}
	return s
}
