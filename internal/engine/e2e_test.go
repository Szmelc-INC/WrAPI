package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	shipped "wrapi/drivers"
	"wrapi/internal/profile"
)

// chatPage imitates a chat site with one AI chat next to a private one:
// answers stream in, a stale answer is on screen, Enter sends.
const chatPage = `<!doctype html><meta charset=utf-8><style>.ai{white-space:pre-wrap}</style>
<button id=open onclick="openChat('AI')">AI</button>
<dialog id=pop style="position:fixed;inset:0;width:100%;height:100%"><button onclick="pop.close()">OK</button></dialog>
<div id=login style="display:none">scan me</div>
<div id=limit style="display:none">no more messages today</div>
<div id=working style="display:none">Stop</div>
<div id=bot style="display:none"><a href="/help/pow-captcha">Why am I seeing this?</a></div>
<div id=main hidden><h1 id=title></h1><div id=log></div>
<button id=send onclick="if (!window.early) { window.early = true; return; } if (box.innerText.trim()) { window.drop = false; box.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' })); }">Send</button>
<div id=box contenteditable style="white-space:pre-wrap;min-height:20px"></div></div>
<script>
const q = new URLSearchParams(location.search);
if (q.has('out')) { login.style.display = 'block'; open.remove(); }
window.sent = []; window.drop = true;
function openChat(t) { if (!window.popped) { window.popped = true; setTimeout(() => pop.show(), 0); } main.hidden = false; title.textContent = window.chat = window.wrong ? 'Mum' : t; }
function add(cls, html) { const d = document.createElement('div'); d.className = cls; d.dataset.id = cls + log.children.length; d.innerHTML = html; log.append(d); return d; }
if (!q.has('guest')) { add('me', 'old'); add('ai', 'ALPHA'); }
if (q.has('wrong')) window.wrong = true;
box.addEventListener('keydown', e => {
  if (e.key !== 'Enter' || e.shiftKey) return;
  e.preventDefault();
  if (window.drop && box.innerText.includes('late')) return;
  // Lumo at its guest limit: no new turn, the text stays, a card above the composer.
  if (box.innerText.includes('lumoquota')) { const c = document.createElement('div'); c.className = 'composer-pre-input'; c.innerHTML = '<div class="upsell-card"><p class="error-card-title">You\'ve reached your Lumo 2.0 Max limit</p><p class="error-card-message">Sign up for free to continue chatting.</p><button>Create a free account</button></div>'; document.body.append(c); return; }
  const text = box.innerText.trim(); box.textContent = '';
  const card = () => { const c = document.createElement('div'); c.className = 'composer-pre-input'; c.innerHTML = '<p class="error-card-title">You\'ve reached your Lumo 2.0 Max limit</p>'; document.body.append(c); };
  fetch('/sent', { method: 'POST', body: JSON.stringify({ chat: window.chat, text }) });
  add('me', '');
  if (text.includes('gate')) { login.style.display = 'block'; return; }
  if (text.includes('quota')) { limit.style.display = 'block'; return; }
  if (text.includes('botwall')) { log.style.display = 'none'; bot.style.display = 'block'; return; }
  if (text.includes('grow')) { const d = add('ai', ''); window.busy = true; let n = 0; const t = setInterval(() => { d.textContent += 'word' + n + ' '; if (++n === 12) { clearInterval(t); window.busy = false; } }, 300); return; }
  if (text.includes('aimode')) { const c = document.createElement('div'); c.dataset.subtree = 'aimfl'; c.innerHTML = '<div><div><svg width=9 height=9></svg></div><div>You\u2019ve hit your AI Mode limit</div></div><div>Come back at <bdi>22:20 CET</bdi> to continue</div>'; (text.includes('aimodetext') ? add('ai', 'Notice: ') : document.body).append(c); return; }
  // Lumo's last allowed answer: the card comes up while it is written, with its end, or in its place.
  if (text.includes('lastbusy')) { working.style.display = 'block'; setTimeout(card, 300); setTimeout(() => { const d = add('ai', ''); let n = 0; const t = setInterval(() => { d.textContent += 'w' + n + ' '; if (++n === 8) { clearInterval(t); working.style.display = 'none'; } }, 300); }, 4500); return; }
  if (text.includes('lastdone')) { setTimeout(() => { card(); setTimeout(() => add('ai', 'the end'), 700); }, 600); return; }
  if (text.includes('lastnone')) { setTimeout(card, 300); return; }
  setTimeout(() => {
    const d = add('ai', 'Al');
    setTimeout(() => d.innerHTML = text.includes('rich')
      ? '<p>Hi  <strong> <b>bo</b>ld</strong> <span data-xpm-latex="O(n)" data-xpm-math-type="inline"><img alt=x></span> <span class="katex"><span class="katex-mathml"><math><semantics><mrow><mi>x^2</mi></mrow><annotation encoding="application/x-tex">x^2</annotation></semantics></math></span><span class="katex-html" aria-hidden="true">x^2</span></span> <a href="https://example.com/">link</a></p><p><span class="katex-display"><span class="katex"><span class="katex-mathml"><math><semantics><mrow><mi>a+b</mi></mrow><annotation encoding="application/x-tex">a+b</annotation></semantics></math></span><span class="katex-html" aria-hidden="true">a+b</span></span></span></p><ul><li>one<ul><li>deep</li></ul></li><li>two</li></ul><div><div>python</div><pre><code>def f():\n    return 1\n</code></pre></div><button>Copy</button><pre class="language-sh"><div>sh</div><code><button>Copy</button><span style="display:block">a</span><span style="display:block"></span><span style="display:block">b</span></code></pre><table><tr><th>a</th><th>b</th></tr><tr><td>1</td><td>2</td></tr></table>'
      : text.includes('term') ? '<p><strong><u><span role="button"><span>Riga</span></span></u></strong> is it. <span role="button">Copy</span><button>Share</button></p>'
      : text.includes('alpha') ? 'ALPHA' : text, 300);
  }, 800);
});
</script>`

const chatSpec = `{
 "id": "fake", "label": "Fake", "single_tab": true, "login_url": "URL/", "logged_out_selector": "#login",
 "start": {"strategy": "input", "url": "URL", "open_selector": "#open", "wait_selector": "#box"},
 "followup": {"input_selector": "#box", "input_mode": "insert", "focus_click": true},
 "guard_js": "() => !document.querySelector('#main').hidden && document.querySelector('#title').textContent === 'AI'",
 "consent_js": "() => { if (!window.late) { window.late = true; return null; } const b = document.querySelector('dialog[open] button'); if (b) { b.click(); return 'ok'; } return null; }",
 "state_js": "() => { const all = [...document.querySelectorAll('#log > div')]; const at = all.findLastIndex(d => d.className === 'me'); const ai = all.slice(at + 1); return { ready: ai.length > 0, text: ai.map(a => md(a)).join('\\n'), turn: all[at].dataset.id, busy: !!window.busy }; }",
 "extract_js": "() => { const all = [...document.querySelectorAll('#log > div')]; const at = all.findLastIndex(d => d.className === 'me'); return { answer: all.slice(at + 1).map(a => md(a)).join('\\n'), sources: [], turns: at }; }"
}`

// guestSpec starts every conversation by loading the page, which keeps none.
const guestSpec = `{
 "id": "guest", "label": "Guest", "logged_out_selector": "#login", "limit_selector": "#limit", "blocked_selector": "#bot a", "unavailable_re": "^starting up",
 "start": {"strategy": "input", "url": "URL", "open_selector": "#open", "wait_selector": "#box", "reload": true},
 "followup": {"input_selector": "#box", "input_mode": "insert", "focus_click": true, "send_button": "#send"},
 "consent_js": "() => { const b = document.querySelector('dialog[open] button'); if (b) { b.click(); return 'ok'; } return null; }",
 "state_js": "() => chat({user: '.me', ai: '.ai', skip: '.no', busy: '#working', sources: '.ai a'})",
 "extract_js": "() => chat({user: '.me', ai: '.ai', skip: '.no', sources: '.ai a'})"
}`

// TestChatSite drives a real Chromium; set WRAPI_E2E=1 to run it. A question
// takes seconds (an answer counts once it stopped growing for some polls), so
// the modes, and in each the conversations that share nothing, run at once.
func TestChatSite(t *testing.T) {
	if os.Getenv("WRAPI_E2E") == "" {
		t.Skip("WRAPI_E2E is not set")
	}
	for _, mode := range []string{ModeHeadless, ModeVirtual} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			if mode == ModeVirtual && !VirtualAvailable() {
				t.Skip("Xvfb is not installed")
			}
			testChatSite(t, mode)
		})
	}
}

// TestLastAnswerAtLimit: Lumo's limit card also comes up with the last answer
// the limit allows. That answer counts, and so does the next one when the
// site takes the message; without one it is the limit.
func TestLastAnswerAtLimit(t *testing.T) {
	if os.Getenv("WRAPI_E2E") == "" {
		t.Skip("WRAPI_E2E is not set")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(chatPage))
	}))
	defer site.Close()
	drivers := t.TempDir()
	guest := strings.Replace(guestSpec, "URL", site.URL+"/?guest", 1)
	if err := os.WriteFile(filepath.Join(drivers, "llimit.json"), []byte(limitSpec(t, guest, "llimit", "lumo.json")), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := Start(Config{Profile: "a", ProfileDir: profileDir(t), DriverDirs: []string{drivers}, WindowMode: ModeHeadless,
		Workspace: 8, MiniWidth: 500, MiniHeight: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	// Every case has its own tab, so they run at once.
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, c := range []struct {
		id   string
		asks [][2]string // prompt, answer; "" for the limit
	}{
		{"busy", [][2]string{{"lastbusy", "w0 w1 w2 w3 w4 w5 w6 w7"}, {"after the card", "after the card"}, {"lumoquota", ""}}},
		{"done", [][2]string{{"lastdone", "the end"}}},
		{"none", [][2]string{{"lastnone", ""}}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := e.Session(c.id, "llimit")
			if err != nil {
				t.Error(err)
				return
			}
			for _, q := range c.asks {
				start := time.Now()
				a, err := e.Ask(context.Background(), s, Auto, q[0], 40*time.Second, nil)
				switch {
				case q[1] == "":
					if !errors.Is(err, ErrLimit) || time.Since(start) > 20*time.Second {
						t.Errorf("%s: %v after %s, want the limit", q[0], err, time.Since(start))
					}
				case err != nil || a.Answer != q[1]:
					t.Errorf("%s: %+v, %v; want %q", q[0], a, err, q[1])
				}
			}
		}()
	}
}

// limitSpec is the guest spec under another id, with the limit fields of a
// shipped driver.
func limitSpec(t *testing.T, guest, id, file string) string {
	t.Helper()
	var sel struct {
		Limit string `json:"limit_selector"`
		After bool   `json:"limit_after_answer"`
	}
	if raw, err := fs.ReadFile(shipped.FS, file); err != nil || json.Unmarshal(raw, &sel) != nil || sel.Limit == "" {
		t.Fatalf("%s limit selector: %v", file, err)
	}
	limited, _ := json.Marshal(sel.Limit)
	limited = fmt.Appendf(limited, `, "limit_after_answer": %t`, sel.After)
	return strings.Replace(strings.Replace(guest, `"#limit"`, string(limited), 1), `"guest"`, `"`+id+`"`, 1)
}

func testChatSite(t *testing.T, mode string) {
	var mu sync.Mutex
	var sent []struct{ Chat, Text string }
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sent" {
			var m struct{ Chat, Text string }
			_ = json.NewDecoder(r.Body).Decode(&m)
			if strings.Contains(r.Referer(), "?guest") {
				return
			}
			mu.Lock()
			sent = append(sent, m)
			mu.Unlock()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(chatPage))
	}))
	defer site.Close()

	drivers := t.TempDir()
	spec := func(id, query string) {
		s := strings.ReplaceAll(strings.Replace(chatSpec, `"fake"`, `"`+id+`"`, 1), "URL", site.URL+"/"+query)
		if err := os.WriteFile(filepath.Join(drivers, id+".json"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spec("fake", "")
	spec("out", "?out")
	spec("wrong", "?wrong")
	guest := strings.Replace(guestSpec, "URL", site.URL+"/?guest", 1)
	if err := os.WriteFile(filepath.Join(drivers, "guest.json"), []byte(guest), 0o600); err != nil {
		t.Fatal(err)
	}
	// The limit notices of Google AI Mode and Lumo, found by the shipped
	// selectors.
	for id, file := range map[string]string{"glimit": "google-ai-mode.json", "llimit": "lumo.json"} {
		if err := os.WriteFile(filepath.Join(drivers, id+".json"), []byte(limitSpec(t, guest, id, file)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := profileDir(t)
	e, err := Start(Config{Profile: "a", ProfileDir: filepath.Join(root, "a"), DriverDirs: []string{drivers}, WindowMode: mode,
		Workspace: 8, MiniWidth: 500, MiniHeight: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	// askIn asks in the conversation id, ask in the one named after the driver.
	// The time limit covers the queue for a shared tab, and clicks take about a
	// second in a background tab of a window: 12 s were not enough for both.
	askIn := func(t *testing.T, id, driver, mode, prompt string, onDelta func(string)) (string, error) {
		t.Helper()
		s, err := e.Session(id, driver)
		if err != nil {
			t.Error(err)
			return "", err
		}
		a, err := e.Ask(context.Background(), s, mode, prompt, 40*time.Second, onDelta)
		if err != nil {
			return "", err
		}
		return a.Answer, nil
	}
	ask := func(t *testing.T, driver, mode, prompt string, onDelta func(string)) (string, error) {
		t.Helper()
		return askIn(t, "s-"+driver, driver, mode, prompt, onDelta)
	}
	want := func(t *testing.T, got string, err error, want string) {
		t.Helper()
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}

	// Every part has its own tabs, so they run at once.
	t.Run("tabs", func(t *testing.T) {
		t.Run("chat", func(t *testing.T) {
			t.Parallel()
			// The answer equals the stale one on screen: it must still be the new one.
			a, err := ask(t, "fake", Fresh, "say alpha", nil)
			want(t, a, err, "ALPHA")
			// Line breaks must not split the message.
			a, err = ask(t, "fake", Auto, "first\nsecond", nil)
			want(t, a, err, "first\nsecond")
			var streamed strings.Builder
			a, err = ask(t, "fake", Auto, "rich", func(d string) { streamed.WriteString(d) })
			want(t, a, err, "Hi **bold** $O(n)$ $x^2$ [link](https://example.com/)\n\n$$a+b$$\n\n- one\n  - deep\n- two\n\n```python\ndef f():\n    return 1\n```\n\n```sh\na\n\nb\n```\n\n| a | b |\n| --- | --- |\n| 1 | 2 |")
			// The site replaced "Al" while streaming; nothing of the final text may
			// be missing.
			if s := streamed.String(); !strings.HasSuffix(s, "| 1 | 2 |") {
				t.Fatalf("streamed %q", s)
			}
			// A linked term is text, other things that act as buttons are not.
			a, err = ask(t, "fake", Auto, "term", nil)
			want(t, a, err, "**Riga** is it.")
			// A site that stays busy while its answer grows streams it in parts.
			var parts []string
			a, err = ask(t, "fake", Auto, "grow", func(d string) { parts = append(parts, d) })
			want(t, a, err, "word0 word1 word2 word3 word4 word5 word6 word7 word8 word9 word10 word11")
			if len(parts) < 3 || strings.Join(parts, "") != a {
				t.Fatalf("busy answer streamed as %q", parts)
			}
			// Concurrent requests share the tab one after another.
			var wg sync.WaitGroup
			for _, p := range []string{"one", "two", "three"} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if a, err := ask(t, "fake", Fresh, p, nil); err != nil || a != p {
						t.Errorf("%s: %q %v", p, a, err)
					}
				}()
			}
			wg.Wait()
		})
		t.Run("logged out", func(t *testing.T) {
			t.Parallel()
			if _, err := ask(t, "out", Fresh, "x", nil); !errors.Is(err, ErrLoggedOut) {
				t.Fatalf("logged out: %v", err)
			}
		})
		t.Run("wrong chat", func(t *testing.T) {
			t.Parallel()
			s, err := e.Session("s-wrong", "wrong")
			if err != nil {
				t.Fatal(err)
			}
			// It waits for the right chat until the time is up.
			if _, err := e.Ask(context.Background(), s, Fresh, "secret", 12*time.Second, nil); err == nil {
				t.Fatal("typed into a chat that is not the AI one")
			}
		})
		t.Run("guest", func(t *testing.T) {
			t.Parallel()
			// Every fresh question starts an empty conversation; follow-ups stay in it.
			guestTurns := func(want int) {
				t.Helper()
				s, err := e.Find("s-guest")
				if err != nil {
					t.Fatal(err)
				}
				html, err := e.PageHTML(context.Background(), s)
				if n := strings.Count(html, `<div class="me"`); err != nil || n != want {
					t.Fatalf("%d turns on the page, %v; want %d", n, err, want)
				}
			}
			a, err := ask(t, "guest", Fresh, "one", nil)
			want(t, a, err, "one")
			a, err = ask(t, "guest", Auto, "two", nil)
			want(t, a, err, "two")
			guestTurns(2)
			// Enter and the first click are ignored: the message is sent anyway, once.
			a, err = ask(t, "guest", Auto, "too late", nil)
			want(t, a, err, "too late")
			guestTurns(3)
			a, err = ask(t, "guest", Fresh, "three", nil)
			want(t, a, err, "three")
			guestTurns(1)
			// Asking for a login after the first message is not a timeout.
			if _, err := ask(t, "guest", Auto, "gate", nil); !errors.Is(err, ErrLoggedOut) {
				t.Fatalf("gate: %v", err)
			}
			a, err = ask(t, "guest", Fresh, "four", nil)
			want(t, a, err, "four")
		})
		t.Run("quota", func(t *testing.T) {
			t.Parallel()
			if _, err := askIn(t, "s-quota", "guest", Fresh, "quota", nil); !errors.Is(err, ErrLimit) {
				t.Fatalf("quota: %v", err)
			}
		})
		t.Run("ai mode limit", func(t *testing.T) {
			t.Parallel()
			// Google shows its notice where the answer goes: never an answer.
			if _, err := ask(t, "glimit", Fresh, "aimodetext", nil); !errors.Is(err, ErrLimit) {
				t.Fatalf("AI Mode limit in the answer: %v", err)
			}
			if _, err := ask(t, "glimit", Fresh, "aimode", nil); !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "Come back at 22:20 CET") {
				t.Fatalf("AI Mode limit: %v", err)
			}
		})
		t.Run("lumo limit", func(t *testing.T) {
			t.Parallel()
			// Lumo takes no turn at its limit: the notice, not "not submitted", and
			// only its title.
			if _, err := ask(t, "llimit", Fresh, "lumoquota", nil); !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "Lumo 2.0 Max limit") || strings.Contains(err.Error(), "free account") {
				t.Fatalf("Lumo limit: %v", err)
			}
		})
		t.Run("notice", func(t *testing.T) {
			t.Parallel()
			// A notice of the site is not an answer.
			if _, err := askIn(t, "s-notice", "guest", Fresh, "botwall", nil); !errors.Is(err, ErrBlocked) {
				t.Fatalf("bot check: %v", err)
			}
			if _, err := askIn(t, "s-notice", "guest", Fresh, "starting up, come back", nil); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("notice: %v", err)
			}
		})
		t.Run("delete", func(t *testing.T) {
			t.Parallel()
			// Deleting a conversation while it waits for its answer closes its tab
			// for good and ends the waiting request and one queued behind it.
			doomed, err := e.Session("doomed", "guest")
			if err != nil {
				t.Fatal(err)
			}
			var waiting sync.WaitGroup
			for range 2 {
				waiting.Add(1)
				go func() {
					defer waiting.Done()
					if _, err := e.Ask(context.Background(), doomed, Fresh, "slow", time.Minute, nil); !errors.Is(err, ErrNotFound) {
						t.Errorf("a request of a deleted conversation: %v, want ErrNotFound", err)
					}
				}()
			}
			time.Sleep(500 * time.Millisecond)
			deleted := time.Now()
			if err := e.DeleteSession("doomed"); err != nil {
				t.Fatal(err)
			}
			waiting.Wait()
			if d := time.Since(deleted); d > 8*time.Second {
				t.Errorf("the requests of a deleted conversation ended after %s", d)
			}
			if _, err := e.Ask(context.Background(), doomed, Fresh, "x", 12*time.Second, nil); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a deleted conversation took a prompt: %v", err)
			}
			if doomed.tab.page != nil {
				t.Fatal("the tab of a deleted conversation is open")
			}
			if err := e.Reset("no-such"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("reset of an unknown conversation: %v", err)
			}
		})
	})
	if t.Failed() {
		return
	}
	mu.Lock()
	if len(sent) != 8 || sent[1].Text != "first\nsecond" {
		t.Fatalf("sent %v", sent)
	}
	for _, m := range sent {
		if m.Chat != "AI" {
			t.Fatalf("sent to %q", m.Chat)
		}
	}
	mu.Unlock()

	// A conversation does not move to another site.
	if _, err := e.Session("s-fake", "google-ai"); !errors.Is(err, ErrConflict) {
		t.Fatalf("driver switch: %v", err)
	}

	// Stop releases the profile and holds requests off until the start.
	if err := e.StopBrowser(); err != nil {
		t.Fatal(err)
	}
	if profile.InUse(filepath.Join(root, "a")) {
		t.Fatal("profile still held after stop")
	}
	if _, err := ask(t, "fake", Fresh, "x", nil); !errors.Is(err, ErrStopped) {
		t.Fatalf("while stopped: %v", err)
	}
	if err := e.StartBrowser(); err != nil {
		t.Fatal(err)
	}
	a, err := ask(t, "fake", Auto, "back", nil)
	want(t, a, err, "back")
	// The conversation died with its tab: no silent continuation in an empty one.
	if _, err := ask(t, "guest", Followup, "lost", nil); err == nil {
		t.Fatal("continued a conversation that is gone")
	}

	// Each profile has its own conversations.
	if err := e.SwitchProfile("b", filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Sessions()); n != 0 {
		t.Fatalf("%d sessions in the new profile", n)
	}
	a, err = ask(t, "fake", Fresh, "in b", nil)
	want(t, a, err, "in b")
	if err := e.SwitchProfile("a", filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	s, err := e.Find("s-fake")
	if err != nil || s.Turns() == 0 {
		t.Fatalf("conversation lost: %v", err)
	}

	// A vanished browser comes back with the next request.
	e.mu.Lock()
	ctx := e.ctx
	e.mu.Unlock()
	_ = ctx.Close()
	a, err = ask(t, "fake", Auto, "again", nil)
	want(t, a, err, "again")

	// The virtual display comes and goes with its browser, and is private.
	if d := e.display; mode == ModeVirtual {
		if err := exec.Command("xdpyinfo", "-display", d.name).Run(); err == nil {
			t.Fatal("the display accepts clients without its cookie")
		}
		if err := e.StopBrowser(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-d.done:
		case <-time.After(5 * time.Second):
			t.Fatal("Xvfb outlived its browser")
		}
		if err := e.StartBrowser(); err != nil {
			t.Fatal(err)
		}
	} else if d != nil {
		t.Fatal("a display without virtual mode")
	}

	// Cancelling returns promptly and frees the tab.
	cctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	if _, err := e.Ask(cctx, s, Fresh, "cancelled", 12*time.Second, nil); err == nil {
		t.Fatal("cancelled request succeeded")
	}
	a, err = ask(t, "fake", Fresh, "after cancel", nil)
	want(t, a, err, "after cancel")
}
