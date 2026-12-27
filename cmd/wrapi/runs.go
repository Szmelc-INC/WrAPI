package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/agent"
	"wrapi/internal/runs"
)

// What chain and agent runs share: how they end, and the background.

var (
	errStopped     = errors.New("stopped")
	errInterrupted = fmt.Errorf("interrupted: %w", errStopped)
)

// supervise ends ctx when the run is asked to stop (Ctrl-C, `stop`), when
// the system shuts down (errInterrupted: `resume --all` goes on with it) or
// at the deadline.
func supervise(ctx context.Context, stopRequested func() bool, deadline time.Time) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	end := func() {}
	if !deadline.IsZero() {
		ctx, end = context.WithDeadline(ctx, deadline)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for ctx.Err() == nil {
			if stopRequested() {
				cancel(errStopped)
			}
			select {
			case <-ctx.Done():
			case sig := <-signals:
				if sig == os.Interrupt {
					cancel(errStopped)
				} else {
					cancel(errInterrupted)
				}
			case <-time.After(time.Second):
			}
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		end()
		cancel(nil)
	}
}

// settle turns how a run ended into its status and text.
func settle(ctx context.Context, out string, err error) (status, text string, _ error) {
	if err == nil {
		return runs.Done, out, nil
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return runs.Stopped, "the time is up", fmt.Errorf("%w: the time is up", errStopped)
	case ctx.Err() != nil && context.Cause(ctx) == errInterrupted:
		return runs.Lost, "", errInterrupted
	case ctx.Err() != nil:
		return runs.Stopped, "", errStopped
	}
	return runs.Failed, err.Error(), err
}

// notifyEnd runs the -notify command of a run.
func notifyEnd(command string, env ...string) {
	if command == "" {
		return
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "wrapi: -notify:", err)
	}
}

// clipEnv keeps a value for the environment of -notify short.
func clipEnv(text string) string { return agent.Clip(text, 1500) }

// unitGone waits, a few seconds at most, until systemd has forgotten a unit
// whose process has ended: its name is taken until then.
func unitGone(unit string) {
	for range 50 {
		out, err := exec.Command("systemctl", "--user", "show", "-p", "ActiveState", "--value", unit).Output()
		if state := strings.TrimSpace(string(out)); err != nil || state == "inactive" || state == "failed" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// background hands a run to a transient systemd service, which starts it
// again after a crash (not after a failure, see the exit statuses).
// hint is the command that runs it in the foreground instead.
func (x *cli) background(unit, description, hint string, command ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{
		"--user", "--collect", "--quiet", "--unit=" + unit, "--description=" + description,
		"-p", "Restart=on-failure", "-p", "RestartSec=15", "-p", "RestartPreventExitStatus=1 2 3 4 5",
	}
	for _, kv := range os.Environ() {
		// The settings of this call, by name: values may be secret and
		// command lines are public.
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "WRAPI_") || key == "PATH" || key == "XDG_STATE_HOME" || key == "XDG_CONFIG_HOME" {
			args = append(args, "--setenv="+key)
		}
	}
	args = append(append(args, "--", exe), command...)
	if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-run: %s (run it in the foreground with: %s)", firstLine(string(out), err), hint)
	}
	return nil
}
