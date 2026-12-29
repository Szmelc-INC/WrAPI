// Package driver defines the declarative site specs that teach the engine
// how to talk to an AI on a real web page: where to type, how to submit,
// how to read the streaming answer back, and how to harvest sources.
//
// A driver is a JSON file in the drivers/ directory. Everything the engine
// does is driven by these specs — adding a new site means dropping in a
// new JSON file, no recompilation.
package driver

import "regexp"

// StartSpec describes how a fresh conversation begins.
type StartSpec struct {
	// Strategy: "url" puts the prompt in the start URL (search-style sites);
	// "input" loads the page, optionally clicks OpenButton, then types the
	// prompt into the composer.
	Strategy string `json:"strategy"` // url | input
	// URL is the start page; {prompt} and {hl} are substituted. For the
	// "input" strategy it is just the page to open.
	URL string `json:"url"`
	// OpenSelector (input strategy) is clicked after load before typing,
	// e.g. the button that opens the AI chat.
	OpenSelector string `json:"open_selector,omitempty"`
	// WaitSelector must become visible before the engine proceeds.
	WaitSelector string `json:"wait_selector"`
	// Reload (input strategy) loads URL for every fresh conversation, for
	// sites that start a new one there. Without it the chat that is open is
	// used as it is.
	Reload bool `json:"reload,omitempty"`
}

// FollowupSpec describes the conversation composer.
type FollowupSpec struct {
	InputSelector string `json:"input_selector"`
	// InputMode: "fill" uses Playwright fill (inputs + contenteditable),
	// "insert" focuses and inserts whole lines (rich editors), "type" sends
	// single key presses (editors that need them). The last two turn line
	// breaks into Shift+Enter.
	InputMode string `json:"input_mode,omitempty"` // fill | insert | type
	// SendButton is the fallback submit button when Enter does not submit.
	SendButton string `json:"send_button,omitempty"`
	// FocusClick clicks the composer before typing (mirrors a human).
	FocusClick bool `json:"focus_click"`
	// MaxChars is the longest message the composer takes, in UTF-16 units
	// (0: unknown). Sites tend to cut longer ones silently.
	MaxChars int `json:"max_chars,omitempty"`
}

// CleanupSpec strips boilerplate from the extracted answer.
type CleanupSpec struct {
	// StripPrefix removes a leading echo of the prompt
	// ("{prompt}" placeholder substituted). With more than the bare
	// placeholder, the same echo as the last line goes too.
	StripPrefix string `json:"strip_prefix,omitempty"`
	// StripSuffixContains truncates everything from this marker onwards.
	StripSuffixContains string `json:"strip_suffix_contains,omitempty"`
}

// APIKinds are the wire protocols an api driver can speak.
var APIKinds = []string{"jimmy", "openai", KindWrapper}

// KindWrapper is the api.kind of a driver whose answers come from an action
// of a wrapper (package wrapper); api.url is "wrapper:ID/ACTION".
const KindWrapper = "wrapper"

// APISpec makes a driver talk to a plain HTTP chat API instead of a web
// page: no browser, no selectors. The engine keeps the conversation and
// sends all of it with every prompt.
type APISpec struct {
	// Kind names the wire protocol. "jimmy": POST {messages, chatOptions}
	// and read back plain text with a trailing <|stats|>…<|/stats|> block.
	// "openai": any OpenAI-compatible API; URL is its base (…/v1) and the
	// prompts go to URL/chat/completions. "wrapper": an action of a wrapper
	// (`wrapi wrap`), any program, HTTP request or page script.
	Kind string `json:"kind"`
	// URL is the endpoint the prompts go to. ${NAME} and ${NAME:-default}
	// take values from the environment when a prompt goes out.
	URL string `json:"url"`
	// Home is the page people know the AI by; it goes into answers as
	// their URL.
	Home string `json:"home,omitempty"`
	// Model is the model the API should use.
	Model        string `json:"model,omitempty"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	TopK         int    `json:"top_k,omitempty"`
	// Concurrency is how many requests may be out at once over all
	// sessions of the driver (default 4): free APIs are shared.
	Concurrency int `json:"concurrency,omitempty"`
	// MinIntervalMS is the least time between the starts of two requests of
	// the driver, retries and all sessions included (0: none), for APIs that
	// limit or ban an address by its request rate.
	MinIntervalMS int `json:"min_interval_ms,omitempty"`
	// Headers go with every request (origin, referer, user agent).
	Headers map[string]string `json:"headers,omitempty"`
	// KeyEnv names the environment variable that holds the API key, never
	// the key itself; "A|B" takes the first one that is set. The key goes
	// out as "Authorization: Bearer KEY". Empty: the API takes no key.
	KeyEnv string `json:"key_env,omitempty"`
	// Params are extra fields of every request body (temperature,
	// max_tokens, reasoning_effort, …); messages, model and stream are set
	// by WRAPI.
	Params map[string]any `json:"params,omitempty"`
	// NoStream asks for whole answers even when the client streams.
	NoStream bool `json:"no_stream,omitempty"`
	// Layer names the Szmelc routing layer behind URL ("szmelc-router"):
	// a request that already passed through it is refused at once instead
	// of going round in a loop, and the driver is not listed to it.
	Layer string `json:"layer,omitempty"`
	// GPU marks a model on the local GPU (ollama): it is refused with
	// "gpu quiet" while the quiet gate ($XDG_RUNTIME_DIR/gpu-gate.json) is
	// closed, and nothing goes out.
	GPU bool `json:"gpu,omitempty"`
	// ContextTokens is the context window the API serves the model with, in
	// tokens (0: unknown). followup.max_chars and max_context come from it
	// unless the spec sets them, and a conversation that no longer fits is
	// refused: Ollama would cut its beginning off without a word.
	ContextTokens int `json:"context_tokens,omitempty"`
}

// charsPerToken is a careful estimate: English has about 4 characters a
// token, code and other languages about 3.
const charsPerToken = 3

// WindowChars is about how many characters the context window holds
// (0: unknown).
func (a *APISpec) WindowChars() int { return a.ContextTokens * charsPerToken }

// TTSCaptures are the ways a read-aloud button's audio can be caught.
var TTSCaptures = []string{"response", "mediasource"}

// TTSSpec teaches the engine to use a site's read-aloud button as a speech
// synthesizer: the AI is asked to repeat the text, the button under its
// answer is clicked, and the audio it plays is caught on its way in.
type TTSSpec struct {
	// Prompt asks the AI to repeat the text word for word; {text} is
	// substituted (default: DefaultTTSPrompt).
	Prompt string `json:"prompt,omitempty"`
	// Menu, when set, is clicked first: it opens the menu that holds Button.
	Menu string `json:"menu,omitempty"`
	// Button is the read-aloud control; the last visible match (the newest
	// answer) is clicked.
	Button string `json:"button"`
	// Capture: "response" takes the body of the network response whose URL
	// matches URLRE (any audio/* response when empty); "mediasource" records
	// the bytes the page appends to a MediaSource.
	Capture string `json:"capture"`
	URLRE   string `json:"url_re,omitempty"`
	// URLMatch is URLRE, compiled (nil: any audio response).
	URLMatch *regexp.Regexp `json:"-"`
	// MIME is the content type to report when the site does not send a
	// usable one (e.g. "audio/mpeg").
	MIME string `json:"mime,omitempty"`
	// MaxChars is the longest text one read-aloud takes (0: no limit known).
	MaxChars int `json:"max_chars,omitempty"`
}

// DefaultTTSPrompt makes the AI echo the text that is to be read aloud.
const DefaultTTSPrompt = "Repeat the text between the markers exactly, word for word, in its own language. " +
	"Reply with that text only: no quotes, no markers, no comments.\n<<<\n{text}\n>>>"

// Spec is one complete site driver.
type Spec struct {
	// Wrapped marks the driver of a wrapper (package wrapper), which may come
	// and go while the server runs.
	Wrapped bool   `json:"-"`
	ID      string `json:"id"`
	Label   string `json:"label"`

	// API, when set, replaces the browser: the fields that describe a web
	// page (start, followup selectors, the scripts) are not used.
	API *APISpec `json:"api,omitempty"`

	Start        StartSpec    `json:"start"`
	Followup     FollowupSpec `json:"followup"`
	BlockedOnURL string       `json:"blocked_on_url,omitempty"` // /sorry/ style wall marker
	// BlockedSelector is visible only while the site shows a bot check in
	// place of its page (the URL stays the same).
	BlockedSelector string `json:"blocked_selector,omitempty"`
	LoginURL        string `json:"login_url,omitempty"`  // where a human logs in once
	LoginHint       string `json:"login_hint,omitempty"` // shown by `wrapi login`
	// LoggedOutSelector is visible only while a human has to do something
	// first: log in, or accept the site's terms.
	LoggedOutSelector string `json:"logged_out_selector,omitempty"`
	// LimitSelector is visible only once a usage limit is reached.
	LimitSelector string `json:"limit_selector,omitempty"`
	// LimitAfterAnswer: LimitSelector already shows with the last answer the
	// limit allows, outside of its text, so an answer under it counts.
	LimitAfterAnswer bool `json:"limit_after_answer,omitempty"`
	// UnavailableRE matches answers that are really a notice of the site
	// ("the model is starting"), not text of the AI.
	UnavailableRE string `json:"unavailable_re,omitempty"`
	// Unavailable is UnavailableRE, compiled (nil: none).
	Unavailable *regexp.Regexp `json:"-"`
	// DeclinedRE matches answers in which the AI declined this one prompt
	// (Google AI Mode showing web results instead); another site may answer it.
	DeclinedRE string `json:"declined_re,omitempty"`
	// Declined is DeclinedRE, compiled (nil: none).
	Declined *regexp.Regexp `json:"-"`
	// FullRE matches answers in which the site says that the conversation
	// is too long to go on; short answers are also checked against a
	// pattern common to all sites.
	FullRE string `json:"full_re,omitempty"`
	// Full is FullRE, compiled (nil: none).
	Full *regexp.Regexp `json:"-"`
	// MaxTurns is how many messages a conversation takes before its answers
	// get worse (0: no such limit). Agents begin a new one after this many,
	// with a hand-over.
	MaxTurns int `json:"max_turns,omitempty"`
	// MaxContext is how many characters, prompts and answers together, a
	// conversation carries before its answers get worse (0: the default of
	// agents and chains). They begin a new one before a message would go
	// past it.
	MaxContext int `json:"max_context,omitempty"`
	// Opener is a short first message for sites that treat a long one as a
	// web search; `wrapi agent` sends it before the task.
	Opener string `json:"opener,omitempty"`
	// TimeoutS is this driver's default request timeout in seconds (0: the
	// server default). Slow sites set it so a request without timeout_s is
	// not cut at the server-wide default while the answer is still coming.
	// Without it a GPU driver gets GPUTimeoutS: see DefaultTimeoutS.
	TimeoutS int `json:"timeout_s,omitempty"`
	// GuardJS (() => bool) must confirm that the AI conversation is the open
	// one before anything is typed or sent.
	GuardJS string `json:"guard_js,omitempty"`
	// StayOn are the only hosts (with their subdomains) the tab may open, for
	// sites whose ads redirect the whole tab; empty: any.
	StayOn []string `json:"stay_on,omitempty"`
	// SingleTab makes all sessions share one tab, for sites that allow only
	// one at a time.
	SingleTab bool `json:"single_tab,omitempty"`

	// TTS, when set, lets `wrapi tts` and POST /v1/audio/speech use the
	// site's read-aloud button.
	TTS *TTSSpec `json:"tts,omitempty"`

	// Auto lets the driver "auto" choose the site; nil: it never does.
	Auto *AutoSpec `json:"auto,omitempty"`
	// StablePolls is how many polls (every 500 ms) without growth end an
	// answer that has no complete flag (default 3).
	StablePolls   int         `json:"stable_polls,omitempty"`
	ConsentJS     string      `json:"consent_js,omitempty"`    // click-through popups/consent
	StateJS       string      `json:"state_js"`                // () => {ready, text, complete, busy, turn}
	TurnCountJS   string      `json:"turn_count_js,omitempty"` // () => number
	PaneTextJS    string      `json:"pane_text_js,omitempty"`  // () => string (submit signal)
	ExtractJS     string      `json:"extract_js"`              // () => {answer, sources[], turns}
	Cleanup       CleanupSpec `json:"cleanup"`
	ResolveGoto   bool        `json:"resolve_goto_links,omitempty"` // decrypt /goto?url= links
	StreamMinText int         `json:"stream_min_text,omitempty"`    // min chars before stream starts (default 50)
}

// GPUTimeoutS is the default request timeout of a driver on the local GPU, in
// seconds. Ollama holds one model at a time, so an ask may first wait for the
// answer another program is generating (2m40s seen), then for its own model to
// load, and only then for its own answer.
const GPUTimeoutS = 600

// DefaultTimeoutS is the driver's default request timeout in seconds:
// timeout_s, else GPUTimeoutS for a local GPU model, else 0 (the server's).
func (s *Spec) DefaultTimeoutS() int {
	if s.TimeoutS <= 0 && s.API != nil && s.API.GPU {
		return GPUTimeoutS
	}
	return s.TimeoutS
}
