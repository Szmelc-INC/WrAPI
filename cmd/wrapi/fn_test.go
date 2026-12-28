package main

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wrapi/internal/agent"
	"wrapi/internal/functions"
)

func TestFnNew(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("WRAPI_FUNCTIONS_DIR", "")
	proj := t.TempDir()
	x := &cli{fs: flag.NewFlagSet("fn", flag.ContinueOnError), json: true}
	for _, dir := range []string{"", proj} {
		if err := x.fnNew("hello", dir); err != nil {
			t.Fatal(err)
		}
		if err := x.fnNew("hello", dir); err == nil {
			t.Error("replaced a function")
		}
	}
	if _, err := os.Stat(filepath.Join(proj, ".wrapi", "functions", "hello.md")); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"../x", "A", ""} {
		if err := x.fnNew(bad, proj); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	f, err := functionLibrary(proj).Get("hello")
	if err != nil || f.Source != userFunctions() || len(f.Args) != 2 {
		t.Fatalf("%+v %v", f, err)
	}
	if out := callFn(t, proj, "hello", map[string]any{"name": "Ada", "times": "2"}, false); out != "Hello, Ada!\nHello, Ada!" {
		t.Errorf("%q", out)
	}
}

// callFn runs a function in the sandbox on dir.
func callFn(t *testing.T, dir, name string, args map[string]any, net bool) string {
	t.Helper()
	f, err := functionLibrary(dir).Get(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Installed(); err != nil {
		t.Skip(err)
	}
	work, err := agent.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer work.Close()
	work.Sandbox = &agent.Sandbox{Net: net}
	if err := work.Sandbox.Check(context.Background()); err != nil {
		t.Skip(err)
	}
	out, err := f.Call(context.Background(), work, args)
	if err != nil {
		return "error: " + err.Error()
	}
	return out
}

func TestHTTPGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			http.Error(w, "nothing here", http.StatusNotFound)
			return
		}
		w.Write([]byte(r.Method + " " + r.URL.RawQuery + " " + r.Header.Get("Accept")))
	}))
	defer srv.Close()
	dir := t.TempDir()
	if out := callFn(t, dir, "http-get", map[string]any{"url": srv.URL + "/?q=[1-3]", "accept": "text/x"}, true); out != "GET q=[1-3] text/x" {
		t.Errorf("%q", out)
	}
	if out := callFn(t, dir, "http-get", map[string]any{"url": srv.URL, "head": true}, true); !strings.Contains(out, "200 OK") {
		t.Errorf("%q", out)
	}
	if out := callFn(t, dir, "http-get", map[string]any{"url": srv.URL + "/gone"}, true); !strings.HasPrefix(out, "error:") || !strings.Contains(out, "nothing here") {
		t.Errorf("%q", out)
	}
	for _, bad := range []string{"file:///etc/passwd", "-K/etc/passwd"} {
		if out := callFn(t, dir, "http-get", map[string]any{"url": bad}, true); !strings.HasPrefix(out, "error:") || strings.Contains(out, "root:") {
			t.Errorf("%s: %q", bad, out)
		}
	}
	if out := callFn(t, dir, "http-get", map[string]any{"url": srv.URL}, false); !strings.Contains(out, "needs the network") {
		t.Errorf("%q", out)
	}
}

func TestGitLog(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Ada", "-c", "user.email=a@example.org", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git: %v %s", err, out)
		}
	}
	git("init", "-q")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	git("add", ".")
	git("commit", "-qm", "first file")
	git("commit", "-qm", "second, empty", "--allow-empty")
	for _, c := range []struct {
		args  map[string]any
		lines int
		has   string
	}{
		{nil, 2, "Ada: second, empty"},
		{map[string]any{"count": "1"}, 1, "second"},
		{map[string]any{"path": "a.txt"}, 1, "first file"},
		{map[string]any{"grep": "first", "author": "Ada", "ref": "HEAD"}, 1, "first file"},
		{map[string]any{"since": "2 weeks ago"}, 2, "first file"},
	} {
		out := callFn(t, dir, "git-log", c.args, false)
		if strings.Count(out, "\n")+1 != c.lines || !strings.Contains(out, c.has) {
			t.Errorf("%v: %q", c.args, out)
		}
	}
	if out := callFn(t, dir, "git-log", map[string]any{"ref": "--output=x"}, false); !strings.HasPrefix(out, "error:") {
		t.Errorf("an option as a ref: %q", out)
	}
}

func TestFnRunArgs(t *testing.T) {
	f := &functions.Function{Name: "f", Args: []functions.Arg{{Name: "a"}, {Name: "b"}}}
	for raw, want := range map[string]string{
		``:                         `{}`,
		`null`:                     `{}`,
		`""`:                       `{}`,
		`{"a": 1}`:                 `{"a":1}`,
		`"{\"a\": \"x\\ny\"}"`:     `{"a":"x\ny"}`,
		`"a=1 b=2"`:                `{"a":"1 b=2"}`,
		`"a=1\n\nb: 2"`:            `{"a":"1","b":"2"}`,
		`"https://x.org/?q=1\n 7"`: `{"a":"https://x.org/?q=1","b":"7"}`,
	} {
		got, err := fnRunArgs(f, json.RawMessage(raw))
		if b, _ := json.Marshal(got); err != nil || string(b) != want {
			t.Errorf("%s: %s %v, want %s", raw, b, err, want)
		}
	}
}

func TestDefaultFunctions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	d := filepath.Join(dir, ".wrapi", "functions")
	os.MkdirAll(d, 0o755)
	for name, needs := range map[string]string{"plain": "", "web": "net", "edit": "write"} {
		os.WriteFile(filepath.Join(d, name+".md"), []byte("---\nneeds: "+needs+"\n---\n```sh\ntrue\n```\n"), 0o644)
	}
	l := functionLibrary(dir)
	names := "plain, web,edit,missing,plain"
	if got := defaultFunctions(l, names, agent.Record{ReadOnly: true}); !reflect.DeepEqual(got, []string{"plain"}) {
		t.Error(got)
	}
	if got := defaultFunctions(l, names, agent.Record{Net: true}); !reflect.DeepEqual(got, []string{"plain", "web", "edit"}) {
		t.Error(got)
	}
}

func TestConfigList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"functions": ["calc", "now"]}`), 0o600)
	t.Setenv("WRAPI_CONFIG", path)
	t.Setenv("WRAPI_FUNCTIONS", "")
	defer delete(fromFile, "functions")
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WRAPI_FUNCTIONS"); got != "calc,now" {
		t.Errorf("%q", got)
	}
}
