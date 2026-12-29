package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/gpulease"
)

// fakeOllama answers chats and records which model each request asked for.
type fakeOllama struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newFakeOllama(t *testing.T) *fakeOllama {
	f := &fakeOllama{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.mu.Lock()
		f.asked = append(f.asked, p.Model)
		f.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(f.Close)
	return f
}

// loads is how often a model had to be loaded.
func (f *fakeOllama) loads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(slices.Compact(slices.Clone(f.asked)))
}

func gpuSession(t *testing.T, e *Engine, id, url, model string) *Session {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.newSession(id, &driver.Spec{ID: "gpu-" + model, Label: model, API: &driver.APISpec{Kind: "openai", URL: url, Home: url, Model: model, GPU: true}})
}

func gpuEngine(t *testing.T, linger, slice time.Duration) *Engine {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	oldLinger, oldSlice := gpuLinger, gpulease.Slice
	gpuLinger, gpulease.Slice = linger, slice
	e := &Engine{quit: make(chan struct{})}
	t.Cleanup(func() {
		close(e.quit)
		e.gpuKeepers.Wait()
		gpuLinger, gpulease.Slice = oldLinger, oldSlice
	})
	return e
}

// Two conversations on two models, turn by turn: the first model keeps the GPU
// until its conversation pauses for longer than gpuLinger.
func TestGPUTurnsDoNotSwapModels(t *testing.T) {
	e, o := gpuEngine(t, 300*time.Millisecond, time.Minute), newFakeOllama(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, m := range []string{"a", "b"} {
		s := gpuSession(t, e, m, o.URL, m)
		wg.Go(func() {
			for range 5 {
				if _, err := e.askAPI(ctx, s, Auto, "hi", nil); err != nil {
					t.Error(err)
					return
				}
				time.Sleep(30 * time.Millisecond) // the agent runs its tools
			}
		})
	}
	wg.Wait()
	if o.loads() != 2 || len(o.asked) != 10 {
		t.Errorf("%d loads for two conversations: %v", o.loads(), o.asked)
	}
}

// A long conversation gives way once its turn is over.
func TestGPUTurnEnds(t *testing.T) {
	e, o := gpuEngine(t, time.Minute, 300*time.Millisecond), newFakeOllama(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a, b := gpuSession(t, e, "a", o.URL, "a"), gpuSession(t, e, "b", o.URL, "b")
	if _, err := e.askAPI(ctx, a, Auto, "hi", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.askAPI(ctx, b, Auto, "hi", nil); err != nil { // a's lease is parked for a minute
		t.Fatal(err)
	}
}

// Another program has the GPU: nothing is sent, and the request ends in time
// with an error that says who and leaves the driver alone.
func TestGPUTaken(t *testing.T) {
	e, o := gpuEngine(t, time.Minute, time.Minute), newFakeOllama(t)
	l, err := gpulease.Acquire(context.Background(), gpulease.Dir(), gpulease.Entry{Owner: "python ab.py"})
	if err != nil {
		t.Fatal(err)
	}
	s := gpuSession(t, e, "a", o.URL, "a")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err = e.askAPI(ctx, s, Auto, "hi", nil)
	if !errors.Is(err, ErrGPUQuiet) || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "python ab.py") || ctx.Err() != nil {
		t.Fatalf("GPU taken: %v", err)
	}
	if len(o.asked) != 0 {
		t.Errorf("asked anyway: %v", o.asked)
	}
	l.Release()
	if _, err := e.askAPI(context.Background(), s, Auto, "hi", nil); err != nil {
		t.Fatalf("GPU free again: %v", err)
	}
}
