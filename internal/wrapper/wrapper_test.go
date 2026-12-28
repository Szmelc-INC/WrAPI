package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"wrapi/internal/engine"
	"wrapi/internal/functions"
)

type fakeHost struct{ env map[string]string }

func (fakeHost) RunPage(_ context.Context, url, wait, js string, arg any) (any, error) {
	return map[string]any{"url": url, "wait": wait, "js": js, "arg": arg}, nil
}
func (fakeHost) Fetch(_ context.Context, method, url string, h map[string]string, b []byte) (int, string, []byte, error) {
	return 200, "text/plain", []byte("browser " + method + " " + url), nil
}
func (f fakeHost) Env(s string) (string, []string) {
	for k, v := range f.env {
		s = strings.ReplaceAll(s, "${"+k+"}", v)
	}
	if strings.Contains(s, "${") {
		return "", []string{"$X"}
	}
	return s, nil
}

func echo(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "uri": r.RequestURI, "body": string(b), "h": r.Header.Get("X-Q"), "auth": r.Header.Get("Authorization")})
	}))
	t.Cleanup(s.Close)
	return s
}

func build(t *testing.T, src Source) *Spec {
	t.Helper()
	b, err := Build(context.Background(), src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b.Spec
}

func call(t *testing.T, s *Spec, action string, args map[string]any) any {
	t.Helper()
	name, a, err := s.Action(action)
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Run(context.Background(), fakeHost{map[string]string{"KEY": "k1"}}, name, args)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Arguments land in values and never change what is around them.
func TestCurlArguments(t *testing.T) {
	srv := echo(t)
	s := build(t, Source{ID: "x", Vars: map[string]string{"q": "black cats", "n": "7"},
		Curl: `curl '` + srv.URL + `/s?q=black%20cats&page={page}' \
  -H 'X-Q: black cats' -H 'Authorization: ${KEY}' -H 'sec-fetch-mode: cors' --compressed --data-raw $'{"q":"black cats","n":7,"in":{"l":["it\'s black cats"]}}'`})
	got := call(t, s, "", map[string]any{"q": `a"b&c=d\r\nX: y ${KEY} {n}`, "n": "8", "page": 2}).(map[string]any)
	if got["uri"] != "/s?q=a%22b%26c%3Dd%5Cr%5CnX%3A%20y%20%24%7BKEY%7D%20%7Bn%7D&page=2" {
		t.Errorf("uri %s", got["uri"])
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(got["body"].(string)), &body); err != nil || body["q"] != `a"b&c=d\r\nX: y ${KEY} {n}` || body["n"] != "8" {
		t.Errorf("body %v %v", got["body"], err)
	}
	if got["auth"] != "k1" || got["method"] != "POST" {
		t.Errorf("auth %v method %v", got["auth"], got["method"])
	}
	if _, ok := s.Actions[Main].HTTP.Headers["sec-fetch-mode"]; ok {
		t.Error("a header of the browser was kept")
	}
	// The defaults are the values of the pasted request.
	if got := call(t, s, "", map[string]any{"page": "1"}).(map[string]any); got["h"] != "black cats" {
		t.Errorf("default %v", got["h"])
	}
}

func TestHeaderInjection(t *testing.T) {
	srv := echo(t)
	s := build(t, Source{ID: "x", Curl: `curl ` + srv.URL + ` -H 'X-Q: {q}'`})
	if got := call(t, s, "", map[string]any{"q": "a\r\nAuthorization: evil"}).(map[string]any); got["auth"] != "" || got["h"] != "a  Authorization: evil" {
		t.Errorf("%v", got)
	}
}

func TestExec(t *testing.T) {
	s := build(t, Source{ID: "x", Cmd: []string{"printf", "[%s]", "{a}", "{b}"}, Args: []string{"b (string): optional"}})
	if got := call(t, s, "", map[string]any{"a": "x; $(id) {b}"}); got != "[x; $(id) {b}]" {
		t.Errorf("argv: %q", got)
	}
	s = build(t, Source{ID: "x", Lang: "sh", Code: `read -r l; echo "{\"env\":\"$ARG_N\",\"in\":$l}"`, Args: []string{"n (integer, required): number"}, Result: "in.n"})
	if got := call(t, s, "", map[string]any{"n": "5"}); got != json.Number("5") {
		t.Errorf("script: %#v", got)
	}
	_, a, _ := s.Action("")
	if _, err := a.Run(context.Background(), fakeHost{}, "x", map[string]any{"n": "five"}); !errors.Is(err, ErrArgs) {
		t.Errorf("wrong type: %v", err)
	}
	if _, err := a.Run(context.Background(), fakeHost{}, "x", map[string]any{"n": 1, "z": 1}); !errors.Is(err, ErrArgs) {
		t.Errorf("unknown argument: %v", err)
	}
	fail := &Action{Exec: &Exec{Argv: []string{"sh", "-c", "echo why >&2; exit 3"}}}
	if _, err := fail.Run(context.Background(), fakeHost{}, "x", nil); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "why") {
		t.Errorf("failure: %v", err)
	}
	// A timeout also ends what the program started.
	slow := &Action{TimeoutS: 1, Exec: &Exec{Argv: []string{"sh", "-c", "sleep 30 & sleep 30"}}}
	start := time.Now()
	if _, err := slow.Run(context.Background(), fakeHost{}, "x", nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: %v after %s", err, time.Since(start))
	}
}

func TestOpenAPI(t *testing.T) {
	srv := echo(t)
	doc := `{"openapi":"3.0.0","info":{"title":"Demo"},"servers":[{"url":"` + srv.URL + `/v1"}],"paths":{
	 "/items/{itemId}":{"parameters":[{"$ref":"#/components/parameters/Id"}],"get":{"operationId":"getItem","parameters":[{"name":"q","in":"query"},{"name":"n","in":"query","schema":{"type":"integer"}}]}},
	 "/items":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/I"}}}}}}},
	 "components":{"parameters":{"Id":{"name":"itemId","in":"path","required":true,"schema":{"type":"string"}}},"schemas":{"I":{"required":["name"],"properties":{"name":{"type":"string"},"count":{"type":"integer"}}}}}}`
	s := build(t, Source{ID: "demo", OpenAPI: json.RawMessage(doc), KeyEnv: "KEY"})
	if want := []string{"getitem", "post-items"}; !reflect.DeepEqual(s.Names(), want) {
		t.Fatalf("actions %v", s.Names())
	}
	got := call(t, s, "getitem", map[string]any{"item_id": "../a b", "n": 3}).(map[string]any)
	if got["uri"] != "/v1/items/..%2Fa%20b?n=3" || got["auth"] != "Bearer k1" {
		t.Errorf("%v", got)
	}
	// What was not given is left out, not sent empty; types stay.
	if got := call(t, s, "post-items", map[string]any{"name": "x"}).(map[string]any); got["body"] != `{"name":"x"}` {
		t.Errorf("body %v", got["body"])
	}
	if got := call(t, s, "post-items", map[string]any{"name": "x", "count": "2"}).(map[string]any); got["body"] != `{"count":2,"name":"x"}` {
		t.Errorf("body %v", got["body"])
	}
}

func TestOpenAIBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"m1"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	s := build(t, Source{ID: "api", URL: srv.URL})
	d, err := s.DriverSpec()
	if err != nil || d.API == nil || d.API.Model != "m1" || d.API.URL != srv.URL+"/v1" || !s.Is(TypeDriver) {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestTypes(t *testing.T) {
	s := build(t, Source{ID: "x", Types: []string{"driver", "cloud", "toy"}, Cmd: []string{"echo", "{prompt}"}})
	d, err := s.DriverSpec()
	if err != nil || d.API.URL != "wrapper:x/main" || d.ID != "x" {
		t.Fatalf("driver %+v %v", d, err)
	}
	if p := s.Provider(); p.ID != "x" || p.Backend != "wrapper" || p.Status != "active" {
		t.Errorf("cloud %+v", p)
	}
	if _, err := Build(context.Background(), Source{ID: "x", Types: []string{"driver"}, Cmd: []string{"date"}}, nil); err == nil {
		t.Error("a driver without a prompt was taken")
	}
	for _, id := range []string{"auto", "pool", "../x", "A", ""} {
		if _, err := Build(context.Background(), Source{ID: id, Lang: "sh", Code: "true"}, nil); err == nil {
			t.Errorf("the id %q was taken", id)
		}
	}
	_, a, _ := s.Action("")
	args, err := a.PromptArgs([]engine.Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}, {Role: "user", Content: "three"}})
	if p := args["prompt"].(string); err != nil || !strings.Contains(p, "User: one") || !strings.Contains(p, "Assistant: two") || !strings.Contains(p, "User: three") {
		t.Errorf("prompt %q %v", p, err)
	}
	a.Args = append(a.Args, Arg{Arg: functions.Arg{Name: "messages", Type: "array"}})
	if args, _ := a.PromptArgs([]engine.Message{{Role: "user", Content: "one"}, {Role: "user", Content: "two"}}); args["prompt"] != "two" || len(args["messages"].([]any)) != 2 {
		t.Errorf("messages %v", args)
	}
}

// Only somebody who asks for a driver has messages sent to a site.
func TestNoUninvitedMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<textarea placeholder='Write a comment'></textarea>")
	}))
	defer srv.Close()
	asked := 0
	chat := func(context.Context, string, string, string) (json.RawMessage, error) {
		asked++
		return nil, errors.New("no")
	}
	for _, types := range [][]string{nil, {"custom"}, {"cloud", "toy"}} {
		b, err := Build(context.Background(), Source{ID: "x", URL: srv.URL, Types: types}, chat)
		if err != nil || asked != 0 || b.Spec.Actions[Main].Page == nil {
			t.Fatalf("%v: %d messages, %v", types, asked, err)
		}
	}
	if _, err := Build(context.Background(), Source{ID: "x", URL: srv.URL, Types: []string{"driver"}}, chat); err == nil || asked != 1 {
		t.Errorf("%d %v", asked, err)
	}
}

func TestNoArgumentsInCode(t *testing.T) {
	for _, argv := range [][]string{{"sh", "-c", "echo {x}"}, {"/bin/bash", "-lc", "echo '{x}'"}, {"env", "A=1", "python3", "-c", "print('{x}')"}, {"node", "--eval", "{x}"}} {
		if _, err := Build(context.Background(), Source{ID: "x", Cmd: argv}, nil); err == nil || !strings.Contains(err.Error(), "ARG_X") {
			t.Errorf("%v: %v", argv, err)
		}
	}
	s := build(t, Source{ID: "x", Cmd: []string{"sh", "-c", `echo "$1 $ARG_X"`, "sh", "{x}"}})
	if got := call(t, s, "", map[string]any{"x": "$(id)"}); got != "$(id) $(id)" {
		t.Errorf("%q", got)
	}
}

func TestOutputLimit(t *testing.T) {
	old := maxOutput
	maxOutput = 1000
	defer func() { maxOutput = old }()
	a := &Action{Exec: &Exec{Argv: []string{"head", "-c", "200000", "/dev/zero"}}}
	if _, err := a.Run(context.Background(), fakeHost{}, "x", nil); err == nil {
		t.Error("the output went past its limit")
	}
	a = &Action{Exec: &Exec{Argv: []string{"sh", "-c", "head -c 200000 /dev/zero >&2; echo ok"}}}
	if got, err := a.Run(context.Background(), fakeHost{}, "x", nil); err != nil || got != "ok" {
		t.Errorf("stderr: %v %v", got, err)
	}
}

func TestPick(t *testing.T) {
	v, _ := decodeJSON([]byte(`{"a":[{"b":1},{"b":2}],"c d":{"e":"x"}}`))
	for path, want := range map[string]string{"a[0].b": "1", "a[-1].b": "2", "a[*].b": "[1,2]", "c d.e": `"x"`} {
		got, err := Pick(v, path)
		if b, _ := json.Marshal(got); err != nil || string(b) != want {
			t.Errorf("%s: %s %v", path, b, err)
		}
	}
	for _, path := range []string{"x", "a.b", "a[9]", "a[0].b[0]", "a["} {
		if _, err := Pick(v, path); err == nil {
			t.Errorf("%s: no error", path)
		}
	}
}

func TestStore(t *testing.T) {
	st := Store{t.TempDir()}
	s := build(t, Source{ID: "x", Curl: `curl https://example.org -H 'Authorization: Bearer secret'`})
	if err := st.Save(s); err != nil {
		t.Fatal(err)
	}
	if in, _ := os.Stat(st.Path("x")); in.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", in.Mode())
	}
	stamp := st.Stamp()
	if err := os.WriteFile(st.Path("bad"), []byte(`{"id":"bad","typo":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, broken := st.Load()
	if len(ok) != 1 || len(broken) != 1 || st.Stamp() == stamp {
		t.Fatalf("%v %v", ok, broken)
	}
	if b, _ := json.Marshal(ok[0].Masked()); strings.Contains(string(b), "secret") {
		t.Errorf("the key shows: %s", b)
	}
	if ok[0].Actions[Main].HTTP.Headers["Authorization"] != "Bearer secret" {
		t.Error("masking changed the wrapper")
	}
	more := build(t, Source{ID: "x", Types: []string{"cloud"}, Action: "two", Cmd: []string{"date"}})
	m, err := Merge(ok[0], more, false)
	if err != nil || len(m.Actions) != 2 || !m.Is(TypeCloud) {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := Merge(m, more, false); !errors.Is(err, ErrExists) {
		t.Errorf("replaced without force: %v", err)
	}
	if err := st.Remove("../x"); !errors.Is(err, ErrUnknown) {
		t.Errorf("%v", err)
	}
}

func TestSplitWords(t *testing.T) {
	got, err := SplitWords("curl 'a b' \"c \\\"d\\\" $x\" \\\n  $'e\\u0041\\n\\'f' g\\ h")
	if want := []string{"curl", "a b", `c "d" $x`, "eA\n'f", "g h"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%q %v", got, err)
	}
	for _, s := range []string{"'a", `"a`, "$'a"} {
		if _, err := SplitWords(s); err == nil {
			t.Errorf("%s: no error", s)
		}
	}
}
