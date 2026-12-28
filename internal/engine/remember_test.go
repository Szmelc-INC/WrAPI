package engine

import (
	"testing"

	pw "github.com/mxschmitt/playwright-go"
)

func TestMissingCookies(t *testing.T) {
	kept := []pw.Cookie{{Name: "sid", Value: "old", Domain: "a.org", Path: "/"}, {Name: "sid", Value: "part", Domain: "a.org", Path: "/", PartitionKey: pw.String("https://b.org")}, {Name: "x", Value: "1", Domain: "a.org", Path: "/", Expires: -1}}
	got := missing(kept, []pw.Cookie{{Name: "sid", Value: "new", Domain: "a.org", Path: "/"}})
	if len(got) != 2 || got[0].Value != "part" || got[0].PartitionKey == nil || *got[0].PartitionKey != "https://b.org" || got[1].Name != "x" {
		t.Errorf("%+v", got)
	}
}

// The page of WRAPI's own extension is an .html file, which .gitignore once
// kept out of the repository: everything that manages the browser needs it.
func TestCompanionIsComplete(t *testing.T) {
	for _, f := range []string{"manifest.json", "page.html"} {
		if b, err := companionFS.ReadFile("companion/" + f); err != nil || len(b) == 0 {
			t.Errorf("%s is missing: %v", f, err)
		}
	}
}
