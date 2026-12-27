package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// MailTM is mail.tm (api.mail.tm), a REST API with accounts and bearer
// tokens. Mail.gw runs the same software: MailTM{Base: "https://api.mail.gw"}.
type MailTM struct {
	Base   string // default https://api.mail.tm
	Client *http.Client
}

func (m *MailTM) Name() string  { return "mailtm" }
func (m *MailTM) About() string { return "mail.tm: REST API, account + bearer token; receive only" }

func (m *MailTM) base() string {
	if m.Base != "" {
		return strings.TrimRight(m.Base, "/")
	}
	return "https://api.mail.tm"
}

// hydra is a mail.tm collection: a JSON-LD object with hydra:member, or a
// bare array when the server answers plain JSON.
type hydra[T any] struct {
	Member []T
}

func (h *hydra[T]) UnmarshalJSON(data []byte) error {
	if s := strings.TrimSpace(string(data)); strings.HasPrefix(s, "[") {
		return json.Unmarshal(data, &h.Member)
	}
	var obj struct {
		Member []T `json:"hydra:member"`
	}
	err := json.Unmarshal(data, &obj)
	h.Member = obj.Member
	return err
}

func (m *MailTM) New(ctx context.Context) (Box, error) {
	var doms hydra[struct {
		Domain   string `json:"domain"`
		IsActive bool   `json:"isActive"`
	}]
	if err := call(ctx, m.Client, "GET", m.base()+"/domains", nil, nil, &doms); err != nil {
		return Box{}, err
	}
	domain := ""
	for _, d := range doms.Member {
		if d.IsActive || domain == "" {
			domain = d.Domain
			if d.IsActive {
				break
			}
		}
	}
	if domain == "" {
		return Box{}, errors.New("mail.tm offers no domains right now")
	}
	address := randomName(10) + "@" + domain
	password := randomName(16)
	acct := map[string]string{"address": address, "password": password}
	if err := call(ctx, m.Client, "POST", m.base()+"/accounts", acct, nil, nil); err != nil {
		return Box{}, err
	}
	b := Box{Provider: m.Name(), Address: address, Created: time.Now().UTC(), Secrets: map[string]string{"password": password}}
	if err := m.login(ctx, &b); err != nil {
		return Box{}, err
	}
	return b, nil
}

func (m *MailTM) login(ctx context.Context, b *Box) error {
	var tok struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	cred := map[string]string{"address": b.Address, "password": b.Secrets["password"]}
	if err := call(ctx, m.Client, "POST", m.base()+"/token", cred, nil, &tok); err != nil {
		return err
	}
	if tok.Token == "" {
		return errors.New("mail.tm gave no token")
	}
	b.Secrets["token"] = tok.Token
	return nil
}

// get calls the API with the box's token, logging in again once when the
// token has expired.
func (m *MailTM) get(ctx context.Context, b Box, path string, out any) error {
	if b.Secrets == nil {
		b.Secrets = map[string]string{}
	}
	h := func() http.Header { return http.Header{"Authorization": {"Bearer " + b.Secrets["token"]}} }
	err := call(ctx, m.Client, "GET", m.base()+path, nil, h(), out)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusUnauthorized && b.Secrets["password"] != "" {
		if err := m.login(ctx, &b); err != nil {
			return err
		}
		err = call(ctx, m.Client, "GET", m.base()+path, nil, h(), out)
	}
	return err
}

type mailtmMsg struct {
	ID   string `json:"id"`
	From struct {
		Address string `json:"address"`
		Name    string `json:"name"`
	} `json:"from"`
	Subject   string   `json:"subject"`
	Intro     string   `json:"intro"`
	CreatedAt string   `json:"createdAt"`
	Text      string   `json:"text"`
	HTML      []string `json:"html"`
}

func (r mailtmMsg) message() Message {
	from := r.From.Address
	if r.From.Name != "" {
		from = fmt.Sprintf("%s <%s>", r.From.Name, r.From.Address)
	}
	return Message{ID: r.ID, From: from, Subject: r.Subject, Intro: r.Intro, Date: parseTime(r.CreatedAt), Text: r.Text, HTML: strings.Join(r.HTML, "\n")}
}

func (m *MailTM) List(ctx context.Context, b Box) ([]Message, error) {
	var page hydra[mailtmMsg]
	if err := m.get(ctx, b, "/messages", &page); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(page.Member))
	for _, r := range page.Member {
		out = append(out, r.message())
	}
	return out, nil
}

func (m *MailTM) Read(ctx context.Context, b Box, id string) (Message, error) {
	var r mailtmMsg
	if err := m.get(ctx, b, "/messages/"+pathEscape(id), &r); err != nil {
		return Message{}, err
	}
	return r.message(), nil
}

// randomName is n lowercase hex characters.
func randomName(n int) string {
	buf := make([]byte, (n+1)/2)
	rand.Read(buf)
	return hex.EncodeToString(buf)[:n]
}
