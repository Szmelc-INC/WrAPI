package browser

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wrapi/internal/functions"

	pw "github.com/mxschmitt/playwright-go"
)

func TestTable(t *testing.T) {
	seen := map[string]bool{}
	for i := range Ops {
		o := &Ops[i]
		k := o.Area + " " + o.Verb
		if seen[k] || o.About == "" || o.run == nil || AreaAbout[o.Area] == "" {
			t.Errorf("%s: twice, or incomplete", k)
		}
		seen[k] = true
		optional := false
		for _, a := range o.Args {
			if a.Type != "file" && a.Type != "path" {
				if _, err := functions.ParseArg(a.Name + " (" + a.Type + ")"); err != nil {
					t.Errorf("%s: %v", k, err)
				}
			}
			if a.Required && optional {
				t.Errorf("%s: %s is required after an optional argument", k, a.Name)
			}
			optional = optional || !a.Required
		}
	}
	for _, area := range Areas() {
		if o, err := Find(area, ""); err != nil || o.Danger {
			t.Errorf("the first command of %s must be harmless: %v", area, err)
		}
	}
	if _, err := Find("nope", ""); !errors.Is(err, ErrNone) {
		t.Error(err)
	}
}

// Nothing dangerous runs without a yes.
func TestConfirm(t *testing.T) {
	ran := false
	o := Op{Area: "a", Verb: "b", Danger: true, run: func(context.Context, *Env, Args) (any, error) { ran = true; return nil, nil }}
	for _, yes := range []any{nil, false, "true"} {
		if _, err := o.Run(context.Background(), nil, map[string]any{"yes": yes}); !errors.Is(err, ErrArgs) || ran {
			t.Errorf("yes=%v: %v", yes, err)
		}
	}
	if _, err := o.Run(context.Background(), nil, map[string]any{"yes": true}); err != nil || !ran {
		t.Error(err)
	}
	for _, k := range []string{"passwords show", "passwords export", "passwords rm", "cookies get", "cookies export", "cookies clear", "history clear", "profiles rm", "cache site", "accounts logout"} {
		area, verb, _ := strings.Cut(k, " ")
		if o, err := Find(area, verb); err != nil || !o.Danger {
			t.Errorf("%s must ask", k)
		}
	}
}

func TestBookmarkFile(t *testing.T) {
	var b strings.Builder
	writeBookmarks(&b, map[string]any{"children": []any{
		map[string]any{"title": "Bar", "children": []any{map[string]any{"title": "A & <b>", "url": "https://a.org/?x=1&y=2"}, map[string]any{"title": "Sub", "children": []any{map[string]any{"title": "B", "url": "https://b.org/"}}}}},
		map[string]any{"title": "C", "url": "javascript:alert(1)"},
	}}, "")
	got := parseBookmarks(b.String(), "Imported")
	want := []bookmark{{"A & <b>", "https://a.org/?x=1&y=2", "Imported/Bar"}, {"B", "https://b.org/", "Imported/Bar/Sub"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("%+v", got)
	}
}

func TestLoginFiles(t *testing.T) {
	for _, in := range []string{
		"name,url,username,password,note\nx,https://a.org,u,\"p,1\",n\n",
		"\xef\xbb\xbfurl,username,password,httpRealm,formActionOrigin\nhttps://a.org,u,\"p,1\",,\n",
		"folder,login_uri,login_username,login_password\n,https://a.org,u,\"p,1\"\n",
	} {
		l, err := parseLogins([]byte(in))
		if err != nil || len(l) != 1 || l[0].Site != "https://a.org" || l[0].User != "u" || l[0].Password != "p,1" {
			t.Errorf("%q: %+v %v", in, l, err)
		}
	}
	if _, err := parseLogins([]byte("a,b\n1,2\n")); !errors.Is(err, ErrArgs) {
		t.Error(err)
	}
}

func TestCookieFiles(t *testing.T) {
	l, err := parseCookies([]byte(netscape([]pw.Cookie{{Name: "sid", Value: "v", Domain: ".a.org", Path: "/", Secure: true, HttpOnly: true, Expires: 4e9}, {Name: "s", Value: "w", Domain: "b.org", Path: "/x", Expires: -1}})))
	if err != nil || len(l) != 2 || !*l[0].HttpOnly || !*l[0].Secure || *l[0].Domain != ".a.org" || *l[0].Expires != 4e9 || *l[1].Path != "/x" || l[1].Expires != nil {
		t.Fatalf("%+v %v", l, err)
	}
	l, err = parseCookies([]byte(`[{"domain":"a.org","name":"n","value":"v","httpOnly":true,"expirationDate":4000000000.5},{"domain":"a.org","name":"old","value":"v","expirationDate":5}]`))
	if err != nil || len(l) != 1 || !*l[0].HttpOnly {
		t.Errorf("%+v %v", l, err)
	}
	if !cookieDomain(".www.a.org", "a.org") || cookieDomain("ba.org", "a.org") {
		t.Error("domains match wrongly")
	}
}
