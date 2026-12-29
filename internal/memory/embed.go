package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// Embedder turns texts into vectors of one model.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// EmbedOptions says where vectors come from.
type EmbedOptions struct {
	URL string // an OpenAI-compatible embeddings endpoint, or the root of an Ollama
	// Ollama is where a local Ollama is looked for when URL is empty; empty:
	// OllamaCPUAddress, then OllamaAddress.
	Ollama string
	Key    string // the bearer token of URL
	Model  string // the model; empty: WRAPI_EMBED_MODEL, or the first embedding model Ollama has
	// Client is used for the calls; nil means a client that waits.
	Client *http.Client
}

// OllamaAddress is where a local Ollama is expected.
const OllamaAddress = "http://127.0.0.1:11434"

// OllamaCPUAddress is where a second, CPU-only Ollama for embeddings is
// expected (szmelc-mem-embedder runs one). It goes first: an embedding model
// loaded on the GPU evicts the big model there, and loading that one again
// takes far longer than a small embedding does on the CPU.
const OllamaCPUAddress = "http://127.0.0.1:11435"

// localOllamas are the places to look, in order; tests put their own here.
var localOllamas = []string{OllamaCPUAddress, OllamaAddress}

// queryTimeout is how long a search waits for the vector of its query. An
// Ollama busy with another model queues the call until that one is done, which
// can take minutes; key words answer at once. It leaves time to load a small
// embedding model: qwen3-embedding:0.6b took 4.9 to 5.4 s from a hard disk,
// with a 17 GB model to evict or without, and 1.2 to 1.7 s from the page cache
// (Ollama 0.40.21, 2026-12-28). Ollama drops a load whose client has gone: a
// limit just short of the load wastes it, and the next search loads again.
const queryTimeout = 10 * time.Second

// embedBatch is how many texts go in one call.
const embedBatch = 16

// NewEmbedder finds something that can embed: the endpoint asked for
// (WRAPI_EMBED_URL, WRAPI_EMBED_MODEL, WRAPI_EMBED_KEY), or a local Ollama
// with an embedding model. It returns nil, with the reason, when there is
// none, and search goes on with key words alone.
func NewEmbedder(o EmbedOptions) (Embedder, string) {
	if o.URL == "" {
		o.URL = os.Getenv("WRAPI_EMBED_URL")
	}
	if o.Key == "" {
		o.Key = os.Getenv("WRAPI_EMBED_KEY")
	}
	if o.Model == "" {
		o.Model = os.Getenv("WRAPI_EMBED_MODEL")
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	if o.URL != "" {
		u, err := url.Parse(o.URL)
		switch {
		case err != nil || u.Host == "":
			return nil, fmt.Sprintf("WRAPI_EMBED_URL is not an address: %q", o.URL)
		case o.Model == "":
			return nil, "WRAPI_EMBED_URL is set but WRAPI_EMBED_MODEL is not: the endpoint has to be told its model"
		}
		switch root := u.Scheme + "://" + u.Host; {
		case u.Path == "" || u.Path == "/" || u.Path == "/api":
			return &ollama{base: root, model: o.Model, client: client}, ""
		case strings.HasSuffix(u.Path, "/api/embed"):
			return &ollama{base: root + strings.TrimSuffix(u.Path, "/api/embed"), model: o.Model, client: client}, ""
		case strings.HasSuffix(u.Path, "/embeddings"):
			return &openAI{url: o.URL, key: o.Key, model: o.Model, client: client}, ""
		}
		return &openAI{url: strings.TrimRight(o.URL, "/") + "/embeddings", key: o.Key, model: o.Model, client: client}, ""
	}

	// A local Ollama that has the model: the first one that does. Calls stay
	// with it: one that fails does not go on to the next, which would load the
	// model on the GPU after all.
	bases := localOllamas
	if o.Ollama != "" {
		bases = []string{o.Ollama}
	}
	why := ""
	for _, base := range bases {
		tags, err := ollamaTags(base, &http.Client{Timeout: 1500 * time.Millisecond})
		if err != nil {
			continue
		}
		model, missing := embedModel(tags, o.Model)
		if missing == "" {
			return &ollama{base: base, model: model, client: client}, ""
		}
		why = missing
	}
	if why == "" {
		why = "no embedding endpoint: WRAPI_EMBED_URL is unset and Ollama does not answer on " + strings.Join(bases, " or ")
	}
	return nil, why
}

// embedModel is the model to embed with, of those an Ollama has: the one asked
// for, or the first whose name says it embeds. Without one it says why.
func embedModel(tags map[string]bool, want string) (model, why string) {
	if want != "" {
		// Not pulled: Ollama would pull it on the first call, which can
		// take minutes; ask for it instead.
		base := strings.SplitN(want, ":", 2)[0]
		if !tags[want] && !tags[base] && !tags[base+":latest"] {
			return "", fmt.Sprintf("Ollama does not have %s: ollama pull %s, or set WRAPI_EMBED_MODEL", want, want)
		}
		return want, ""
	}
	names := make([]string, 0, len(tags))
	for name := range tags {
		names = append(names, name)
	}
	sort.Strings(names)
	// The best known names first.
	for _, part := range []string{"embed", "bge", "nomic", "e5"} {
		for _, name := range names {
			if strings.Contains(name, part) {
				return name, ""
			}
		}
	}
	return "", "Ollama has no embedding model: ollama pull nomic-embed-text, or set WRAPI_EMBED_MODEL"
}

type ollama struct {
	base, model string
	client      *http.Client
}

func (o *ollama) Model() string { return o.model }

func (o *ollama) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out [][]float32
	for start := 0; start < len(texts); start += embedBatch {
		end := min(start+embedBatch, len(texts))
		body, _ := json.Marshal(map[string]any{"model": o.model, "input": texts[start:end]})
		var r struct {
			Embeddings [][]float32 `json:"embeddings"`
			Error      string      `json:"error"`
		}
		if err := postJSON(ctx, o.client, o.base+"/api/embed", "", body, &r); err != nil {
			return nil, err
		}
		if r.Error != "" {
			return nil, fmt.Errorf("ollama: %s", r.Error)
		}
		if len(r.Embeddings) != end-start {
			return nil, fmt.Errorf("ollama: %d vectors for %d texts", len(r.Embeddings), end-start)
		}
		out = append(out, r.Embeddings...)
	}
	return out, nil
}

type openAI struct {
	url, key, model string
	client          *http.Client
}

func (o *openAI) Model() string { return o.model }

func (o *openAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out [][]float32
	for start := 0; start < len(texts); start += embedBatch {
		end := min(start+embedBatch, len(texts))
		body, _ := json.Marshal(map[string]any{"model": o.model, "input": texts[start:end]})
		var r struct {
			Data []struct {
				Embedding []float32 `json:"embedding"`
				Index     int       `json:"index"`
			} `json:"data"`
			Error *struct{ Message string } `json:"error"`
		}
		if err := postJSON(ctx, o.client, o.url, o.key, body, &r); err != nil {
			return nil, err
		}
		if r.Error != nil {
			return nil, fmt.Errorf("%s: %s", o.url, r.Error.Message)
		}
		if len(r.Data) != end-start {
			return nil, fmt.Errorf("%s: %d vectors for %d texts", o.url, len(r.Data), end-start)
		}
		sort.Slice(r.Data, func(i, j int) bool { return r.Data[i].Index < r.Data[j].Index })
		for _, d := range r.Data {
			out = append(out, d.Embedding)
		}
	}
	return out, nil
}

// ollamaTags is what models an Ollama has, by name.
func ollamaTags(base string, client *http.Client) (map[string]bool, error) {
	resp, err := client.Get(base + "/api/tags")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, m := range r.Models {
		names[m.Name] = true
	}
	return names, nil
}

func postJSON(ctx context.Context, client *http.Client, url, key string, body []byte, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("%s: %s: %s", url, resp.Status, strings.TrimSpace(string(text)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(v)
}

// vectorKey names a vector in the cache: the model and the text together.
func vectorKey(model, text string) string {
	return hash(model + "\x00" + text)[:32]
}

// cosine is the cosine similarity of two vectors; 0 when either is empty.
func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
