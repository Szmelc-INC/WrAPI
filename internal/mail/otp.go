package mail

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	reDrop    = regexp.MustCompile(`(?is)<(script|style|head)\b.*?</(script|style|head)>`)
	reBreak   = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6]|table)>`)
	reTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpace   = regexp.MustCompile(`[ \t\r\f\v]+`)
	reLines   = regexp.MustCompile(`\n\s*\n+`)
	reHref    = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	reURL     = regexp.MustCompile(`https?://[^\s"'<>()\[\]]+`)
	reKeyword = regexp.MustCompile(`(?i)\b(code|otp|pin|passcode|password|verification|verify|confirm(ation)?|one[- ]time|security|login|sign[- ]?in|2fa|kod|token)\b`)
	// A code: 4–8 digits, 3+3 digits split by a space or dash, or 6–8
	// capitals and digits with at least one of each.
	reCode       = regexp.MustCompile(`\b(\d{3}[- ]\d{3}|\d{4,8}|[A-Z0-9]{6,8})\b`)
	reLinkWord   = regexp.MustCompile(`(?i)verif|confirm|activat|validat|token|magic|signup|sign-up|register|auth|login|reset|invite|code=`)
	reLinkStrong = regexp.MustCompile(`(?i)verif|confirm|activat|validat|token|magic`)
	reYear       = regexp.MustCompile(`^(19|20)\d\d$`)
)

// htmlText turns HTML into plain text.
func htmlText(s string) string {
	s = reDrop.ReplaceAllString(s, "")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = reSpace.ReplaceAllString(s, " ")
	s = reLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// intro is the first 120 characters of a text, on one line.
func intro(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

func pathEscape(s string) string { return url.PathEscape(s) }

// Body is the plain text of a message: its text part, else its HTML as
// text, else its intro.
func (m Message) Body() string {
	switch {
	case strings.TrimSpace(m.Text) != "":
		return m.Text
	case m.HTML != "":
		return htmlText(m.HTML)
	}
	return m.Intro
}

// Found is what a message offers for verification.
type Found struct {
	Code  string   `json:"code,omitempty"`
	Link  string   `json:"link,omitempty"`
	Links []string `json:"links,omitempty"`
}

// Extract finds a one-time code and verification links in a message.
func Extract(m Message) Found {
	f := Found{Code: Code(m.Subject + "\n" + m.Body())}
	f.Links = Links(m.HTML + "\n" + m.Text)
	if len(f.Links) > 0 {
		f.Link = f.Links[0]
	}
	return f
}

// Code finds the most likely one-time code in a text: the candidate
// nearest a word such as "code" or "verification"; without such a word, a
// lone 6-digit number. Years, parts of phone numbers, dates and prices are
// skipped.
func Code(text string) string {
	type cand struct {
		code      string
		dist, pos int
	}
	keys := reKeyword.FindAllStringIndex(text, -1)
	var cands []cand
	for _, loc := range reCode.FindAllStringIndex(text, -1) {
		s, e := loc[0], loc[1]
		code := text[s:e]
		if !strings.ContainsAny(code, "0123456789") {
			continue // a capitalized word
		}
		if isLetters(code) || partOfNumber(text, s, e) {
			continue
		}
		if !isDigits(strings.NewReplacer("-", "", " ", "").Replace(code)) && !strings.ContainsAny(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			continue
		}
		dist := 1 << 30
		for _, k := range keys {
			d := s - k[1] // keyword before the code
			if k[0] >= e {
				d = (k[0] - e) * 2 // after it counts double
			}
			if d >= 0 && d < dist {
				dist = d
			}
		}
		if reYear.MatchString(code) && dist > 12 {
			continue
		}
		cands = append(cands, cand{code, dist, s})
	}
	near := cands[:0:0]
	for _, c := range cands {
		if c.dist <= 80 {
			near = append(near, c)
		}
	}
	if len(near) > 0 {
		sort.SliceStable(near, func(i, j int) bool { return near[i].dist < near[j].dist })
		return strings.NewReplacer("-", "", " ", "").Replace(near[0].code)
	}
	var six []string
	for _, c := range cands {
		if d := strings.NewReplacer("-", "", " ", "").Replace(c.code); len(d) == 6 && isDigits(d) {
			six = append(six, d)
		}
	}
	if len(six) == 1 {
		return six[0]
	}
	return ""
}

// partOfNumber reports whether text[s:e] sits inside a longer number: a
// phone, a date, an amount, a time.
func partOfNumber(text string, s, e int) bool {
	if s > 0 {
		c := text[s-1]
		if strings.IndexByte("0123456789+-./:,$€£#", c) >= 0 {
			return true
		}
		if s > 1 && c == ' ' && isDigit(text[s-2]) {
			return true
		}
	}
	if e < len(text) {
		c := text[e]
		if e+1 < len(text) && strings.IndexByte("-./:,", c) >= 0 && isDigit(text[e+1]) {
			return true
		}
		if strings.IndexByte("0123456789%", c) >= 0 {
			return true
		}
		if e+1 < len(text) && c == ' ' && isDigit(text[e+1]) {
			return true
		}
	}
	return false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return s != ""
}

func isLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			return false
		}
	}
	return true
}

// Links returns the verification-looking links of a message body (HTML or
// text), in order, without duplicates.
func Links(body string) []string {
	var all []string
	for _, m := range reHref.FindAllStringSubmatch(body, -1) {
		all = append(all, html.UnescapeString(m[1]))
	}
	for _, u := range reURL.FindAllString(body, -1) {
		all = append(all, html.UnescapeString(strings.TrimRight(u, ".,;:!?")))
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range all {
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			continue
		}
		if seen[u] || !reLinkWord.MatchString(u) {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	// verify/confirm links before mere login or sign-up ones
	sort.SliceStable(out, func(i, j int) bool { return reLinkStrong.MatchString(out[i]) && !reLinkStrong.MatchString(out[j]) })
	return out
}

// WaitOptions shape Wait.
type WaitOptions struct {
	Timeout  time.Duration // default 2 minutes
	Interval time.Duration // default 5 seconds
	From     string        // only senders containing this (any case)
	Subject  string        // only subjects containing this (any case)
	// Fresh skips the messages already in the box when Wait starts;
	// otherwise those count too, so a code that came early is not missed.
	Fresh bool
}

// Hit is the message Wait found and what it offers.
type Hit struct {
	Message Message
	Found
}

// ErrTimeout is returned when no matching message came in time.
var ErrTimeout = errors.New("no verification mail in time")

// Wait polls the box until a message passes the filters and carries a code
// or a verification link, and returns the newest such message.
func Wait(ctx context.Context, p Provider, b Box, o WaitOptions) (Hit, error) {
	if o.Timeout <= 0 {
		o.Timeout = 2 * time.Minute
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	seen := map[string]bool{} // messages read already, or skipped
	first := true
	failures, lastErr := 0, error(nil)
	for {
		msgs, err := p.List(ctx, b)
		switch {
		case err == nil:
			failures = 0
		case ctx.Err() != nil:
		case first:
			return Hit{}, err // a bad box or secret: no use waiting
		default:
			lastErr = err // a blip: try again next round
			if failures++; failures >= 5 {
				return Hit{}, err
			}
		}
		sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Date.After(msgs[j].Date) })
		for _, m := range msgs {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			if m.System || (first && o.Fresh) || !matches(m, o) {
				continue
			}
			full, err := p.Read(ctx, b, m.ID)
			if err != nil {
				if ctx.Err() != nil {
					break
				}
				delete(seen, m.ID) // try again next round
				continue
			}
			if full.Date.IsZero() {
				full.Date = m.Date
			}
			if f := Extract(full); f.Code != "" || f.Link != "" {
				return Hit{full, f}, nil
			}
		}
		first = false
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if lastErr != nil {
					return Hit{}, fmt.Errorf("%w (last poll: %v)", ErrTimeout, lastErr)
				}
				return Hit{}, ErrTimeout
			}
			return Hit{}, ctx.Err()
		case <-time.After(o.Interval):
		}
	}
}

func matches(m Message, o WaitOptions) bool {
	return (o.From == "" || strings.Contains(strings.ToLower(m.From), strings.ToLower(o.From))) &&
		(o.Subject == "" || strings.Contains(strings.ToLower(m.Subject), strings.ToLower(o.Subject)))
}
