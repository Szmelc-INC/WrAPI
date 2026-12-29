package engine

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	shipped "wrapi/drivers"
)

// entityAnswer is an answer of Google AI Mode as captured on 2026-12-29, less
// its script attributes: a linked name in the sentence and in a list, inside
// wrappers without a box. The citation chips (a link outside .pFdXHe, the
// .DHPVt button) and the flex row are added to it, as are the suggested
// follow-ups of another answer and a lone one, as seen while they stream in.
// The bold colon after a linked name is rebuilt from an answer's text.
const entityAnswer = `<div data-subtree="aimc"><div data-scope-id="turn"><div data-container-id="main-col"><div data-container-id="7" style="display:contents">
<div class="n6owBd awi2gc"><span style="display:none" data-key="aimhl"></span><span data-subtree="aimfl">The capital of Australia is </span><div data-container-id="55555ba1" style="display: contents;"><div style="display: contents;"><span class="pFdXHe"><span class="APwqaf"><a class="gQWhZ" target="_blank" rel="noopener" href="https://visitcanberra.com.au/">Canberra</a></span></span></div></div>, which was officially founded and named on <mark class="b6AQX"><span class="iMqumd lrmywc"> [Highlight start] </span>March 12, <strong>1913</strong><span class="iMqumd lrmywc"> [Highlight end] </span></mark>.<a class="gQWhZ" href="/goto?url=x">Chip site</a><span class="DHPVt Wg1cdb notranslate"><span aria-hidden="true">&nbsp;</span><span>Chip</span></span></div>
<ul><li><div style="display:contents"><span class="pFdXHe"><a class="gQWhZ" href="https://nodejs.org/en">Node.js</a></span></div> <strong>(46.4%).</strong> A runtime.</li><li><div style="display:contents"><span class="pFdXHe"><a class="gQWhZ" href="https://bun.sh/">Bun</a></span></div><strong>:</strong> Another <em>one</em><em>.</em></li></ul>
<div style="display:flex"><div style="display:contents"><div style="display:contents">left</div><div style="display:contents">right</div></div></div>
<div class="AHmQrc"><div class="n6owBd awi2gc">Would you like to know more about:<span class="DHPVt Wg1cdb notranslate"><span aria-hidden="true">&nbsp;</span></span></div><div class="n6owBd awi2gc"><span class="m4h4ff RIhEif" style="display:block"><span class="hDpJub" style="display:flex"><span role="link" tabindex="0" aria-disabled="false" class="yrZ5Oe SDgvAb" style="display:flex"><span class="lXgGAe"><span><span class="iNqyIf">The <strong>Debian Manifesto</strong> and its core principles</span></span></span></span></span></span><span class="m4h4ff RIhEif" style="display:block"><span class="hDpJub" style="display:flex"><span role="link" tabindex="0" aria-disabled="false" class="yrZ5Oe SDgvAb" style="display:flex"><span class="lXgGAe"><span><span class="iNqyIf"><strong>How the tower was constructed</strong></span></span></span></span></span></span><span class="m4h4ff RIhEif" style="display:block"><span class="hDpJub" style="display:flex"><span role="link" tabindex="0" aria-disabled="false" class="yrZ5Oe SDgvAb" style="display:flex"><span class="lXgGAe"><span><span class="iNqyIf"><strong>Brendan Eich's</strong> later work</span></span></span></span></span></span></div><div class="n6owBd awi2gc">Let me know.</div><div><span class="m4h4ff RIhEif" style="display:block"><span class="hDpJub" style="display:flex"><span role="link" tabindex="0" aria-disabled="false" class="yrZ5Oe SDgvAb" style="display:flex"><span class="lXgGAe"><span><span class="iNqyIf">Alone</span></span></span></span></span></span></div></div>
</div></div><button aria-label="Copy text">c</button></div></div>`

// TestInlineEntity: a linked name is part of the sentence, a citation chip is
// not, suggested follow-ups are a list; read by the scripts of the shipped driver.
func TestInlineEntity(t *testing.T) {
	if os.Getenv("WRAPI_E2E") == "" {
		t.Skip("WRAPI_E2E is not set")
	}
	t.Parallel()
	page := strings.Replace(chatPage, "setTimeout(() => {\n    const d = add('ai', 'Al');",
		"if (text.includes('entity')) { add('ai', document.querySelector('#entity').innerHTML); return; }\n  setTimeout(() => {\n    const d = add('ai', 'Al');", 1) +
		`<template id=entity>` + entityAnswer + `</template>`
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	}))
	defer site.Close()

	raw, err := fs.ReadFile(shipped.FS, "google-ai-mode.json")
	if err != nil {
		t.Fatal(err)
	}
	var google, spec map[string]any
	if err := json.Unmarshal(raw, &google); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(strings.Replace(guestSpec, "URL", site.URL+"/?guest", 1)), &spec); err != nil {
		t.Fatal(err)
	}
	spec["id"] = "entity"
	for _, k := range []string{"state_js", "extract_js", "turn_count_js", "pane_text_js"} {
		spec[k] = google[k]
	}
	raw, _ = json.Marshal(spec)
	drivers := t.TempDir()
	if err := os.WriteFile(filepath.Join(drivers, "entity.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := Start(Config{Profile: "a", ProfileDir: profileDir(t), DriverDirs: []string{drivers}, WindowMode: ModeHeadless,
		Workspace: 8, MiniWidth: 500, MiniHeight: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Session("entity", "entity")
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.Ask(context.Background(), s, Auto, "entity", 40*time.Second, nil)
	want := "The capital of Australia is Canberra, which was officially founded and named on March 12, **1913**.\n\n" +
		"- Node.js **(46.4%).** A runtime.\n- Bun: Another *one*.\n\nleft\n\nright\n\n" +
		"Would you like to know more about:\n\n- The **Debian Manifesto** and its core principles\n- **How the tower was constructed**\n" +
		"- **Brendan Eich's** later work\n\nLet me know.\n\n- Alone"
	if err != nil {
		t.Fatal(err)
	}
	if a.Answer != want {
		t.Errorf("got %q; want %q", a.Answer, want)
	}
	if len(a.Sources) == 0 || a.Sources[0].URL != "https://visitcanberra.com.au/" {
		t.Errorf("sources: %+v", a.Sources)
	}
}
