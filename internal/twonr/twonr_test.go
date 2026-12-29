package twonr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The ids are arbitrary on purpose: the client must take them from here.
const config = `{"901":{"service":"auth","action":"login"},"17":{"service":"number","action":"getUserNumbers"},
"33":{"service":"sms","action":"get"},"34":{"service":"sms","action":"getMessagesForNumber"},
"5":{"service":"sms","action":"send"},"6":{"service":"call","action":"getHistory"},
"7":{"service":"user","action":"getUserStatus"},"8":{"service":"auth","action":"logout"}}`

type seen struct{ path, body, cookie string }

// fake answers every call but config with status and body, and records it.
func fake(t *testing.T, status int, answer string) (*Client, *[]seen) {
	t.Helper()
	var calls []seen
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/config" {
			io.WriteString(w, config)
			return
		}
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, seen{r.Method + " " + r.URL.Path, string(b), r.Header.Get("Cookie")})
		if r.URL.Path == "/auth/login" {
			w.Header().Set("Set-Cookie", "token=abc.def; Path=/; HttpOnly")
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return &Client{Base: s.URL, Token: "T"}, &calls
}

func want(t *testing.T, calls []seen, path, body, cookie string) {
	t.Helper()
	if len(calls) != 1 || calls[0] != (seen{path, body, cookie}) {
		t.Fatalf("got %+v, want one %s %s %q", calls, path, body, cookie)
	}
}

const cookie = "token=T; x-app-version=52"

func TestLogin(t *testing.T) {
	c, calls := fake(t, 200, `{"success":true}`)
	c.Token = ""
	if err := c.Login(context.Background(), "a@b.c", "pw", "00ff"); err != nil || c.Token != "abc.def" {
		t.Fatalf("token %q, %v", c.Token, err)
	}
	want(t, *calls, "POST /auth/login", `{"id":901,"query":{"email":"a@b.c","imei":"00ff","language":"pl","password":"pw"}}`, "")
}

func TestNumbers(t *testing.T) {
	c, calls := fake(t, 200, `[{"number_id":12,"number":"48500600700","name":null,"password":"sip-secret","reservation_to":"2027-01-02"},{"id":"13","number_val":"500600701"}]`)
	ns, err := c.Numbers(context.Background())
	if err != nil || len(ns) != 2 || ns[0].ID != "12" || ns[0].Until != "2027-01-02" || ns[1] != (Number{ID: "13", Number: "500600701"}) {
		t.Fatalf("%+v, %v", ns, err)
	}
	if b, _ := json.Marshal(ns); strings.Contains(string(b), "secret") {
		t.Fatalf("the line's password leaks: %s", b)
	}
	want(t, *calls, "POST /numbers/getUserNumbers", `{"id":17}`, cookie)
	for _, s := range []string{"12", "+48 500 600 700", "500-600-700"} {
		if n, err := Find(ns, s); err != nil || n.ID != "12" {
			t.Errorf("Find(%q) = %+v, %v", s, n, err)
		}
	}
	if _, err := Find(ns, "700"); err == nil {
		t.Error("Find took a fragment")
	}
}

func TestMessages(t *testing.T) {
	c, calls := fake(t, 200, `{"success":true,"result":[{"id":"m1","body":"hi","phone":"111222333","number_id":12,"number":{"name":"x"},"outgoing":false,"created_at":"d"}]}`)
	ms, err := c.Inbox(context.Background())
	if err != nil || len(ms) != 1 || ms[0] != (Message{"m1", "12", "111222333", false, "hi", "d"}) {
		t.Fatalf("%+v, %v", ms, err)
	}
	want(t, *calls, "POST /sms/get", `{"id":33}`, cookie)

	c, calls = fake(t, 200, `{"success":true,"messages":[{"id":7,"body":"yo","dest_number":"111222333","number":"500600700","outgoing":1}]}`)
	ms, err = c.Thread(context.Background(), "12", "111222333")
	if err != nil || len(ms) != 1 || !ms[0].Outgoing || ms[0].Phone != "111222333" || ms[0].ID != "7" {
		t.Fatalf("%+v, %v", ms, err)
	}
	want(t, *calls, "POST /sms/get", `{"id":34,"query":{"number_id":12,"phone":"111222333"}}`, cookie)
}

func TestCalls(t *testing.T) {
	c, calls := fake(t, 200, `{"success":true,"history":[{"call_direction":2,"bill_sec":61,"source_number":"1","destination_number":"2","disposition":"ANSWERED"},{"call_direction":1,"disposition":"BUSY"}]}`)
	cs, err := c.Calls(context.Background(), "12")
	if err != nil || len(cs) != 2 || cs[0].Outgoing || cs[0].Seconds != 61 || !cs[1].Outgoing {
		t.Fatalf("%+v, %v", cs, err)
	}
	want(t, *calls, "POST /call/getHistory", `{"id":6,"query":{"number_id":12}}`, cookie)
}

func TestSend(t *testing.T) {
	c, calls := fake(t, 200, `{}`)
	if err := c.Send(context.Background(), "12", "+48 111 222 333", "cześć"); err != nil {
		t.Fatal(err)
	}
	want(t, *calls, "POST /sms/send", `{"id":5,"query":{"message":"cześć","number_id":12,"number_to":"111222333"}}`, cookie)

	c, calls = fake(t, 503, `busy`)
	if err := c.Send(context.Background(), "12", "111222333", "x"); err == nil || len(*calls) != 1 {
		t.Fatalf("a failed text must not be tried again: %d calls, %v", len(*calls), err)
	}
	for _, to := range []string{"112", "+1 901 699 0174", "abc111222333"} {
		if err := c.Send(context.Background(), "12", to, "x"); err == nil {
			t.Errorf("sent to %q", to)
		}
	}
	if len(*calls) != 1 {
		t.Error("a bad recipient reached the service")
	}
}

func TestFailures(t *testing.T) {
	for _, k := range []struct {
		status       int
		answer, want string
	}{
		{403, "<html>no</html>", "without an API answer"},
		{400, `{"code":3,"error":"BAD","reason":"why"}`, "HTTP 400: BAD: why"},
		{200, `{"success":false,"error":"NOPE"}`, "refused: NOPE"},
		{401, `{}`, "not logged in"},
		{302, ``, "HTTP 302"},
	} {
		c, _ := fake(t, k.status, k.answer)
		if _, err := c.Inbox(context.Background()); err == nil || !strings.Contains(err.Error(), k.want) {
			t.Errorf("%d %s: %v", k.status, k.answer, err)
		}
	}
	c, calls := fake(t, 200, `[]`)
	c.Token = ""
	if _, err := c.Numbers(context.Background()); err != ErrLogin || len(*calls) != 0 {
		t.Errorf("without a token: %v", err)
	}
}

func TestBaseAndStore(t *testing.T) {
	for base, ok := range map[string]bool{DefaultBase: true, "http://127.0.0.1:1": true, "http://api.2nr.xyz": false, "x": false} {
		if (CheckBase(base) == nil) != ok {
			t.Errorf("CheckBase(%q)", base)
		}
	}
	p := filepath.Join(t.TempDir(), "d", "2nr.json")
	if s, err := Load(p); err != nil || s != (Session{}) {
		t.Fatal(s, err)
	}
	in := Session{Email: "a@b.c", Token: "T", Device: NewDevice()}
	if err := in.Save(p); err != nil {
		t.Fatal(err)
	}
	if out, err := Load(p); err != nil || out != in || len(in.Device) != 16 {
		t.Fatal(out, err)
	}
	if st, _ := os.Stat(p); os.PathSeparator == '/' && st.Mode().Perm() != 0o600 {
		t.Error(st.Mode())
	}
}
