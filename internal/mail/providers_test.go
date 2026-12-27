package mail

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// roundTrip runs New, List and Read and checks the one message.
func roundTrip(t *testing.T, p Provider, wantProvider, wantSubject, wantCode string) {
	t.Helper()
	ctx := context.Background()
	b, err := p.New(ctx)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if b.Provider != wantProvider || !strings.Contains(b.Address, "@") {
		t.Fatalf("box = %+v", b.Public())
	}
	msgs, err := p.List(ctx, b)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("List = %v, %v", msgs, err)
	}
	if msgs[0].Subject != wantSubject {
		t.Fatalf("subject = %q", msgs[0].Subject)
	}
	m, err := p.Read(ctx, b, msgs[0].ID)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got := Extract(m).Code; got != wantCode {
		t.Fatalf("code = %q, want %q (body %q)", got, wantCode, m.Body())
	}
}

func TestMailTM(t *testing.T) {
	var password, token = "", "tok-123"
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/domains":
			reply(w, map[string]any{"hydra:member": []any{map[string]any{"domain": "example.test", "isActive": true}}})
		case r.URL.Path == "/accounts" && r.Method == "POST":
			var a map[string]string
			json.NewDecoder(r.Body).Decode(&a)
			if !strings.HasSuffix(a["address"], "@example.test") || len(a["password"]) < 8 {
				http.Error(w, "bad", 422)
				return
			}
			password = a["password"]
			w.WriteHeader(201)
			reply(w, map[string]string{"id": "acc1", "address": a["address"]})
		case r.URL.Path == "/token":
			var a map[string]string
			json.NewDecoder(r.Body).Decode(&a)
			if a["password"] != password {
				http.Error(w, "no", 401)
				return
			}
			reply(w, map[string]string{"token": token, "id": "acc1"})
		case r.Header.Get("Authorization") != "Bearer "+token:
			http.Error(w, "unauthorized", 401)
		case r.URL.Path == "/messages":
			reply(w, []any{map[string]any{"id": "m1", "from": map[string]string{"address": "no-reply@site.test", "name": "Site"}, "subject": "Confirm", "intro": "Your code", "createdAt": "2026-12-27T01:00:00+00:00"}})
		case r.URL.Path == "/messages/m1":
			reply(w, map[string]any{"id": "m1", "from": map[string]string{"address": "no-reply@site.test"}, "subject": "Confirm", "text": "Your verification code is 482913.", "html": []string{"<p>Your verification code is <b>482913</b>.</p>"}})
		default:
			http.NotFound(w, r)
		}
	})
	roundTrip(t, &MailTM{Base: s.URL}, "mailtm", "Confirm", "482913")

	// An expired token: the next call logs in again.
	m := &MailTM{Base: s.URL}
	b, err := m.New(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b.Secrets["token"] = "stale"
	if _, err := m.List(context.Background(), b); err != nil {
		t.Fatalf("relogin: %v", err)
	}
}

func TestMailTMNoDomains(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) { reply(w, []any{}) })
	if _, err := (&MailTM{Base: s.URL}).New(context.Background()); err == nil || !strings.Contains(err.Error(), "no domains") {
		t.Fatalf("err = %v", err)
	}
}

func TestGuerrilla(t *testing.T) {
	const sid = "sid-secret-42"
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("f") != "get_email_address" && q.Get("sid_token") != sid {
			http.Error(w, "no session", 403)
			return
		}
		switch q.Get("f") {
		case "get_email_address":
			reply(w, map[string]any{"email_addr": "abc@sharklasers.com", "sid_token": sid})
		case "get_email_list":
			reply(w, map[string]any{"list": []any{map[string]any{"mail_id": 7, "mail_from": "bot@site.test", "mail_subject": "Your login code", "mail_timestamp": "1798336772", "mail_body": "should be dropped"}}})
		case "fetch_email":
			if q.Get("email_id") != "7" {
				reply(w, false)
				return
			}
			reply(w, map[string]any{"mail_id": "7", "mail_from": "bot@site.test", "mail_subject": "Your login code", "content_type": "text/html", "mail_body": "<div>Use <strong>ABC123</strong> as your one-time code. Call +48 600 123 456.</div>"})
		}
	})
	g := &Guerrilla{Base: s.URL}
	roundTrip(t, g, "guerrillamail", "Your login code", "ABC123")
	msgs, _ := g.List(context.Background(), Box{Secrets: map[string]string{"sid_token": sid}})
	if msgs[0].HTML != "" || msgs[0].Text != "" {
		t.Fatalf("List kept bodies: %+v", msgs[0])
	}
}

// Errors must not carry the session token that guerrillamail puts in the
// query string.
func TestErrorsHideQuery(t *testing.T) {
	const sid = "sid-secret-42"
	s := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom "+r.URL.RawQuery, 500) })
	g := &Guerrilla{Base: s.URL}
	b := Box{Secrets: map[string]string{"sid_token": sid}}
	if _, err := g.List(context.Background(), b); err == nil || strings.Contains(err.Error(), sid) {
		t.Fatalf("err = %v", err)
	}
	s.Close() // now the transport fails
	if _, err := g.List(context.Background(), b); err == nil || strings.Contains(err.Error(), sid) {
		t.Fatalf("err = %v", err)
	}
}

func TestTempMailIO(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/email/new" && r.Method == "POST":
			reply(w, map[string]string{"email": "zz@olipii.com", "token": "t"})
		case r.URL.Path == "/email/zz@olipii.com/messages":
			reply(w, []any{map[string]any{"id": "x1", "from": "a@b.test", "subject": "Verify your account", "body_text": "Click https://site.test/verify?token=abc to confirm. Code: 7731", "created_at": "2026-12-27T01:02:03.000Z"}})
		default:
			http.NotFound(w, r)
		}
	})
	roundTrip(t, &TempMailIO{Base: s.URL}, "tempmailio", "Verify your account", "7731")
	m, _ := (&TempMailIO{Base: s.URL}).Read(context.Background(), Box{Address: "zz@olipii.com"}, "x1")
	if f := Extract(m); f.Link != "https://site.test/verify?token=abc" {
		t.Fatalf("link = %q", f.Link)
	}
}

func TestOneSecMail(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("action") {
		case "genRandomMailbox":
			reply(w, []string{"qq@1secmail.com"})
		case "getMessages":
			if q.Get("login") != "qq" || q.Get("domain") != "1secmail.com" {
				reply(w, []any{})
				return
			}
			reply(w, []any{map[string]any{"id": 639, "from": "x@y.test", "subject": "Code", "date": "2026-12-27 01:00:00"}})
		case "readMessage":
			reply(w, map[string]any{"id": 639, "from": "x@y.test", "subject": "Code", "textBody": "Your PIN: 9051"})
		}
	})
	roundTrip(t, &OneSecMail{Base: s.URL}, "1secmail", "Code", "9051")
}

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range Providers() {
		if p.Name() == "" || seen[p.Name()] || p.About() == "" {
			t.Fatalf("bad provider %q", p.Name())
		}
		seen[p.Name()] = true
		if got, err := Get(p.Name()); err != nil || got.Name() != p.Name() {
			t.Fatalf("Get(%q) = %v", p.Name(), err)
		}
	}
	if _, err := Get("nope"); err == nil {
		t.Fatal("Get(nope) worked")
	}
}
