package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestServe(t *testing.T) {
	cancelled := make(chan struct{})
	s := &Server{Name: "t", Version: "1", Tools: []Tool{
		{Name: "echo", Run: func(ctx context.Context, c Call) (string, error) {
			var a struct{ Text string }
			_ = json.Unmarshal(c.Args, &a)
			c.Progress("working")
			return a.Text, nil
		}},
		{Name: "fail", Run: func(context.Context, Call) (string, error) { return "", errors.New("no luck") }},
		{Name: "panic", Run: func(context.Context, Call) (string, error) { panic("boom") }},
		{Name: "hang", Run: func(ctx context.Context, c Call) (string, error) {
			<-ctx.Done()
			close(cancelled)
			return "late", nil
		}},
	}}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.Serve(context.Background(), inR, outW); outW.Close() }()
	replies := bufio.NewScanner(outR)
	say := func(line string) { fmt.Fprintln(inW, line) }
	hear := func(want ...string) {
		t.Helper()
		if !replies.Scan() {
			t.Fatal("no reply")
		}
		for _, w := range want {
			if !strings.Contains(replies.Text(), w) {
				t.Fatalf("%s lacks %s", replies.Text(), w)
			}
		}
	}

	say(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
	hear(`"protocolVersion":"2024-11-05"`, `"id":1`)
	say(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	say(`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`)
	hear(`"echo"`, `"id":"a"`)
	say(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"},"_meta":{"progressToken":7}}}`)
	hear(`"progressToken":7`, "working")
	hear(`"text":"hi"`, `"isError":false`)
	say(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fail"}}`)
	hear("no luck", `"isError":true`)
	say(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"panic"}}`)
	hear("boom", `"isError":true`)
	say(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`)
	hear("unknown tool")
	say(`{"jsonrpc":"2.0","id":6,"method":"nope"}`)
	hear("unknown method")
	say(`not json`)
	hear("-32700")
	say(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"hang"}}`)
	say(`{"jsonrpc":"2.0","id":8,"method":"ping"}`)
	hear(`"id":8`) // a running call holds nobody up
	say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("not cancelled")
	}
	inW.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if replies.Scan() {
		t.Fatalf("reply to a cancelled call: %s", replies.Text())
	}
}
