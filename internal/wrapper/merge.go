package wrapper

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"wrapi/internal/engine"
)

// Merge adds the actions, types and driver of one wrapper to another of the
// same name. What both have is refused unless force is set.
func Merge(old, add *Spec, force bool) (*Spec, error) {
	out := *old
	out.Actions = maps.Clone(old.Actions)
	if out.Actions == nil {
		out.Actions = map[string]*Action{}
	}
	for name, a := range add.Actions {
		if out.Actions[name] != nil && !force {
			return nil, fmt.Errorf("%s/%s %w: name another action, or force to replace it", old.ID, name, ErrExists)
		}
		out.Actions[name] = a
	}
	if len(add.Driver) > 0 {
		if len(out.Driver) > 0 && !force {
			return nil, fmt.Errorf("%s has a driver that %w: force replaces it", old.ID, ErrExists)
		}
		out.Driver = add.Driver
	}
	out.Types = append([]string(nil), old.Types...)
	for _, t := range add.Types {
		// "custom" only says that there is nothing else to say.
		if !out.Is(t) && t != TypeCustom {
			out.Types = append(out.Types, t)
		}
	}
	for _, f := range []struct {
		to   *string
		from string
	}{{&out.About, add.About}, {&out.Answers, add.Answers}} {
		if f.from != "" && (*f.to == "" || force) {
			*f.to = f.from
		}
	}
	if add.Label != "" && add.Label != add.ID {
		out.Label = add.Label
	}
	if add.Cloud != nil {
		out.Cloud = add.Cloud
	}
	return &out, out.Check()
}

// PromptArgs are the arguments of the action for a conversation, whose last
// message is the prompt. An action that declares `messages` (array) gets all
// of it; for others what came before is put in front of the prompt.
func (a *Action) PromptArgs(msgs []engine.Message) (map[string]any, error) {
	name, err := a.PromptArg()
	if err != nil {
		return nil, err
	}
	prompt := msgs[len(msgs)-1].Content
	if g := a.arg("messages"); g != nil && g.Type == "array" {
		b, err := json.Marshal(msgs)
		if err != nil {
			return nil, err
		}
		v, err := decodeJSON(b)
		return map[string]any{name: prompt, "messages": v}, err
	}
	if len(msgs) > 1 {
		var b strings.Builder
		b.WriteString("The conversation so far:\n")
		for _, m := range msgs[:len(msgs)-1] {
			who := "User"
			if m.Role == "assistant" {
				who = "Assistant"
			}
			fmt.Fprintf(&b, "\n%s: %s\n", who, m.Content)
		}
		fmt.Fprintf(&b, "\nUser: %s\n\nAnswer the last message.", prompt)
		prompt = b.String()
	}
	return map[string]any{name: prompt}, nil
}
