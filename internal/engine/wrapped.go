package engine

// Drivers of kind "wrapper": the answers come from an action of a wrapper
// (package wrapper), such as a program, an HTTP request or a page script.

import (
	"context"
	"fmt"

	"wrapi/internal/driver"
)

// WrapperFunc runs the action behind a driver on the conversation, whose
// last message is the prompt. target is what follows "wrapper:" in api.url.
type WrapperFunc func(ctx context.Context, target string, msgs []Message) (string, error)

// OnWrapper sets what answers the drivers of kind "wrapper".
func (e *Engine) OnWrapper(fn WrapperFunc) {
	e.mu.Lock()
	e.wrapper = fn
	e.mu.Unlock()
}

// wrapperPost is apiPost for the "wrapper" kind. It is never tried again: an
// action may have done something before it failed.
func (e *Engine) wrapperPost(ctx context.Context, spec *driver.Spec, msgs []Message, onDelta func(string)) (string, bool, error) {
	e.mu.Lock()
	fn := e.wrapper
	e.mu.Unlock()
	if fn == nil {
		return "", false, fmt.Errorf("%s: %w: wrappers are off", spec.ID, ErrUnavailable)
	}
	text, err := fn(ctx, driver.WrapperTarget(spec.API.URL), msgs)
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", spec.ID, err)
	}
	if onDelta != nil && text != "" {
		onDelta(text)
	}
	return text, false, nil
}

// ExpandEnv fills ${NAME} and ${NAME:-default} from the environment; missing
// names the variables that are unset and have no default.
func ExpandEnv(s string) (out string, missing []string) { return expandEnv(s) }
