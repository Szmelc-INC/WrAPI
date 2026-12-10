package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/agent"
)

// Exit statuses of `wrapi agent` and `wrapi chain`, for scripts.
const (
	exitSteps    = 3 // step limit, timeout or stopped
	exitConfused = 4 // the model does not follow the protocol
	exitStuck    = 5 // a chain makes no more progress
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
	drv := x.fs.String("driver", "", "`driver` (site) to use; with a list (a,b or pool) the task moves on when a site refuses (default: the default site, then the pool)")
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
	pc := x.promptFlags()
	if err := x.parse(); err != nil {
		return err
	}
	choice, err := pc.choice(*dir)
	if err != nil {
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

	model, err := x.api().Converse(ctx, *drv, stateDir(), *replyTimeout)
	if err != nil {
		return err
	}
	defer func() { model.Close(*keep) }()
	model.Prompts = choice

	a := &agent.Agent{Model: model, Work: work, MaxSteps: *steps, MaxPrompt: model.MaxPrompt()}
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
		text := "unusable reply, asking again"
		if e.Reply == "" {
			text = printable(e.Text)
		}
		fmt.Fprintf(os.Stderr, "%s %s\n", dim(fmt.Sprintf("%2d/%d", e.Step, steps)), dim(text))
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
