package media

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func or[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

// pollinations is the classic keyless image endpoint. It caches by address,
// so the seed is always sent. When full it asks to come back in 10 seconds
// (retry), which is done once.
func pollinations(base string, retry time.Duration) func(context.Context, Request) ([]byte, error) {
	return func(ctx context.Context, r Request) ([]byte, error) {
		q := url.Values{
			"width": {strconv.Itoa(or(r.Width, 1024))}, "height": {strconv.Itoa(or(r.Height, 1024))},
			"seed": {strconv.FormatInt(r.Seed, 10)}, "nologo": {"true"},
		}
		if r.Model != "" {
			q.Set("model", r.Model)
		}
		u := base + "/prompt/" + url.PathEscape(r.Prompt) + "?" + q.Encode()
		b, err := fetch(ctx, "GET", u, nil, nil)
		if errors.Is(err, ErrBusy) {
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(retry):
			}
			b, err = fetch(ctx, "GET", u, nil, nil)
		}
		return b, err
	}
}

const (
	cfAccount = "CLOUDFLARE_ACCOUNT_ID"
	cfKey     = "CLOUDFLARE_API_KEY|CLOUDFLARE_API_TOKEN"
	geminiKey = "GEMINI_API_KEY|GOOGLE_API_KEY"
)

// workersAI runs a Cloudflare model. Images come as base64 in JSON, speech
// as the audio itself.
func workersAI(base string) func(context.Context, Request) ([]byte, error) {
	return func(ctx context.Context, r Request) ([]byte, error) {
		model, body := or(r.Model, "@cf/black-forest-labs/flux-1-schnell"), map[string]any{"prompt": r.Prompt} // flux-1-schnell refuses a seed or a size
		if r.Kind == Speech {
			model, body = or(r.Model, "@cf/deepgram/aura-1"), map[string]any{"text": r.Prompt}
			if r.Voice != "" {
				body["speaker"] = r.Voice
			}
		}
		if r.Kind == Image && (or(r.Width, 1024) != 1024 || or(r.Height, 1024) != 1024) {
			return nil, errors.New("makes 1024x1024 pictures only")
		}
		if !strings.HasPrefix(model, "@cf/") || strings.ContainsAny(model, "?#") || strings.Contains(model, "..") {
			return nil, fmt.Errorf("bad model %q (want @cf/…)", model)
		}
		b, err := fetch(ctx, "POST", base+"/accounts/"+url.PathEscape(env(cfAccount))+"/ai/run/"+model,
			map[string]string{"Authorization": "Bearer " + env(cfKey)}, body)
		if err != nil || len(b) == 0 || b[0] != '{' {
			return b, err
		}
		var v struct{ Result struct{ Image, Audio string } }
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(or(v.Result.Image, v.Result.Audio))
	}
}

// geminiTTS reads text with a Gemini speech model.
func geminiTTS(base string) func(context.Context, Request) ([]byte, error) {
	return func(ctx context.Context, r Request) ([]byte, error) {
		var v struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						InlineData struct{ MimeType, Data string }
					}
				}
			}
		}
		err := fetchJSON(ctx, "POST", base+"/models/"+url.PathEscape(or(r.Model, "gemini-3.8-flash-lite-tts"))+":generateContent",
			map[string]string{"x-goog-api-key": env(geminiKey)},
			map[string]any{
				"contents": []any{map[string]any{"parts": []any{map[string]any{"text": r.Prompt}}}},
				"generationConfig": map[string]any{
					"responseModalities": []string{"AUDIO"},
					"speechConfig": map[string]any{"voiceConfig": map[string]any{
						"prebuiltVoiceConfig": map[string]any{"voiceName": or(r.Voice, "Kore")}}},
				},
			}, &v)
		if err != nil {
			return nil, err
		}
		for _, c := range v.Candidates {
			for _, p := range c.Content.Parts {
				if p.InlineData.Data == "" {
					continue
				}
				b, err := base64.StdEncoding.DecodeString(p.InlineData.Data)
				if err == nil && strings.HasPrefix(strings.ToLower(p.InlineData.MimeType), "audio/l16") {
					b = wav(b, 24000)
				}
				return b, err
			}
		}
		return nil, errors.New("no audio in the answer")
	}
}

// wav puts a header before 16-bit mono PCM.
func wav(pcm []byte, rate uint32) []byte {
	b := []byte("RIFF")
	b = binary.LittleEndian.AppendUint32(b, uint32(36+len(pcm)))
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*2)
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint16(b, 16)
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(pcm)))
	return append(b, pcm...)
}

// horde is the volunteer cluster AI Horde: submit, wait in the queue,
// collect. The public anonymous key works, behind everybody else. Volunteers
// come and go, so "impossible" counts only once it has lasted for grace.
func horde(base string, poll, grace time.Duration) func(context.Context, Request) ([]byte, error) {
	return func(ctx context.Context, r Request) ([]byte, error) {
		head := map[string]string{"apikey": or(env("AI_HORDE_API_KEY"), "0000000000"), "Client-Agent": "wrapi:1:unknown"}
		body := map[string]any{"prompt": r.Prompt, "r2": true, "params": map[string]any{
			"width": or(r.Width, 512) / 64 * 64, "height": or(r.Height, 512) / 64 * 64,
			"steps": 15, "n": 1, "seed": strconv.FormatInt(r.Seed, 10),
		}}
		if r.Model != "" {
			body["models"] = []string{r.Model}
		}
		var job struct{ ID string }
		if err := fetchJSON(ctx, "POST", base+"/generate/async", head, body, &job); err != nil {
			return nil, err
		}
		id := url.PathEscape(job.ID)
		// Give the volunteers' time back.
		drop := func() {
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_, _ = fetch(c, "DELETE", base+"/generate/status/"+id, head, nil)
		}
		var stuck time.Time // since when nobody can run it
		for {
			select {
			case <-ctx.Done():
				drop()
				return nil, fmt.Errorf("still queued, canceled: %w", ctx.Err())
			case <-time.After(poll):
			}
			var st struct {
				Done, Faulted bool
				IsPossible    *bool `json:"is_possible"`
			}
			if err := fetchJSON(ctx, "GET", base+"/generate/check/"+id, head, nil, &st); err != nil {
				if ctx.Err() != nil {
					continue // cancel the job above
				}
				return nil, err
			}
			if st.Faulted {
				return nil, errors.New("the job failed on the volunteer's side")
			}
			if !st.Done {
				switch {
				case st.IsPossible == nil || *st.IsPossible:
					stuck = time.Time{}
				case stuck.IsZero():
					stuck = time.Now()
				case time.Since(stuck) >= grace:
					drop()
					return nil, fmt.Errorf("no volunteer could run this request for %s", grace)
				}
				continue
			}
			var out struct{ Generations []struct{ Img string } }
			if err := fetchJSON(ctx, "GET", base+"/generate/status/"+id, head, nil, &out); err != nil {
				return nil, err
			}
			if len(out.Generations) == 0 {
				return nil, errors.New("finished without a picture")
			}
			if img := out.Generations[0].Img; !strings.HasPrefix(img, "https://") {
				return base64.StdEncoding.DecodeString(img)
			}
			return fetch(ctx, "GET", out.Generations[0].Img, nil, nil)
		}
	}
}
