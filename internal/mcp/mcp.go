// Package mcp is a small Model Context Protocol server over stdio: newline-
// delimited JSON-RPC 2.0, tools only.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime/debug"
	"slices"
	"sync"
)

// versions this server speaks, newest first.
var versions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// Call is one use of a tool.
type Call struct {
	Args json.RawMessage
	// Progress tells the client what is going on; it may do nothing.
	Progress func(text string)
}

// Tool is one function of the server. The error of Run is shown to the model
// as a failed call.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any // JSON schema of the arguments
	ReadOnly    bool           // changes nothing
	Run         func(ctx context.Context, c Call) (string, error)
}

// Server serves tools.
type Server struct {
	Name, Version, Instructions string
	Tools                       []Tool

	out     sync.Mutex
	w       io.Writer
	mu      sync.Mutex
	running map[string]context.CancelFunc
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

const (
	errParse  = -32700
	errMethod = -32601
	errParams = -32602
)

// Serve answers requests until r ends or ctx is done. Calls run
// concurrently.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	s.w, s.running = w, map[string]context.CancelFunc{}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	lines := make(chan []byte)
	var readErr error
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			select {
			case lines <- slices.Clone(sc.Bytes()):
			case <-ctx.Done():
				return
			}
		}
		readErr = sc.Err()
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				return readErr
			}
			if len(line) > 0 {
				s.handle(ctx, &wg, line)
			}
		}
	}
}

func (s *Server) handle(ctx context.Context, wg *sync.WaitGroup, line []byte) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		s.fail(json.RawMessage("null"), errParse, err.Error())
		return
	}
	switch m.Method {
	case "":
		// A reply; this server asks nothing.
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if !slices.Contains(versions, p.ProtocolVersion) {
			p.ProtocolVersion = versions[0]
		}
		s.reply(m.ID, map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
			"instructions":    s.Instructions,
		})
	case "ping":
		s.reply(m.ID, map[string]any{})
	case "tools/list":
		list := make([]map[string]any, 0, len(s.Tools))
		for _, t := range s.Tools {
			list = append(list, map[string]any{
				"name": t.Name, "description": t.Description, "inputSchema": t.Schema,
				"annotations": map[string]any{"readOnlyHint": t.ReadOnly, "openWorldHint": true},
			})
		}
		s.reply(m.ID, map[string]any{"tools": list})
	case "tools/call":
		s.call(ctx, wg, m)
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		s.mu.Lock()
		if stop := s.running[string(p.RequestID)]; stop != nil {
			stop()
		}
		s.mu.Unlock()
	default:
		if len(m.ID) > 0 {
			s.fail(m.ID, errMethod, "unknown method "+m.Method)
		}
	}
}

func (s *Server) call(ctx context.Context, wg *sync.WaitGroup, m message) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		s.fail(m.ID, errParams, err.Error())
		return
	}
	at := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == p.Name })
	if at < 0 {
		s.fail(m.ID, errParams, "unknown tool "+p.Name)
		return
	}
	if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
		p.Arguments = json.RawMessage("{}")
	}
	ctx, cancel := context.WithCancel(ctx)
	key := string(m.ID)
	s.mu.Lock()
	s.running[key] = cancel
	s.mu.Unlock()
	steps := 0
	progress := func(text string) {
		if len(p.Meta.ProgressToken) == 0 || ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		steps++
		n := steps
		s.mu.Unlock()
		s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{
			"progressToken": p.Meta.ProgressToken, "progress": n, "message": text,
		}})
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, key)
			s.mu.Unlock()
			cancel()
		}()
		text, err := run(ctx, s.Tools[at], Call{Args: p.Arguments, Progress: progress})
		if ctx.Err() != nil {
			return // cancelled: the client expects no reply
		}
		if err != nil {
			text = err.Error()
		}
		s.reply(m.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}}, "isError": err != nil,
		})
	}()
}

func run(ctx context.Context, t Tool, c Call) (text string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%s: %v\n%s", t.Name, p, debug.Stack())
		}
	}()
	return t.Run(ctx, c)
}

func (s *Server) reply(id json.RawMessage, result any) {
	if len(id) > 0 {
		s.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
}

func (s *Server) fail(id json.RawMessage, code int, msg string) {
	if len(id) > 0 {
		s.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	}
}

func (s *Server) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.out.Lock()
	defer s.out.Unlock()
	_, _ = s.w.Write(append(b, '\n'))
}
