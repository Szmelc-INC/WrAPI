package engine

// Pages for a moment: opened for one job, away from the conversations, and
// closed again. Wrappers and the browser management work through them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

// ErrNoManage means that this browser cannot be managed: the headless shell
// has neither extensions nor chrome:// pages.
var ErrNoManage = errors.New("not possible: the browser runs headless or without extensions (use the mode virtual)")

// ErrClosed means that the browser closed or crashed under a call.
var ErrClosed = errors.New("the browser closed; it starts again with the next request")

// ErrScript marks JavaScript that failed on its page.
var ErrScript = errors.New("the script failed")

// await runs fn, which may ignore ctx, and calls stop to end it early.
func await[T any](ctx context.Context, stop func(), fn func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := fn()
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		stop()
		var zero T
		return zero, context.Cause(ctx)
	}
}

// timeoutMS is what is left of ctx, for Playwright.
func timeoutMS(ctx context.Context) *float64 {
	d := time.Minute
	if t, ok := ctx.Deadline(); ok {
		d = max(time.Until(t), time.Millisecond)
	}
	return pw.Float(float64(d.Milliseconds() + 1))
}

// UseBrowser runs fn with the browser held open.
func (e *Engine) UseBrowser(ctx context.Context, fn func(bctx pw.BrowserContext) error) error {
	if err := e.acquire(ctx); err != nil {
		return err
	}
	defer e.life.RUnlock()
	e.mu.Lock()
	bctx := e.ctx
	e.mu.Unlock()
	if bctx == nil { // it closed in between, or there is none (Detached)
		return ErrStopped
	}
	return fn(bctx)
}

// WhileOpen ends ctx when the running browser does: some calls would wait for
// its answer forever, and nobody could start it again meanwhile.
func (e *Engine) WhileOpen(ctx context.Context) (context.Context, context.CancelFunc) {
	e.mu.Lock()
	gone := e.gone
	e.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-gone:
			cancel(ErrClosed)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(nil) }
}

// WithPage opens a page at url, runs fn on it and closes it.
func (e *Engine) WithPage(ctx context.Context, url string, fn func(page pw.Page) error) error {
	return e.UseBrowser(ctx, func(bctx pw.BrowserContext) error {
		ctx, cancel := e.WhileOpen(ctx)
		defer cancel()
		page, err := e.newPage(bctx)
		if err != nil {
			return err
		}
		closePage := func() { _ = page.Close() }
		defer closePage()
		_, err = await(ctx, closePage, func() (struct{}, error) {
			if _, err := page.Goto(url, pw.PageGotoOptions{Timeout: timeoutMS(ctx), WaitUntil: pw.WaitUntilStateDomcontentloaded}); err != nil {
				return struct{}{}, fmt.Errorf("opening %s: %w", url, err)
			}
			return struct{}{}, fn(page)
		})
		return err
	})
}

// EvalJS evaluates a function, with an argument, or an expression on a page.
// The result comes back as JSON values.
func EvalJS(page pw.Page, js string, arg any) (any, error) {
	js = strings.TrimRight(strings.TrimSpace(js), "; \n\t")
	plain, err := normalize(arg)
	if err != nil {
		return nil, err
	}
	out, err := page.Evaluate("async arg => { const f = ("+js+"\n); const r = await (typeof f === 'function' ? f(arg) : f); return r === undefined ? null : JSON.stringify(r); }", plain)
	if err != nil {
		if errors.Is(err, pw.ErrTargetClosed) || errors.Is(err, pw.ErrTimeout) {
			return nil, err
		}
		// What the script says, without Playwright's prefix and the stack.
		msg, _, _ := strings.Cut(err.Error(), "\n")
		return nil, fmt.Errorf("%w: %s", ErrScript, strings.TrimPrefix(strings.TrimPrefix(msg, "playwright: "), "Error: "))
	}
	text, _ := out.(string)
	if text == "" {
		return nil, nil
	}
	var v any
	err = json.Unmarshal([]byte(text), &v)
	return v, err
}

// normalize makes plain JSON values of v: Playwright does not know
// json.Number and structs.
func normalize(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(b, &out)
	return out, err
}

// RunPage opens a page, waits for a selector ("": none) and runs a function
// with an argument.
func (e *Engine) RunPage(ctx context.Context, url, wait, js string, arg any) (out any, err error) {
	err = e.WithPage(ctx, url, func(page pw.Page) error {
		if wait != "" {
			if err := page.Locator(wait).First().WaitFor(pw.LocatorWaitForOptions{Timeout: timeoutMS(ctx)}); err != nil {
				return fmt.Errorf("waiting for %s: %w", wait, err)
			}
		} else {
			// Give pages that build themselves a moment, but no more: some
			// never fall silent.
			_ = page.WaitForLoadState(pw.PageWaitForLoadStateOptions{State: pw.LoadStateNetworkidle, Timeout: pw.Float(5000)})
		}
		var err error
		out, err = EvalJS(page, js, arg)
		return err
	})
	return out, err
}

// Fetch sends a request with the cookies of the browser.
func (e *Engine) Fetch(ctx context.Context, method, url string, headers map[string]string, body []byte) (status int, kind string, out []byte, err error) {
	err = e.UseBrowser(ctx, func(bctx pw.BrowserContext) error {
		opt := pw.APIRequestContextFetchOptions{Method: pw.String(method), Headers: headers, Timeout: timeoutMS(ctx)}
		if len(body) > 0 {
			opt.Data = body
		}
		_, err := await(ctx, func() {}, func() (struct{}, error) {
			resp, err := bctx.Request().Fetch(url, opt)
			if err != nil {
				return struct{}{}, err
			}
			defer resp.Dispose()
			status, kind = resp.Status(), resp.Headers()["content-type"]
			out, err = resp.Body()
			return struct{}{}, err
		})
		return err
	})
	return status, kind, out, err
}

// Env fills ${NAME} in from the environment.
func (e *Engine) Env(s string) (string, []string) { return expandEnv(s) }
