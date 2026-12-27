# Read aloud (text to speech)

`wrapi tts "Cześć, to test syntezy mowy." -o out.mp3` and
`POST /v1/audio/speech` turn the read-aloud button of a web AI into a speech
synthesizer. The engine opens a fresh conversation, asks the AI to repeat
the text word for word (driver field `tts.prompt`), clicks the read-aloud
control under the answer (`tts.menu`, then `tts.button`) and catches the
audio the page plays:

- `capture: "mediasource"` records every chunk the page appends to a
  MediaSource `SourceBuffer` and stops when the media element ends, or when
  no bytes came for 4 s.
- `capture: "response"` takes the body of the first network response whose
  URL matches `tts.url_re` (any `audio/*` response when it is empty).

Playback is muted. The audio comes back as the site sends it and is
converted with ffmpeg when another `response_format` is asked for (`native`
skips that). With no driver named, every driver with a `tts` block is tried,
pool order first, then the next one on failure. Set `WRAPI_TTS_DEBUG=1` on
`wrapi serve` to log responses and the recording while you write a `tts`
block; set it to an absolute directory to also dump the page HTML and a
screenshot there when a control does not appear.

The AI may change the text: what it said is what gets read. Short, plain
text works best.

## Sites

Checked live on 2026-12-27 (WRAPI 0.22, Linux, Xvfb). "Draft" marks claims
from a web-AI survey that were not checked.

| site | read-aloud for guests | logged in | WRAPI driver | how the audio arrives | control |
| --- | --- | --- | --- | --- | --- |
| Gemini (`gemini.google.com`) | no: the answer's menu has no Listen; a hidden top-bar `Listen` opens a speech channel that closes without audio | yes, **works** | `gemini` (`tts` block) | MediaSource, MP3 24 kHz mono, about 64 kbit/s | answer menu `button[aria-label="Show more options"]` → menu item "Listen" |
| ChatGPT (`chatgpt.com`) | no: answer actions are only copy, good, bad, share | not checked (draft: "Read aloud", server-side audio) | none yet | draft: network audio | draft: "Read aloud" in the answer actions |
| Microsoft Copilot | the driver needs a login | not checked (draft: "Read aloud") | none yet | draft: network audio | draft: "Read aloud" |
| Grok, Mistral Le Chat, Qwen, Kimi, Duck.ai, HuggingChat, Perplexity, You.com, Doubao, MiniMax | the drivers need a login | not checked | none | | |
| Lumo, LongCat | no read-aloud control | n/a | none | | |
| DeepSeek, Meta AI | draft: no per-answer read-aloud on the web | | none | | |
| Pi (`pi.ai`) | draft: guest voice playback, English first | | no driver | | |

Gemini needs a logged-in profile: `wrapi login gemini` once in the profile
`wrapi serve` uses.
