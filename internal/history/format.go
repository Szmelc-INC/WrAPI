package history

import (
	"fmt"
	"strings"
)

// Markdown renders a conversation for reading or export; first is the turn
// of the first of entries, so that the numbers are those of ID#N.
func Markdown(c Conversation, entries []Entry, first int) string {
	var b strings.Builder
	title := c.Session
	if c.OneShot || title == "" {
		title = c.ID
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- profile: %s\n", c.Profile)
	if len(c.Drivers) > 0 {
		fmt.Fprintf(&b, "- sites: %s\n", strings.Join(c.Drivers, ", "))
	}
	if len(c.Runs) > 0 {
		fmt.Fprintf(&b, "- runs: %s\n", strings.Join(c.Runs, ", "))
	}
	if !c.First.IsZero() {
		fmt.Fprintf(&b, "- from %s to %s\n", c.First.Local().Format("2006-01-02 15:04"), c.Last.Local().Format("2006-01-02 15:04"))
	}
	for i, e := range entries {
		head := []string{fmt.Sprint(first + i), e.Time.Local().Format("2006-01-02 15:04:05")}
		if e.Driver != "" {
			head = append(head, e.Driver)
		}
		if c.OneShot && e.Session != "" {
			head = append(head, e.Session)
		}
		if e.Run != "" {
			head = append(head, "run "+e.Run)
		}
		if e.ElapsedMS > 0 {
			head = append(head, fmt.Sprintf("%.1fs", float64(e.ElapsedMS)/1000))
		}
		if e.Cached {
			head = append(head, "cached")
		}
		fmt.Fprintf(&b, "\n## %s\n\n", strings.Join(head, " · "))
		if e.System != "" {
			fmt.Fprintf(&b, "<details><summary>system prompt</summary>\n\n%s\n\n</details>\n\n", strings.TrimSpace(e.System))
		}
		fmt.Fprintf(&b, "**You:**\n\n%s\n\n", strings.TrimSpace(e.Prompt))
		switch {
		case e.Error != "":
			fmt.Fprintf(&b, "> **error:** %s\n", oneLine(e.Error))
		default:
			who := e.Driver
			if who == "" {
				who = "Answer"
			}
			fmt.Fprintf(&b, "**%s:**\n\n%s\n", who, strings.TrimSpace(e.Answer))
			if e.Partial {
				b.WriteString("\n_(cut short by the timeout)_\n")
			}
		}
		if len(e.Sources) > 0 {
			b.WriteString("\nSources:\n\n")
			for _, s := range e.Sources {
				name := s.Title
				if name == "" {
					name = s.Site
				}
				if name == "" {
					name = s.URL
				}
				fmt.Fprintf(&b, "- [%s](%s)\n", strings.ReplaceAll(name, "]", ")"), s.URL)
			}
		}
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Turn renders one exchange for a transcript; without a prompt it is an
// earlier conversation, see View.Talk.
func Turn(e Entry) string {
	if e.Prompt == "" {
		return strings.TrimSpace(e.Answer)
	}
	return "User: " + strings.TrimSpace(e.Prompt) + "\n\nAssistant: " + strings.TrimSpace(e.Answer)
}

// Answered keeps the exchanges that have an answer.
func Answered(entries []Entry) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.Error == "" && strings.TrimSpace(e.Answer) != "" {
			out = append(out, e)
		}
	}
	return out
}

// Split divides the exchanges into the older ones and the latest ones
// whose transcript fits in budget characters.
func Split(entries []Entry, budget int) (older, recent []Entry) {
	used := 0
	i := len(entries)
	for i > 0 {
		n := len(Turn(entries[i-1])) + 2
		if used+n > budget {
			break
		}
		used += n
		i--
	}
	return entries[:i], entries[i:]
}

// Transcript joins exchanges.
func Transcript(entries []Entry) string {
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = Turn(e)
	}
	return strings.Join(parts, "\n\n")
}
