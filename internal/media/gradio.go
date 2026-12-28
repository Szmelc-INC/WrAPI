package media

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// space is a public Hugging Face Space driven over Gradio's queue. The
// plainer /call API is not used: it reports every failure, a used-up quota
// included, as "null".
type space struct {
	Base string // https://owner-name.hf.space
	API  string // the api_name of the function
	Args func(r Request) []any
}

// hfToken raises the ZeroGPU allowance from the anonymous one to the
// account's. The Space's own code can read it, so it has a variable of its
// own instead of the usual HF_TOKEN: setting it is a deliberate choice.
const hfToken = "WRAPI_HF_TOKEN"

func (s space) make(ctx context.Context, r Request) ([]byte, error) {
	head := map[string]string{}
	if t := os.Getenv(hfToken); t != "" {
		head["Authorization"] = "Bearer " + t
	}
	var conf struct {
		Prefix string `json:"api_prefix"`
		Deps   []struct {
			ID  int `json:"id"`
			API any `json:"api_name"` // a string, or false
		} `json:"dependencies"`
	}
	if err := fetchJSON(ctx, "GET", s.Base+"/config", head, nil, &conf); err != nil {
		return nil, err
	}
	fn := -1
	for _, d := range conf.Deps {
		if d.API == s.API {
			fn = d.ID
			break
		}
	}
	if fn < 0 {
		return nil, fmt.Errorf("the Space no longer has %q", s.API)
	}
	base := s.Base + conf.Prefix
	session := fmt.Sprintf("wrapi%d", randomSeed())
	if _, err := fetch(ctx, "POST", base+"/queue/join", head, map[string]any{
		"data": s.Args(r), "fn_index": fn, "session_hash": session,
	}); err != nil {
		return nil, err
	}
	path, err := await(ctx, base+"/queue/data?session_hash="+session, head)
	if err != nil {
		return nil, err
	}
	// Built from the path, not taken from the answer's url: the file can only
	// come from the Space itself.
	return fetch(ctx, "GET", base+"/file="+(&url.URL{Path: path}).EscapedPath(), head, nil)
}

// await reads the event stream until the job ends and returns the path of
// the first file in its output.
func await(ctx context.Context, u string, head map[string]string) (string, error) {
	resp, err := send(ctx, "GET", u, head, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var ev struct {
			Msg     string
			Success bool
			Title   string
			Message string
			Output  struct {
				Data  []any
				Error any
			}
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Msg {
		case "process_completed":
			if !ev.Success {
				msg := errorText([]byte(fmt.Sprint(ev.Output.Error)))
				if ev.Output.Error == nil {
					msg = "the Space failed without a reason"
				}
				if strings.Contains(strings.ToLower(ev.Title+" "+msg), "quota") {
					return "", fmt.Errorf("%w (%s)", ErrQuota, msg)
				}
				return "", errors.New(msg)
			}
			if p := filePath(ev.Output.Data); p != "" {
				return p, nil
			}
			return "", errors.New("the Space returned no file")
		case "queue_full":
			return "", errors.New("the Space's queue is full")
		case "unexpected_error":
			return "", errors.New(errorText([]byte(ev.Message)))
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("the Space closed the stream early")
}

// filePath finds the first file path in a Gradio output, however deep.
func filePath(v any) string {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			if p := filePath(e); p != "" {
				return p
			}
		}
	case map[string]any:
		if p, ok := v["path"].(string); ok && p != "" {
			return p
		}
		for _, k := range []string{"video", "image", "value"} {
			if p := filePath(v[k]); p != "" {
				return p
			}
		}
	}
	return ""
}
