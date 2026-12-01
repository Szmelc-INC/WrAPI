package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/agent"
)

// Exit statuses of `wrapi agent`, for scripts.
const (
	exitSteps    = 3 // step limit or timeout
	exitConfused = 4 // the model does not follow the protocol
)

type dirList []string

func (d *dirList) String() string { return strings.Join(*d, ",") }
func (d *dirList) Set(v string) error {
	abs, err := filepath.Abs(v)
	if err == nil {
		_, err = os.Stat(abs)
	}
	*d = append(*d, abs)
	return err
}

func agentCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	dir := x.fs.String("C", ".", "`directory` to work on")
	steps := x.fs.Int("steps", 30, "stop after this many replies")
	replyTimeout := x.fs.Duration("reply-timeout", 2*time.Minute, "time limit for one reply")
	timeout := x.fs.Duration("timeout", 30*time.Minute, "time limit for the whole task")
	runTimeout := x.fs.Duration("run-timeout", 2*time.Minute, "time limit for one command")
	readOnly := x.fs.Bool("read-only", false, "do not change anything in the directory")
	noRun := x.fs.Bool("no-run", false, "do not run commands")
	network := x.fs.Bool("net", false, "let commands use the network, local services included")
	var ro dirList
	x.fs.Var(&ro, "ro", "show commands this `directory` read-only, e.g. a toolchain (repeatable)")
	keep := x.fs.Bool("keep", false, "keep the conversation afterwards (see wrapi sessions)")
	quiet := x.fs.Bool("q", false, "print only the summary")
	if err := x.parse(); err != nil {
		return err
	}
	task, err := promptText(x.args)
	if err != nil {
		return err
	}
	if task == "" {
		return usageError("usage: wrapi agent [flags] TASK   (- reads it from stdin)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	work, err := agent.OpenWorkspace(*dir)
	if err != nil {
		return err
	}
	defer work.Close()
	work.ReadOnly = *readOnly
	if !*noRun {
		sandbox := &agent.Sandbox{Net: *network, RO: ro, Timeout: *runTimeout}
		if err := sandbox.Check(ctx); err != nil {
			return fmt.Errorf("%w; install it, or use --no-run to work without commands", err)
		}
		work.Sandbox = sandbox
	}

	model, err := x.webModel(*drv, *replyTimeout)
	if err != nil {
		return err
	}
	unlock, err := model.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if !*keep {
		defer func() { _ = x.call("DELETE", "/v1/sessions?id="+url.QueryEscape(model.session), nil, nil) }()
	}

	a := &agent.Agent{Model: model, Work: work, MaxSteps: *steps, MaxPrompt: model.maxPrompt}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	a.OnEvent = func(e agent.Event) {
		switch {
		case x.json:
			_ = enc.Encode(e)
		case !*quiet:
			printEvent(e, *steps)
		}
	}
	summary, err := a.Run(ctx, task)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("%w: the task took longer than %s", agent.ErrSteps, *timeout)
		}
		if x.json {
			_ = enc.Encode(map[string]any{"type": "error", "text": err.Error()})
		}
		return err
	}
	if !x.json {
		fmt.Println(summary)
	}
	return nil
}

// printEvent shows progress on stderr; stdout carries only the summary.
func printEvent(e agent.Event, steps int) {
	dim := func(s string) string { return paintTo(os.Stderr, cDim, s) }
	switch e.Type {
	case "action":
		what := e.Action.Arg
		if what == "" {
			what, _, _ = strings.Cut(strings.TrimSpace(e.Action.Body), "\n")
		}
		fmt.Fprintf(os.Stderr, "%s %s %s\n", dim(fmt.Sprintf("%2d/%d", e.Step, steps)), paintTo(os.Stderr, cAccB, e.Action.Tool), printable(what))
	case "result":
		line, _, _ := strings.Cut(strings.TrimSpace(e.Text), "\n")
		if e.OK {
			fmt.Fprintf(os.Stderr, "      %s\n", dim(printable(line)))
		} else {
			fmt.Fprintf(os.Stderr, "      %s\n", paintTo(os.Stderr, cErr, printable(line)))
		}
	case "note":
		fmt.Fprintf(os.Stderr, "%s %s\n", dim(fmt.Sprintf("%2d/%d", e.Step, steps)), dim("unusable reply, asking again"))
	}
}

// printable makes one line of untrusted text safe for a terminal.
func printable(s string) string {
	r := []rune(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return ' '
		}
		return r
	}, s))
	if len(r) > 100 {
		return string(r[:99]) + "…"
	}
	return string(r)
}

// webModel is a conversation on the server as an agent.Model.
type webModel struct {
	x         *cli
	driver    string
	session   string
	opener    string
	maxPrompt int
	singleTab bool
	timeout   time.Duration
	begun     bool
}

func (x *cli) webModel(driver string, timeout time.Duration) (*webModel, error) {
	var out struct {
		Data []struct {
			ID    string `json:"id"`
			Wrapi struct {
				Default   bool   `json:"default"`
				MaxPrompt int    `json:"max_prompt"`
				Opener    string `json:"opener"`
				SingleTab bool   `json:"single_tab"`
			} `json:"wrapi"`
		} `json:"data"`
	}
	if err := x.get("/v1/models", &out); err != nil {
		return nil, err
	}
	for _, d := range out.Data {
		if d.ID == driver || driver == "" && d.Wrapi.Default {
			return &webModel{
				x: x, driver: d.ID, session: fmt.Sprintf("agent-%d-%d", time.Now().Unix(), os.Getpid()),
				opener: d.Wrapi.Opener, maxPrompt: d.Wrapi.MaxPrompt, singleTab: d.Wrapi.SingleTab, timeout: timeout,
			}, nil
		}
	}
	return nil, fmt.Errorf("unknown driver %q (see wrapi drivers)", driver)
}

// lock keeps two agents out of the one chat of a single-tab site, where
// they would read each other's messages.
func (m *webModel) lock() (func(), error) {
	if !m.singleTab {
		return func() {}, nil
	}
	path := filepath.Join(filepath.Dir(stateFilePath()), "agent-"+url.PathEscape(m.driver)+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another agent is using %s, which has only one chat", m.driver)
	}
	return func() { f.Close() }, nil
}

func (m *webModel) Send(ctx context.Context, prompt string) (agent.Reply, error) {
	if !m.begun && m.opener != "" {
		// Some sites answer a long first message with search results.
		if _, err := m.post(ctx, "/v1/ask", m.opener); err != nil {
			return agent.Reply{}, err
		}
		m.begun = true
	}
	path := "/v1/followup"
	if !m.begun {
		path = "/v1/ask"
	}
	r, err := m.post(ctx, path, prompt)
	var api *apiError
	if err != nil && ctx.Err() == nil && errors.As(err, &api) && api.status == http.StatusGatewayTimeout && m.begun {
		// The prompt may have arrived although the answer did not: ask for
		// the answer again instead of repeating the prompt.
		r, err = m.post(ctx, "/v1/followup", "Your last reply did not arrive. Send it again.")
	} else if err != nil && ctx.Err() == nil && api != nil && (api.status == http.StatusBadGateway || api.status == http.StatusGatewayTimeout) {
		// Not submitted, or a conversation that may not even have begun.
		r, err = m.post(ctx, path, prompt)
	}
	if err == nil {
		m.begun = true
	}
	return r, err
}

// Restart drops the conversation.
func (m *webModel) Restart(ctx context.Context) error {
	if err := m.x.callCtx(ctx, "DELETE", "/v1/sessions?id="+url.QueryEscape(m.session), nil, nil); err != nil {
		return err
	}
	m.session += "r"
	m.begun = false
	return nil
}

func (m *webModel) post(ctx context.Context, path, prompt string) (agent.Reply, error) {
	var out apiAnswer
	err := m.x.callCtx(ctx, "POST", path, map[string]any{
		"prompt": prompt, "driver": m.driver, "session": m.session, "timeout_s": int(m.timeout.Seconds()),
	}, &out)
	return agent.Reply{Text: out.Answer, Partial: out.Partial}, err
}
