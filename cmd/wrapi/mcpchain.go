package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"wrapi/internal/chain"
	"wrapi/internal/mcp"
)

// mcpChains are the tools for chains. What a run may touch was decided when
// the MCP server was set up, not by the model that calls the tools.
func (x *cli) mcpChains(dir string, write bool) []mcp.Tool {
	name := prop("string", "name of the chain, or several as a pipe: \"research+summarize\"")
	inputs := map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "further inputs by name"}
	runID := schema([]string{"run"}, map[string]any{"run": prop("string", "id of the run")})
	type request struct {
		Chain, Input, Driver string
		Inputs               map[string]string
		Rounds               int
		Asks                 int `json:"max_messages"`
	}
	create := func(c mcp.Call, background bool) (chain.Record, error) {
		var a request
		if err := json.Unmarshal(c.Args, &a); err != nil {
			return chain.Record{}, fmt.Errorf("invalid arguments: %w", err)
		}
		f := chainFlags{driver: a.Driver, dir: dir, write: write, net: mcpNet(), rounds: a.Rounds, asks: a.Asks, patience: 10 * time.Minute, patienceSet: !background, background: background}
		for k, v := range a.Inputs {
			_ = f.inputs.Set(k + "=" + "")
			f.inputs[chain.Slug(k)] = v // as it is: "@file" is for the command line
		}
		if strings.ContainsAny(a.Chain, "/\\.") {
			return chain.Record{}, errors.New("give the name of an installed chain, not a path")
		}
		return x.chainCreate(a.Chain, a.Input, f)
	}
	runProps := map[string]any{
		"chain": name, "input": prop("string", "the first input of the chain"), "inputs": inputs,
		"driver":       prop("string", "site to use instead of those of the template"),
		"rounds":       prop("integer", "stop after this many rounds"),
		"max_messages": prop("integer", "stop after this many messages to web AIs"),
	}
	id := func(c mcp.Call) (string, error) {
		var a struct{ Run string }
		if err := json.Unmarshal(c.Args, &a); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		return a.Run, nil
	}
	return []mcp.Tool{
		{
			Name: "wrapi_chain_list", ReadOnly: true,
			Description: "List operation chains: templates of steps that web AIs carry out (research, refine, council, …), with their inputs.",
			Schema:      schema(nil, map[string]any{}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				b, err := json.MarshalIndent(library("").List(), "", " ")
				return string(b), err
			},
		},
		{
			Name: "wrapi_chain_show", ReadOnly: true,
			Description: "Show the Markdown template of a chain, as an example for a new one.",
			Schema:      schema([]string{"chain"}, map[string]any{"chain": prop("string", "name of the chain")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a request
				if err := json.Unmarshal(c.Args, &a); err != nil {
					return "", err
				}
				text, _, err := library("").Text(a.Chain)
				return text, err
			},
		},
		{
			Name: "wrapi_chain_check", ReadOnly: true,
			Description: "Check the text of a chain template for mistakes before saving it as NAME.md in " + userChains() + " or in .wrapi/chains/ of a project.",
			Schema:      schema([]string{"text"}, map[string]any{"text": prop("string", "the template")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Text string }
				if err := json.Unmarshal(c.Args, &a); err != nil {
					return "", err
				}
				parsed, err := chain.Parse("new", a.Text)
				if err == nil {
					err = library("").Check(parsed)
				}
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("ok: %d step(s)", len(parsed.Steps)), nil
			},
		},
		{
			Name:        "wrapi_chain_run",
			Description: "Run a chain and wait for its result (minutes). For chains that never end use wrapi_chain_start.",
			Schema:      schema([]string{"chain"}, runProps),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				rec, err := create(c, false)
				if err != nil {
					return "", err
				}
				if loaded, err := journal().Library(rec.ID).Load(rec.Chain); err != nil {
					return "", err
				} else if _, _, forever := journal().Library(rec.ID).Needs(loaded); forever && rec.Rounds == 0 {
					_ = journal().Remove(rec.ID)
					return "", errors.New("this chain runs until it is stopped: use wrapi_chain_start, or give rounds")
				}
				return x.chainRun(ctx, rec.ID, func(e chain.Event) {
					if e.Type == "step" || e.Type == "wait" {
						c.Progress(strings.TrimSpace(fmt.Sprintf("%s #%d %s %s", e.Chain, e.Round, e.Step, printable(e.Text))))
					}
				})
			},
		},
		{
			Name:        "wrapi_chain_start",
			Description: "Start a chain in the background, also one that never ends. Returns its run id.",
			Schema:      schema([]string{"chain"}, runProps),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				rec, err := create(c, true)
				if err != nil {
					return "", err
				}
				exe, err := os.Executable()
				if err != nil {
					return "", err
				}
				out, err := exec.CommandContext(ctx, exe, "chain", "resume", "--bg", "--no-color", "--addr", x.addr, rec.ID).CombinedOutput()
				if err != nil {
					return "", fmt.Errorf("%s", firstLine(string(out), err))
				}
				return rec.ID, nil
			},
		},
		{
			Name: "wrapi_chain_status", ReadOnly: true,
			Description: "How a run stands and its last events. Without a run: all runs.",
			Schema:      schema(nil, map[string]any{"run": prop("string", "id of the run")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				run, err := id(c)
				if err != nil {
					return "", err
				}
				if run == "" {
					list, err := journal().List()
					if err != nil {
						return "", err
					}
					var b strings.Builder
					for _, s := range list {
						fmt.Fprintf(&b, "%s: %s, round %d, %d messages\n", s.ID, s.Status, s.Round, s.Asks)
					}
					return orDefault(b.String(), "no runs"), nil
				}
				s, err := journal().Get(run)
				if err != nil {
					return "", err
				}
				events, err := journal().Events(run, 12)
				if err != nil {
					return "", err
				}
				var b strings.Builder
				fmt.Fprintf(&b, "%s: %s, round %d, %d messages\n", s.ID, s.Status, s.Round, s.Asks)
				for _, e := range events {
					fmt.Fprintf(&b, "- %s %s #%d %s: %s\n", e.Type, e.Chain, e.Round, e.Step, firstOf(e.Text))
				}
				if s.Text != "" {
					b.WriteString("\n" + s.Text)
				}
				return b.String(), nil
			},
		},
		{
			Name:        "wrapi_chain_stop",
			Description: "Stop a run; it can be resumed with `wrapi chain resume`.",
			Schema:      runID,
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				run, err := id(c)
				if err != nil {
					return "", err
				}
				return "stopping", journal().RequestStop(run)
			},
		},
	}
}
