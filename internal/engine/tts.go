package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"mime"
	"os"
	"strings"
	"time"

	"wrapi/internal/driver"

	pw "github.com/mxschmitt/playwright-go"
)

// ErrNoTTS is returned for a driver without a read-aloud spec.
var ErrNoTTS = errors.New("the driver has no read-aloud (tts) support")

// Speech is audio that a site's read-aloud button played.
type Speech struct {
	Audio   []byte `json:"-"`
	MIME    string `json:"mime"`
	Driver  string `json:"driver"`
	Capture string `json:"capture"`
	// Said is the answer the AI gave, the text that was read aloud.
	Said string `json:"said"`
	URL  string `json:"url"`
}

// ttsIdle is how long a MediaSource recording may go without new bytes
// after it began before it counts as complete.
const ttsIdle = 4 * time.Second

// ttsHookJS records what the page feeds its media elements: every chunk
// appended to a SourceBuffer, the first MIME type of a source buffer, and
// the src of a media element that plays. Playback is muted.
const ttsHookJS = `(re) => {
  if (!window.__wrapiTTS) {
    const st = window.__wrapiTTS = {chunks: [], mime: '', src: '', at: 0, ended: false};
    const add = MediaSource.prototype.addSourceBuffer;
    MediaSource.prototype.addSourceBuffer = function (m) { if (!st.mime) st.mime = m; return add.call(this, m); };
    const app = SourceBuffer.prototype.appendBuffer;
    SourceBuffer.prototype.appendBuffer = function (b) {
      try {
        const u = b instanceof ArrayBuffer ? new Uint8Array(b) : new Uint8Array(b.buffer, b.byteOffset, b.byteLength);
        st.chunks.push(u.slice()); st.at = Date.now();
      } catch (e) {}
      return app.call(this, b);
    };
    st.decoded = []; st.pcm = []; st.rate = 0; st.ctxs = 0; st.sources = 0;
    const AC = window.AudioContext || window.webkitAudioContext;
    if (AC) {
      const dec = AC.prototype.decodeAudioData;
      AC.prototype.decodeAudioData = function (b, ...rest) {
        try { st.decoded.push(new Uint8Array(b.slice(0))); st.at = Date.now(); } catch (e) {}
        return dec.call(this, b, ...rest);
      };
      const BS = window.AudioBufferSourceNode;
      const start = BS.prototype.start;
      BS.prototype.start = function (...a) {
        st.sources++;
        try { const ab = this.buffer; if (ab) { st.rate = ab.sampleRate; st.pcm.push(ab.getChannelData(0).slice()); st.at = Date.now(); } } catch (e) {}
        return start.apply(this, a);
      };
    }
    st.xhr = [];
    const keep = (url) => st.re && st.re.test(url);
    const open = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function (m, url, ...rest) { this.__wrapiURL = String(url); return open.call(this, m, url, ...rest); };
    const send = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.send = function (...a) {
      if (keep(this.__wrapiURL)) {
        const rec = {url: this.__wrapiURL, text: ''}; st.xhr.push(rec);
        const upd = () => { try { if (this.responseType === '' || this.responseType === 'text') { rec.text = this.responseText; st.at = Date.now(); } } catch (e) {} };
        this.addEventListener('progress', upd); this.addEventListener('readystatechange', upd);
      }
      return send.apply(this, a);
    };
    const fetch0 = window.fetch;
    window.fetch = async function (input, init) {
      const resp = await fetch0.call(this, input, init);
      const url = typeof input === 'string' ? input : (input && input.url) || '';
      if (keep(url) && resp.body) {
        const rec = {url, text: ''}; st.xhr.push(rec);
        (async () => { const rd = resp.clone().body.getReader(); const td = new TextDecoder();
          for (;;) { const {done, value} = await rd.read(); if (done) break; rec.text += td.decode(value, {stream: true}); st.at = Date.now(); } })().catch(() => {});
      }
      return resp;
    };
    const play = HTMLMediaElement.prototype.play;
    HTMLMediaElement.prototype.play = function () {
      this.muted = true;
      st.src = this.currentSrc || this.src || st.src;
      this.addEventListener('ended', () => { st.ended = true; }, {once: true});
      return play.call(this);
    };
  }
  Object.assign(window.__wrapiTTS, {chunks: [], decoded: [], pcm: [], xhr: [], mime: '', src: '', at: 0, ended: false, sources: 0, re: re ? new RegExp(re) : null});
  return true;
}`

// ttsTakeJS reports the MediaSource recording; with all set it also
// returns the bytes, base64-encoded.
const ttsTakeJS = `(all) => {
  const st = window.__wrapiTTS || {chunks: []};
  const n = st.chunks.reduce((a, c) => a + c.length, 0);
  const out = {n, mime: st.mime, src: st.src, ended: st.ended, idle: st.at ? Date.now() - st.at : 0, b64: '',
    xhr: (st.xhr || []).map(x => ({url: x.url, n: x.text.length, head: x.text.slice(0, 800)})),
    decoded: (st.decoded || []).length, pcm: (st.pcm || []).reduce((a, c) => a + c.length, 0), sources: st.sources || 0};
  if (all && n) {
    const buf = new Uint8Array(n); let o = 0;
    for (const c of st.chunks) { buf.set(c, o); o += c.length; }
    let s = '';
    for (let i = 0; i < buf.length; i += 0x8000) s += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
    out.b64 = btoa(s);
  }
  return out;
}`

// Speak has the AI of a one-shot session repeat text and returns the audio
// of its read-aloud button.
func (e *Engine) Speak(ctx context.Context, s *Session, text string, timeout time.Duration) (*Speech, error) {
	t := s.spec.TTS
	if t == nil || s.spec.API != nil {
		return nil, fmt.Errorf("%s: %w", s.spec.Label, ErrNoTTS)
	}
	if t.MaxChars > 0 && len([]rune(text)) > t.MaxChars {
		return nil, fmt.Errorf("%s reads at most %d characters at once", s.spec.Label, t.MaxChars)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var sp *Speech
	err := e.use(ctx, s, func(r *run) error {
		r.prompt = strings.ReplaceAll(t.Prompt, "{text}", text)
		a, err := r.ask(Fresh)
		if err != nil {
			return err
		}
		if sp, err = r.readAloud(t); err != nil {
			return err
		}
		sp.Said, sp.URL = a.Answer, a.URL
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sp, nil
}

// readAloud clicks the read-aloud button under the newest answer and
// catches the audio it plays.
func (r *run) readAloud(t *driver.TTSSpec) (*Speech, error) {
	debug := os.Getenv("WRAPI_TTS_DEBUG") != ""
	responses := make(chan pw.Response, 256)
	onResponse := func(resp pw.Response) {
		select {
		case responses <- resp:
		default:
		}
	}
	r.page.OnResponse(onResponse)
	defer r.page.RemoveListener("response", onResponse)
	if _, err := r.page.Evaluate(ttsHookJS, t.URLRE); err != nil {
		return nil, fmt.Errorf("%s: installing the audio hook: %w", r.spec.ID, err)
	}
	if err := r.clickTTS(t); err != nil {
		return nil, err
	}
	sp := &Speech{Driver: r.spec.ID, Capture: t.Capture}
	for {
		select {
		case <-r.ctx.Done():
			return nil, fmt.Errorf("%s: no read-aloud audio arrived: %w", r.spec.ID, r.ctx.Err())
		case resp := <-responses:
			ct, _ := resp.HeaderValue("content-type")
			if debug {
				log.Printf("tts %s: response %d %s %s", r.spec.ID, resp.Status(), ct, resp.URL())
			}
			if t.Capture != "response" || !ttsMatch(t, resp.URL(), ct) || resp.Status() >= 400 {
				continue
			}
			body, err := resp.Body()
			if err != nil || len(body) == 0 {
				log.Printf("tts %s: reading %s: %v", r.spec.ID, resp.URL(), err)
				continue
			}
			sp.Audio, sp.MIME = body, audioMIME(ct, t.MIME)
			return sp, nil
		case <-time.After(pollEvery):
			v, err := r.page.Evaluate(ttsTakeJS, false)
			if err != nil {
				continue
			}
			st, _ := v.(map[string]any)
			if debug {
				log.Printf("tts %s: xhr %v", r.spec.ID, st["xhr"])
			}
			if t.Capture != "mediasource" {
				continue
			}
			n, idle := toFloat(st["n"]), time.Duration(toFloat(st["idle"]))*time.Millisecond
			if debug {
				log.Printf("tts %s: mediasource %v bytes, idle %v, ended %v, src %v, decoded %v, pcm %v, sources %v", r.spec.ID, n, idle, st["ended"], st["src"], st["decoded"], st["pcm"], st["sources"])
			}
			if n == 0 || (st["ended"] != true && idle < ttsIdle) {
				continue
			}
			if v, err = r.page.Evaluate(ttsTakeJS, true); err != nil {
				return nil, fmt.Errorf("%s: reading the recording: %w", r.spec.ID, err)
			}
			st, _ = v.(map[string]any)
			b, err := base64.StdEncoding.DecodeString(toString(st["b64"]))
			if err != nil {
				return nil, fmt.Errorf("%s: decoding the recording: %w", r.spec.ID, err)
			}
			sp.Audio, sp.MIME = b, audioMIME(toString(st["mime"]), t.MIME)
			return sp, nil
		}
	}
}

// clickTTS opens the menu when there is one and clicks the read-aloud
// button of the newest answer.
func (r *run) clickTTS(t *driver.TTSSpec) error {
	click := func(sel string) error {
		loc := r.page.Locator(sel).Last()
		if t.Hidden {
			if err := loc.WaitFor(pw.LocatorWaitForOptions{State: pw.WaitForSelectorStateAttached, Timeout: pw.Float(ms(min(10*time.Second, r.remaining())))}); err != nil {
				return fmt.Errorf("%s: read-aloud control %q is not in the page: %w", r.spec.ID, sel, err)
			}
			return loc.DispatchEvent("click", nil)
		}
		if err := loc.WaitFor(pw.LocatorWaitForOptions{State: pw.WaitForSelectorStateVisible, Timeout: pw.Float(ms(min(10*time.Second, r.remaining())))}); err != nil {
			if dir := os.Getenv("WRAPI_TTS_DEBUG"); strings.HasPrefix(dir, "/") {
				if html, err := r.page.Content(); err == nil {
					_ = os.WriteFile(dir+"/tts-"+r.spec.ID+".html", []byte(html), 0o600)
				}
				if png, err := r.page.Screenshot(); err == nil {
					_ = os.WriteFile(dir+"/tts-"+r.spec.ID+".png", png, 0o600)
				}
			}
			return fmt.Errorf("%s: read-aloud control %q did not appear: %w", r.spec.ID, sel, err)
		}
		return loc.Click(pw.LocatorClickOptions{Timeout: pw.Float(5000)})
	}
	if t.Menu != "" {
		if err := click(t.Menu); err != nil {
			return err
		}
	}
	return click(t.Button)
}

// ttsMatch tells whether a response carries the read-aloud audio.
func ttsMatch(t *driver.TTSSpec, url, contentType string) bool {
	if t.URLMatch != nil {
		return t.URLMatch.MatchString(url)
	}
	return strings.HasPrefix(strings.ToLower(contentType), "audio/")
}

// audioMIME is the bare media type of ct, or fallback when ct says
// nothing useful.
func audioMIME(ct, fallback string) string {
	if mt, _, err := mime.ParseMediaType(ct); err == nil && (strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/")) {
		return mt
	}
	if fallback != "" {
		return fallback
	}
	return "application/octet-stream"
}
