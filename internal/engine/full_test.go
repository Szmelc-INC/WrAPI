package engine

import (
	"regexp"
	"strings"
	"testing"

	"wrapi/internal/driver"
)

func TestChatFull(t *testing.T) {
	spec := &driver.Spec{}
	for answer, want := range map[string]bool{
		"This conversation is too long. Please start a new chat.":                    true,
		"You've reached the maximum length for this conversation.":                   true,
		"The chat has gotten too long; start a new chat to continue.":                true,
		"Here is the fix:\n\n```go\nx := 1\n```":                                     false,
		strings.Repeat("Long answer. ", 40) + "this conversation is too long, sorry": false,
	} {
		if got := chatFull(spec, Followup, answer); got != want || chatFull(spec, Fresh, answer) {
			t.Errorf("%q: %v", answer, got)
		}
	}
	spec.Full = regexp.MustCompile(`Conversation limit reached`)
	if !chatFull(spec, Followup, strings.Repeat("x", 500)+"Conversation limit reached") {
		t.Error("full_re of the site")
	}
}
