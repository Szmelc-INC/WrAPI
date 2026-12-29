// Package twonr is a client for a user's own 2nr account (Android "2nr
// premium", iOS "2no"): their private second numbers, texts and calls.
//
// There is no public API. The protocol was read from the Android app
// 2.1.18 (July 2025) and this package has never been run against the live
// service, so decoding is lenient and everything not certain is marked
// "unconfirmed".
//
// Every call is a POST of {"id": N, "query": {…}}. N is not fixed: GET
// /config maps each id to a service and an action. The session is a token
// that the login answers in Set-Cookie.
//
// It is separate from package sms on purpose: those numbers are public,
// these are private and must not show up in its listings or MCP tools.
package twonr

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBase is the service's API.
const DefaultBase = "https://api.2nr.xyz"

// protocol is the version the app of that protocol sends in its cookie.
const protocol = "52"

// ErrLogin is returned when there is no session, or it is no longer valid.
var ErrLogin = errors.New("not logged in to 2nr (run: wrapi 2nr login)")

// Client talks to the service as one account.
type Client struct {
	Base   string // default DefaultBase
	Token  string
	HTTP   *http.Client
	config map[string]action
}

type action struct {
	Service string `json:"service"`
	Action  string `json:"action"`
}

// Number is one of the account's numbers. The service also sends a
// password with each (probably for its SIP line); it is left out so that
// no output can carry it.
type Number struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Name   string `json:"name,omitempty"`
	From   string `json:"reserved_from,omitempty"`
	Until  string `json:"reserved_until,omitempty"`
}

// Message is one SMS. Phone is the other side.
type Message struct {
	ID       string `json:"id"`
	NumberID string `json:"number_id,omitempty"`
	Phone    string `json:"phone"`
	Outgoing bool   `json:"outgoing"`
	Text     string `json:"text"`
	Date     string `json:"date,omitempty"`
}

// Call is one entry of the call log. Seconds is the time talked.
type Call struct {
	NumberID string `json:"number_id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Outgoing bool   `json:"outgoing"`
	Result   string `json:"result"` // ANSWERED, NO ANSWER, BUSY, …
	Seconds  int    `json:"seconds"`
	Date     string `json:"date,omitempty"`
}

// NewDevice makes the device id that logins carry: 16 hex digits, like the
// Android id the app sends. Make it once per installation and keep it.
func NewDevice() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// CheckBase refuses a base URL that would send the login in the clear.
func CheckBase(base string) error {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad 2nr address %q", base)
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("2nr address %q must be https", base)
}

// Login opens a session with an e-mail address and password and keeps its
// token in c. Accounts made with "sign in with Google" have no password.
func (c *Client) Login(ctx context.Context, email, password, device string) error {
	resp, err := c.call(ctx, "auth/login", action{"auth", "login"}, map[string]any{
		"email": email, "imei": device, "password": password, "language": "pl",
	}, nil)
	if err != nil {
		return err
	}
	for _, k := range resp.Cookies() {
		if k.Name == "token" && k.Value != "" {
			c.Token = k.Value
			return nil
		}
	}
	return errors.New("2nr accepted the login but sent no session token")
}

// Logout ends the session on the service.
func (c *Client) Logout(ctx context.Context) error {
	_, err := c.do(ctx, "auth/logout", action{"auth", "logout"}, nil, nil)
	return err
}

// Status is the account's identity check, in the service's own word.
func (c *Client) Status(ctx context.Context) (string, error) {
	var out struct {
		Identity text `json:"identity_status"`
	}
	_, err := c.do(ctx, "user/getUserStatus", action{"user", "getUserStatus"}, nil, &out)
	return string(out.Identity), err
}

// Numbers lists the account's numbers.
func (c *Client) Numbers(ctx context.Context) ([]Number, error) {
	var out []struct {
		NumberID  text `json:"number_id"`
		ID        text `json:"id"`
		Number    text `json:"number"`
		NumberVal text `json:"number_val"`
		Name      text `json:"name"`
		From      text `json:"reservation_from"`
		To        text `json:"reservation_to"`
	}
	if _, err := c.do(ctx, "numbers/getUserNumbers", action{"number", "getUserNumbers"}, nil, &out); err != nil {
		return nil, err
	}
	ns := []Number{}
	for _, n := range out {
		ns = append(ns, Number{first(n.NumberID, n.ID), first(n.Number, n.NumberVal), string(n.Name), string(n.From), string(n.To)})
	}
	return ns, nil
}

// Find picks one of ns by its id or its digits, with or without the
// country code.
func Find(ns []Number, want string) (Number, error) {
	for _, n := range ns {
		if n.ID == want {
			return n, nil
		}
	}
	if d := national(want); len(d) >= 9 {
		for _, n := range ns {
			if national(n.Number) == d {
				return n, nil
			}
		}
	}
	return Number{}, fmt.Errorf("no number %q on this account (see wrapi 2nr numbers)", want)
}

// Inbox lists the messages of all numbers, in the service's order. The
// list seems to hold one entry per conversation (unconfirmed); Thread has
// a whole one.
func (c *Client) Inbox(ctx context.Context) ([]Message, error) {
	var out struct {
		Result []struct {
			message
			Phone text `json:"phone"`
		} `json:"result"`
	}
	if _, err := c.do(ctx, "sms/get", action{"sms", "get"}, nil, &out); err != nil {
		return nil, err
	}
	ms := []Message{}
	for _, m := range out.Result {
		ms = append(ms, m.as(m.Phone))
	}
	return ms, nil
}

// Thread lists the messages between one of the account's numbers and
// phone, written as Inbox shows it.
func (c *Client) Thread(ctx context.Context, numberID, phone string) ([]Message, error) {
	id, err := strconv.Atoi(numberID)
	if err != nil {
		return nil, fmt.Errorf("bad number id %q", numberID)
	}
	var out struct {
		Messages []struct {
			message
			Phone text `json:"dest_number"`
		} `json:"messages"`
	}
	// Same path as Inbox: only the action differs.
	if _, err := c.do(ctx, "sms/get", action{"sms", "getMessagesForNumber"}, map[string]any{"number_id": id, "phone": phone}, &out); err != nil {
		return nil, err
	}
	ms := []Message{}
	for _, m := range out.Messages {
		ms = append(ms, m.as(m.Phone))
	}
	return ms, nil
}

// Recipient is a Polish phone number as Send wants it: nine digits. The
// service texts Polish numbers only.
func Recipient(s string) (string, error) {
	for _, r := range s {
		if !strings.ContainsRune("0123456789+ -", r) {
			return "", fmt.Errorf("%q is not a phone number", s)
		}
	}
	if d := national(s); len(d) == 9 {
		return d, nil
	}
	return "", fmt.Errorf("%q is not a Polish number (9 digits, +48 optional)", s)
}

// Send texts a real person, once: it is never retried, because after a
// timeout nobody knows whether the first one went out. That the service
// wants nine digits without +48 is unconfirmed.
func (c *Client) Send(ctx context.Context, numberID, to, body string) error {
	id, err := strconv.Atoi(numberID)
	if err != nil {
		return fmt.Errorf("bad number id %q", numberID)
	}
	if to, err = Recipient(to); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("empty message")
	}
	_, err = c.do(ctx, "sms/send", action{"sms", "send"}, map[string]any{"message": body, "number_id": id, "number_to": to}, nil)
	return err
}

// Calls is the call log of one number.
func (c *Client) Calls(ctx context.Context, numberID string) ([]Call, error) {
	id, err := strconv.Atoi(numberID)
	if err != nil {
		return nil, fmt.Errorf("bad number id %q", numberID)
	}
	var out struct {
		History []struct {
			Seconds   text `json:"bill_sec"`
			Date      text `json:"call_date"`
			Direction text `json:"call_direction"`
			To        text `json:"destination_number"`
			From      text `json:"source_number"`
			Result    text `json:"disposition"`
		} `json:"history"`
	}
	if _, err := c.do(ctx, "call/getHistory", action{"call", "getHistory"}, map[string]any{"number_id": id}, &out); err != nil {
		return nil, err
	}
	cs := []Call{}
	for _, h := range out.History {
		sec, _ := strconv.Atoi(string(h.Seconds))
		// The app takes 2 for incoming and all else for outgoing.
		cs = append(cs, Call{numberID, string(h.From), string(h.To), h.Direction != "2", string(h.Result), sec, string(h.Date)})
	}
	return cs, nil
}

// message is what both lists of messages share.
type message struct {
	ID       text `json:"id"`
	NumberID text `json:"number_id"`
	Outgoing text `json:"outgoing"`
	Body     text `json:"body"`
	Created  text `json:"created_at"`
}

func (m message) as(phone text) Message {
	out := m.Outgoing == "true" || m.Outgoing == "1"
	return Message{string(m.ID), string(m.NumberID), string(phone), out, string(m.Body), string(m.Created)}
}

// text takes any JSON scalar: the types of ids and flags are not certain.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	switch {
	case string(b) == "null":
	case b[0] == '"':
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	case b[0] == '{' || b[0] == '[':
		return fmt.Errorf("a plain value expected, not %c", b[0])
	default:
		s = string(b)
	}
	*t = text(s)
	return nil
}

func first(ts ...text) string {
	for _, t := range ts {
		if t != "" {
			return string(t)
		}
	}
	return ""
}

// national is the digits of a number without Poland's country code.
func national(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	d := strings.TrimPrefix(b.String(), "00")
	if len(d) == 11 {
		d = strings.TrimPrefix(d, "48")
	}
	return d
}

// do is call for everything that needs a session.
func (c *Client) do(ctx context.Context, path string, a action, query map[string]any, out any) (*http.Response, error) {
	if c.Token == "" {
		return nil, ErrLogin
	}
	return c.call(ctx, path, a, query, out)
}

func (c *Client) call(ctx context.Context, path string, a action, query map[string]any, out any) (*http.Response, error) {
	id, err := c.id(ctx, a)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"id": id}
	if query != nil {
		body["query"] = query
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodPost, path, data, out)
}

// id looks up the id of an action in the service's config, read once.
func (c *Client) id(ctx context.Context, a action) (int, error) {
	if c.config == nil {
		var m map[string]action
		if _, err := c.request(ctx, http.MethodGet, "config", nil, &m); err != nil {
			return 0, err
		}
		c.config = m
	}
	for k, v := range c.config {
		if v == a {
			return strconv.Atoi(k)
		}
	}
	return 0, fmt.Errorf("2nr no longer offers %s/%s: its protocol has changed", a.Service, a.Action)
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, out any) (*http.Response, error) {
	base := c.Base
	if base == "" {
		base = DefaultBase
	}
	if err := CheckBase(base); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+"/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "wrapi")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		if c.Token != "" {
			req.Header.Set("Cookie", "token="+c.Token+"; x-app-version="+protocol)
		}
	}
	h := http.Client{Timeout: 30 * time.Second}
	if c.HTTP != nil {
		h = *c.HTTP
	}
	// A redirect could carry the token or the password elsewhere.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := h.Do(req)
	if err != nil {
		return nil, fmt.Errorf("2nr %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("2nr %s: %w", path, err)
	}
	if err := failure(path, resp.StatusCode, data); err != nil {
		return nil, err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, fmt.Errorf("2nr %s: unexpected answer: %w", path, err)
		}
	}
	return resp, nil
}

// failure reads the error in an answer: {code, error, reason} with a
// status, success:false with 200, or a page that is not the API's at all.
func failure(path string, status int, data []byte) error {
	var e struct {
		Success *bool `json:"success"`
		Error   text  `json:"error"`
		Reason  text  `json:"reason"`
	}
	isJSON := json.Valid(data)
	json.Unmarshal(data, &e)
	why := string(e.Error)
	if e.Reason != "" {
		why = strings.TrimPrefix(why+": "+string(e.Reason), ": ")
	}
	switch {
	case status == http.StatusUnauthorized && path != "auth/login":
		return ErrLogin
	case status != http.StatusOK && !isJSON:
		return fmt.Errorf("2nr %s: HTTP %d without an API answer (its firewall may refuse this client or network)", path, status)
	case status != http.StatusOK && why == "":
		return fmt.Errorf("2nr %s: HTTP %d", path, status)
	case status != http.StatusOK:
		return fmt.Errorf("2nr %s: HTTP %d: %s", path, status, why)
	case e.Success != nil && !*e.Success:
		if why == "" {
			why = "no reason given"
		}
		return fmt.Errorf("2nr %s: refused: %s", path, why)
	}
	return nil
}
