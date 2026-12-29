package engine

import (
	"regexp"
	"strings"
	"testing"

	"wrapi/internal/driver"
)

// A list of web results must not stream, or no other site could answer.
func TestDeclinedDoesNotStream(t *testing.T) {
	stream := func(spec *driver.Spec, texts ...string) string {
		var out strings.Builder
		r := &run{spec: spec, onDelta: func(d string) { out.WriteString(d) }}
		for _, text := range texts {
			r.emit(text, false)
		}
		return out.String()
	}
	google := &driver.Spec{Declined: regexp.MustCompile(`^(\d+ sites?\s+)?#* *Here are top web results`)}
	list := "10 sites\n\n#### Here are top web results for exploring this topic:\n\n" + strings.Repeat("GitHub ", 30)
	if got := stream(google, "10", list[:30], list); got != "" {
		t.Errorf("streamed %q", got)
	}
	answer := strings.Repeat("word ", 30) + "end"
	if got := stream(google, answer[:10], answer); got != answer {
		t.Errorf("streamed %q", got)
	}
	if got := stream(&driver.Spec{}, "Hi"); got != "Hi" {
		t.Errorf("without declined_re: streamed %q", got)
	}
	// The end of a short answer comes with the final call.
	var out string
	r := &run{spec: google, onDelta: func(d string) { out += d }}
	r.emit("READY", false)
	r.emit("READY", true)
	if out != "READY" {
		t.Errorf("short answer: %q", out)
	}
}
