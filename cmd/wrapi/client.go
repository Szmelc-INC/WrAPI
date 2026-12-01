package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wrapi/internal/engine"
)

// --- HTTP ---

// request performs an API call; the caller closes the body. Error statuses
// become errors carrying the server's message.
func (x *cli) request(method, path string, body any) (*http.Response, error) {
	return x.requestCtx(context.Background(), method, path, body)
}

// apiError is an error status of the server.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func (x *cli) requestCtx(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+x.addr+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if x.token != "" {
		req.Header.Set("Authorization", "Bearer "+x.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w (is the server running? `wrapi serve` or `wrapi start`)", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(raw))
		}
		return nil, &apiError{resp.StatusCode, e.Error}
	}
	return resp, nil
}

func (x *cli) call(method, path string, body, out any) error {
	return x.callCtx(context.Background(), method, path, body, out)
}

func (x *cli) callCtx(ctx context.Context, method, path string, body, out any) error {
	resp, err := x.requestCtx(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (x *cli) get(path string, out any) error        { return x.call("GET", path, nil, out) }
func (x *cli) post(path string, body, out any) error { return x.call("POST", path, body, out) }

// reachable reports whether a server answers at all.
func (x *cli) reachable() bool {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get("http://" + x.addr + "/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

type apiAnswer struct {
	Answer  string          `json:"answer"`
	Sources []engine.Source `json:"sources"`
	URL     string          `json:"url,omitempty"`
	Session string          `json:"session"`
	Driver  string          `json:"driver,omitempty"`
	Mode    string          `json:"mode"`
	Partial bool            `json:"partial,omitempty"`
	Elapsed int64           `json:"elapsed_ms"`
	Error   string          `json:"error,omitempty"`
}

// --- current session ---

// stateFilePath is where `wrapi say` remembers the current session id.
func stateFilePath() string {
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "wrapi", "session")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "wrapi", "session")
}

func loadCurrentSession() string {
	b, _ := os.ReadFile(stateFilePath())
	if s := strings.TrimSpace(string(b)); s != "" {
		return s
	}
	return "default"
}

func saveCurrentSession(id string) {
	_ = os.MkdirAll(filepath.Dir(stateFilePath()), 0o700)
	_ = os.WriteFile(stateFilePath(), []byte(id), 0o600)
}

// --- ask / say ---

func promptText(args []string) (string, error) {
	if len(args) == 1 && args[0] == "-" {
		b, err := io.ReadAll(os.Stdin)
		return strings.TrimSpace(string(b)), err
	}
	return strings.TrimSpace(strings.Join(args, " ")), nil
}

func askCmd(x *cli) error { return x.prompt(false) }
func sayCmd(x *cli) error { return x.prompt(true) }

func (x *cli) prompt(say bool) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (say: default is the current one)")
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	sources := x.fs.Bool("sources", false, "print sources too")
	timeout := x.fs.Int("timeout", 0, "request timeout in `seconds`")
	if err := x.parse(); err != nil {
		return err
	}
	text, err := promptText(x.args)
	if err != nil {
		return err
	}
	if text == "" {
		return usageError("usage: wrapi " + x.cmd.name + " PROMPT")
	}
	body := map[string]any{"prompt": text, "driver": *drv, "session": *session, "timeout_s": *timeout}
	path := "/v1/ask"
	switch {
	case say:
		path = "/v1/say"
		if *session == "" {
			// Each site keeps its own running conversation.
			body["session"] = loadCurrentSession()
			if *drv != "" {
				body["session"] = "say-" + *drv
			}
		}
	case *session == "":
		body["ephemeral"] = true
	}
	var out apiAnswer
	if err := x.post(path, body, &out); err != nil {
		return err
	}
	if say && *session == "" && *drv == "" {
		saveCurrentSession(out.Session)
	}
	if x.json {
		return printJSON(out)
	}
	fmt.Println(out.Answer)
	if out.Partial {
		fmt.Fprintln(os.Stderr, "wrapi: the timeout cut this answer short")
	}
	if *sources {
		var rows [][]string
		for _, s := range out.Sources {
			name := s.Site
			if name == "" {
				name = s.Title
			}
			rows = append(rows, []string{"  " + paint(cAcc, name), paint(cURL, s.URL)})
		}
		table(os.Stdout, nil, rows)
	}
	return nil
}

// --- conversations ---

func newCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	if err := x.parse(); err != nil {
		return err
	}
	var out struct {
		Session string `json:"session"`
		Driver  string `json:"driver"`
	}
	id := fmt.Sprintf("s%d", time.Now().Unix())
	if err := x.post("/v1/sessions", map[string]any{"id": id, "driver": *drv}, &out); err != nil {
		return err
	}
	saveCurrentSession(out.Session)
	return x.done(out, out.Session)
}

func clearCmd(x *cli) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (default: the current one)")
	if err := x.parse(); err != nil {
		return err
	}
	id := *session
	if id == "" {
		id = loadCurrentSession()
	}
	if err := x.post("/v1/reset?session="+url.QueryEscape(id), nil, nil); err != nil {
		return err
	}
	return x.done(map[string]any{"cleared": id}, "cleared session "+id)
}

type sessionInfo struct {
	ID      string `json:"id"`
	Driver  string `json:"driver"`
	Turns   int    `json:"turns"`
	URL     string `json:"url"`
	Created string `json:"created"`
}

func (x *cli) sessions() ([]sessionInfo, error) {
	var out struct {
		Sessions []sessionInfo `json:"sessions"`
	}
	err := x.get("/v1/sessions", &out)
	return out.Sessions, err
}

func sessionsCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	list, err := x.sessions()
	if err != nil {
		return err
	}
	cur := loadCurrentSession()
	if x.json {
		return printJSON(map[string]any{"current": cur, "sessions": list})
	}
	var rows [][]string
	for _, s := range list {
		mark := " "
		if s.ID == cur {
			mark = paint(cAccB, "*")
		}
		created, _ := time.Parse(time.RFC3339, s.Created)
		rows = append(rows, []string{mark, s.ID, s.Driver, fmt.Sprint(s.Turns), humanTime(created)})
	}
	table(os.Stdout, []string{" ", "SESSION", "DRIVER", "TURNS", "CREATED"}, rows)
	return nil
}

func rmCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	if len(x.args) != 1 {
		return usageError("usage: wrapi rm SESSION_ID")
	}
	if err := x.call("DELETE", "/v1/sessions?id="+url.QueryEscape(x.arg(0)), nil, nil); err != nil {
		return err
	}
	return x.done(map[string]any{"deleted": x.arg(0)}, "deleted session "+x.arg(0))
}

// --- drivers / login / browser / window ---

func driversCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	var out struct {
		Data []struct {
			ID    string `json:"id"`
			Wrapi struct {
				Label    string `json:"label"`
				Default  bool   `json:"default"`
				LoginURL string `json:"login_url"`
			} `json:"wrapi"`
		} `json:"data"`
	}
	if err := x.get("/v1/models", &out); err != nil {
		return err
	}
	if x.json {
		return printJSON(out.Data)
	}
	var rows [][]string
	for _, m := range out.Data {
		mark := " "
		if m.Wrapi.Default {
			mark = paint(cAccB, "*")
		}
		login := paint(cDim, "no login")
		if m.Wrapi.LoginURL != "" {
			login = "wrapi login " + m.ID
		}
		rows = append(rows, []string{mark, paint(cAcc, m.ID), m.Wrapi.Label, login})
	}
	table(os.Stdout, []string{" ", "DRIVER", "SITE", "LOGIN"}, rows)
	return nil
}

func loginCmd(x *cli) error {
	x.client()
	wait := x.fs.Duration("wait", 2*time.Minute, "how long to wait for the login (0: do not wait)")
	qr := x.fs.String("qr", "", "save a screenshot of the login page (QR code) to this `file`")
	if err := x.parse(); err != nil {
		return err
	}
	if len(x.args) != 1 {
		return usageError("usage: wrapi login DRIVER   (see wrapi drivers)")
	}
	type result struct {
		Status   string `json:"status"`
		LoggedIn bool   `json:"logged_in"`
		Session  string `json:"session"`
		Hint     string `json:"hint"`
	}
	var out result
	body := map[string]any{"driver": x.arg(0)}
	if err := x.post("/v1/login", body, &out); err != nil {
		return err
	}
	if !out.LoggedIn {
		fmt.Fprintln(os.Stderr, out.Hint)
	}
	for deadline := time.Now().Add(*wait); !out.LoggedIn; {
		// The QR code rotates: keep the saved one fresh.
		if *qr != "" {
			if err := x.download("/v1/screenshot?session="+url.QueryEscape(out.Session), *qr); err != nil {
				return err
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(3 * time.Second)
		if err := x.post("/v1/login", body, &out); err != nil {
			return err
		}
	}
	if !out.LoggedIn && *wait > 0 {
		return fmt.Errorf("no login within %s", *wait)
	}
	return x.done(out, out.Status)
}

func (x *cli) download(path, file string) error {
	resp, err := x.request("GET", path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o600)
}

func browserCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	var out struct {
		State   string `json:"state"`
		Profile string `json:"profile"`
		Path    string `json:"path"`
	}
	var err error
	switch verb := x.arg(0); verb {
	case "", "status":
		err = x.get("/v1/browser", &out)
	case "start", "stop", "restart":
		err = x.post("/v1/browser", map[string]any{"action": verb}, &out)
	default:
		return usageError("usage: wrapi browser [status|start|stop|restart]")
	}
	if err != nil {
		return err
	}
	return x.done(out, fmt.Sprintf("%s  profile %s  %s", paint(cAccB, out.State), out.Profile, paint(cDim, out.Path)))
}

type windowState struct {
	Present   bool   `json:"present"`
	Error     string `json:"error,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Display   string `json:"display,omitempty"`
	Workspace int    `json:"workspace,omitempty"`
	Floating  bool   `json:"floating,omitempty"`
	At        []int  `json:"at,omitempty"`
	Size      []int  `json:"size,omitempty"`
}

func (w windowState) String() string {
	if w.Mode == engine.ModeVirtual {
		return strings.TrimSpace("none (virtual display " + w.Display + ")")
	}
	if w.Mode == engine.ModeHeadless {
		return "none (headless)"
	}
	if !w.Present {
		return "not found (" + w.Error + ")"
	}
	s := fmt.Sprintf("mode=%s workspace=%d floating=%v", w.Mode, w.Workspace, w.Floating)
	if len(w.At) == 2 && len(w.Size) == 2 {
		s += fmt.Sprintf(" at=%d,%d size=%dx%d", w.At[0], w.At[1], w.Size[0], w.Size[1])
	}
	return s
}

func windowCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	var out windowState
	var err error
	if mode := x.arg(0); mode == "" {
		err = x.get("/v1/window", &out)
	} else {
		err = x.post("/v1/window", map[string]any{"mode": mode}, &out)
	}
	if err != nil {
		return err
	}
	return x.done(out, out.String())
}

// --- service ---

func statusCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	service := unitState()
	var health struct {
		Status  string `json:"status"`
		Browser string `json:"browser"`
		Profile string `json:"profile"`
		Model   string `json:"model"`
		Mode    string `json:"mode"`
		PID     int    `json:"pid"`
		Uptime  int64  `json:"uptime_s"`
	}
	herr := x.get("/health", &health)
	var win windowState
	var list []sessionInfo
	if herr == nil {
		_ = x.get("/v1/window", &win)
		list, _ = x.sessions()
	}
	if x.json {
		v := map[string]any{"service": service, "current_session": loadCurrentSession()}
		if herr != nil {
			v["error"] = herr.Error()
		} else {
			v["server"], v["window"], v["sessions"] = health, win, len(list)
		}
		return printJSON(v)
	}
	rows := [][]string{{paint(cDim, "service"), service}}
	if herr != nil {
		rows = append(rows, []string{paint(cDim, "server"), paint(cErr, "unreachable: ") + herr.Error()})
	} else {
		rows = append(rows,
			[]string{paint(cDim, "server"), fmt.Sprintf("%s (%s)", health.Status, health.Model)},
			[]string{paint(cDim, "uptime"), fmt.Sprintf("%s (pid %d)", time.Duration(health.Uptime)*time.Second, health.PID)},
			[]string{paint(cDim, "browser"), health.Browser},
			[]string{paint(cDim, "profile"), health.Profile},
			[]string{paint(cDim, "window"), win.String()},
			[]string{paint(cDim, "sessions"), fmt.Sprintf("%d (current: %s)", len(list), loadCurrentSession())})
	}
	table(os.Stdout, nil, rows)
	return nil
}

func logsCmd(x *cli) error {
	n := x.fs.Int("n", 50, "number of lines")
	follow := x.fs.Bool("f", false, "keep following")
	if err := x.parse(); err != nil {
		return err
	}
	args := []string{"--user", "-u", "wrapi.service", "-n", fmt.Sprint(*n), "--no-pager"}
	if *follow {
		args = append(args, "-f")
	}
	return passthrough("journalctl", args...)
}

func passthrough(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	return err
}

// --- chat ---

func chatCmd(x *cli) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (default: the current one)")
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	fresh := x.fs.Bool("new", false, "start a fresh session")
	if err := x.parse(); err != nil {
		return err
	}
	id := *session
	switch {
	case id != "":
	case *fresh:
		id = fmt.Sprintf("chat-%d", time.Now().Unix())
	case *drv != "":
		id = "say-" + *drv
	default:
		id = loadCurrentSession()
	}
	var out struct {
		Session string `json:"session"`
		Driver  string `json:"driver"`
	}
	if err := x.post("/v1/sessions", map[string]any{"id": id, "driver": *drv}, &out); err != nil {
		return err
	}
	saveCurrentSession(out.Session)
	runChat(x, out.Driver, out.Session)
	return nil
}

// --- pipe (JSONL bridge) ---

func pipeCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "default `driver` (site)")
	if err := x.parse(); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	fail := func(msg string) { _ = enc.Encode(map[string]any{"error": msg}) }
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			Prompt   string `json:"prompt"`
			Session  string `json:"session"`
			Driver   string `json:"driver"`
			Fresh    *bool  `json:"fresh"`
			Followup bool   `json:"followup"`
			TimeoutS int    `json:"timeout_s"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fail("invalid JSONL: " + err.Error())
			continue
		}
		if req.Prompt == "" {
			fail(`field "prompt" required`)
			continue
		}
		if req.Driver == "" {
			req.Driver = *drv
		}
		body := map[string]any{
			"prompt": req.Prompt, "session": req.Session, "driver": req.Driver, "timeout_s": req.TimeoutS,
		}
		path := "/v1/ask"
		switch {
		case req.Followup:
			path = "/v1/followup"
		case req.Fresh != nil && !*req.Fresh:
			// Continue the conversation, or begin it.
			path = "/v1/say"
		case req.Session == "":
			body["ephemeral"] = true
		}
		var out json.RawMessage
		if err := x.post(path, body, &out); err != nil {
			fail(err.Error())
			continue
		}
		_ = enc.Encode(out)
	}
	return sc.Err()
}
