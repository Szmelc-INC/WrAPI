package engine

import (
	"errors"
	"fmt"
	"log"

	"wrapi/internal/driver"

	pw "github.com/mxschmitt/playwright-go"
)

// stayOn keeps a tab on the given hosts and their subdomains: whatever else
// wants to load in its main frame (the redirects of ads) is aborted, which
// leaves the open page as it is. Frames inside the page load as always. Only
// documents are paused, so everything else keeps its speed and the cache.
func stayOn(page pw.Page, hosts []string) error {
	// It lasts as long as this session: until the page closes.
	cdp, err := page.Context().NewCDPSession(page)
	if err != nil {
		return err
	}
	tree, err := cdp.Send("Page.getFrameTree", nil)
	if err != nil {
		return err
	}
	main := toString(dig(tree, "frameTree", "frame", "id"))
	if main == "" {
		return errors.New("the page has no main frame")
	}
	cdp.On("Fetch.requestPaused", func(p any) {
		id, target := toString(dig(p, "requestId")), toString(dig(p, "request", "url"))
		method, params := "Fetch.continueRequest", map[string]any{"requestId": id}
		if toString(dig(p, "frameId")) == main && !driver.OnHosts(target, hosts) {
			method, params["errorReason"] = "Fetch.failRequest", "Aborted"
			log.Printf("kept a tab from leaving %s for %s", hosts[0], driver.Host(target))
		}
		// Events arrive on the loop that also delivers the reply to Send.
		go func() {
			if _, err := cdp.Send(method, params); err != nil && !page.IsClosed() {
				log.Printf("%s: %v", method, err)
			}
		}()
	})
	if _, err := cdp.Send("Fetch.enable", map[string]any{
		"patterns": []any{map[string]any{"resourceType": "Document"}},
	}); err != nil {
		return fmt.Errorf("watching navigations: %w", err)
	}
	return nil
}

// dig follows keys through nested JSON objects (nil: not there).
func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}
