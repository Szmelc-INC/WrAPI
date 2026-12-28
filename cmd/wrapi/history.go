package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"wrapi/internal/client"
	"wrapi/internal/history"
	"wrapi/internal/memory"
	"wrapi/internal/profile"
)

var historyVerbs = []string{"list", "show", "search", "export", "fork", "rewind", "rm", "prune", "stats", "path"}

// historyIDVerbs take the id of a conversation in the history.
var historyIDVerbs = []string{"show", "export", "fork", "rewind", "rm"}

// defaultHistoryMB caps the history unless history_mb says otherwise.
const defaultHistoryMB = 256

func historyRoot() string {
	return envStr("WRAPI_HISTORY_DIR", filepath.Join(profile.DataDir(), "history"))
}

// historyStore is the history the server writes, nil when mode is off.
func historyStore(mode string) (*history.Store, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "on", "true", "yes", "1":
	case "off", "false", "no", "0":
		return nil, nil
	default:
		return nil, usageError(fmt.Sprintf("history: want on or off, not %q", mode))
	}
	mb := max(0, envInt("WRAPI_HISTORY_MB", defaultHistoryMB))
	return &history.Store{Root: historyRoot(), MaxBytes: int64(mb) << 20}, nil
}

// readHistory is the history to read, whether or not the server writes it.
func readHistory() *history.Store {
	s, _ := historyStore("on")
	return s
}

func historyCmd(x *cli) error {
	x.withJSON()
	prof := x.fs.String("profile", "", "only the history of this browser `profile` (default: all)")
	limit := x.fs.Int("n", 0, "list, search: at most this many rows (default 30, 0 with --json: all); show: only the last `N` exchanges")
	run := x.fs.String("run", "", "list: only conversations of this agent or chain `run`")
	drv := x.fs.String("driver", "", "list: only conversations on this `driver` (site)")
	format := x.fs.String("format", "md", "export: md or json")
	out := x.fs.String("o", "", "export: write to this `file` instead of stdout")
	rank := x.fs.Bool("rank", false, "search: rank exchanges by the words of the query (BM25, best first) instead of matching a regular expression")
	older := x.fs.String("older", "", "prune: remove conversations unchanged for this `long` (30d, 2w, 12h); the size cap applies anyway")
	if err := x.parse(); err != nil {
		return err
	}
	h := readHistory()
	verb := orDefault(x.arg(0), "list")
	var rest []string
	if len(x.args) > 1 {
		rest = x.args[1:]
	}
	need := func(n int, usage string) error {
		if len(rest) != n {
			return usageError("usage: wrapi history " + usage)
		}
		return nil
	}
	rows := func(def int) int {
		switch {
		case *limit > 0:
			return *limit
		case x.json:
			return 0
		}
		return def
	}
	switch verb {
	case "list", "ls":
		if err := need(0, "list [-run ID] [-driver X] [-n N]"); err != nil {
			return err
		}
		return x.historyList(h, *prof, *run, *drv, rows(30))
	case "show":
		if err := need(1, "show ID [-n N]"); err != nil {
			return err
		}
		return x.historyShow(h, *prof, rest[0], *limit)
	case "search", "grep":
		if len(rest) == 0 {
			return usageError("usage: wrapi history search REGEX | --rank WORDS…")
		}
		if *rank {
			return x.historyRank(h, *prof, strings.Join(rest, " "), rows(30))
		}
		return x.historySearch(h, *prof, strings.Join(rest, " "), rows(30))
	case "export":
		if err := need(1, "export ID [-format md|json] [-o FILE]"); err != nil {
			return err
		}
		return historyExport(h, *prof, rest[0], *format, *out)
	case "fork":
		if err := need(1, "fork ID[#N]"); err != nil {
			return err
		}
		return x.historyFork(h, *prof, rest[0])
	case "rewind":
		back := 1
		if len(rest) == 2 {
			n, err := strconv.Atoi(rest[1])
			if err != nil || n < 1 {
				return usageError(fmt.Sprintf("history rewind: want a number of exchanges, not %q", rest[1]))
			}
			back, rest = n, rest[:1]
		}
		if err := need(1, "rewind ID [K]"); err != nil {
			return err
		}
		// The id itself, before a # is read into it.
		c, err := h.Find(*prof, rest[0])
		if err != nil {
			return err
		}
		if c.OneShot {
			return usageError(c.ID + " holds unrelated queries, there is nothing to rewind")
		}
		return x.historyFork(h, c.Profile, fmt.Sprintf("%s#-%d", c.ID, back))
	case "rm":
		if len(rest) == 0 {
			return usageError("usage: wrapi history rm ID…")
		}
		removed := []string{}
		for _, id := range rest {
			c, err := h.FindExact(*prof, id)
			if err == nil {
				err = h.Remove(c)
			}
			if err != nil {
				if x.json {
					_ = printJSON(map[string]any{"removed": removed})
				}
				return err
			}
			removed = append(removed, c.ID)
			if !x.json {
				fmt.Printf("removed %s (%d exchanges)\n", c.ID, c.Turns)
			}
		}
		if x.json {
			return printJSON(map[string]any{"removed": removed})
		}
		return nil
	case "prune":
		if err := need(0, "prune [-older 30d]"); err != nil {
			return err
		}
		var age time.Duration
		if *older != "" {
			var err error
			if age, err = history.ParseAge(*older); err != nil {
				return usageError(err.Error())
			}
		}
		gone, err := h.Prune(*prof, age, time.Now())
		if x.json {
			if gone == nil {
				gone = []string{}
			}
			if perr := printJSON(map[string]any{"removed": gone}); err == nil {
				err = perr
			}
		} else {
			fmt.Printf("removed %d conversations\n", len(gone))
		}
		return err
	case "stats":
		if err := need(0, "stats"); err != nil {
			return err
		}
		return x.historyStats(h, *prof)
	case "path":
		fmt.Println(h.Root)
		return nil
	}
	return usageError(fmt.Sprintf("unknown verb %q (want %s)", verb, strings.Join(historyVerbs, " | ")))
}

func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

func (x *cli) historyList(h *history.Store, prof, run, drv string, n int) error {
	read := 0
	if run == "" && drv == "" && n > 0 {
		read = n + 1 // one more tells that there are more
	}
	all, err := h.Latest(prof, read)
	if err != nil {
		return err
	}
	var list []history.Conversation
	profiles := map[string]bool{}
	for _, c := range all {
		if run != "" && !slicesContains(c.Runs, run) || drv != "" && !slicesContains(c.Drivers, drv) {
			continue
		}
		list = append(list, c)
		profiles[c.Profile] = true
	}
	more := 0
	if n > 0 && len(list) > n {
		more, list = len(list)-n, list[:n]
	}
	if x.json {
		if list == nil {
			list = []history.Conversation{}
		}
		return printJSON(list)
	}
	if len(list) == 0 {
		fmt.Fprintln(os.Stderr, "wrapi: the history is empty")
		return nil
	}
	head := []string{"ID", "SITE", "TURNS", "LAST", "FIRST PROMPT"}
	if len(profiles) > 1 {
		head = append(head[:4:4], "PROFILE", head[4])
	}
	var rows [][]string
	for _, c := range list {
		turns := fmt.Sprint(c.Turns)
		if c.Errors > 0 {
			turns += paint(cErr, fmt.Sprintf(" (%d failed)", c.Errors))
		}
		row := []string{paint(cAcc, c.ID), c.Driver(), turns, paint(cDim, when(c.Last)), printable(c.Title)}
		if len(profiles) > 1 {
			row = append(row[:4:4], c.Profile, row[4])
		}
		rows = append(rows, row)
	}
	table(os.Stdout, head, rows)
	if more > 0 {
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, fmt.Sprintf("… and %d more (-n 0 with --json for all)", more)))
	}
	return nil
}

func slicesContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// historyFork copies the part of a conversation that ref names to a new one.
func (x *cli) historyFork(h *history.Store, prof, ref string) error {
	v, err := h.View(prof, ref)
	if err != nil {
		return err
	}
	if len(v.Entries) == 0 {
		return fmt.Errorf("nothing of %[1]s itself is left to copy; to go on from the conversation it continues: wrapi say -continue '%[1]s#0' \"…\"", v.Conversation.ID)
	}
	c, err := h.Fork(v)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(map[string]any{"conversation": c, "from": v.Conversation.ID, "turn": v.First + len(v.Entries) - 1})
	}
	fmt.Printf("%s  %d exchanges of %s, which stays as it is\n", paint(cAcc, c.ID), c.Turns, v.Conversation.ID)
	fmt.Println(paint(cDim, fmt.Sprintf("go on from there: wrapi say -continue %s \"…\"", c.ID)))
	return nil
}

func (x *cli) historyShow(h *history.Store, prof, id string, last int) error {
	v, err := h.View(prof, id)
	if err != nil {
		return err
	}
	c, entries, first := v.Conversation, v.Entries, v.First
	if last > 0 && len(entries) > last {
		first += len(entries) - last
		entries = entries[len(entries)-last:]
	}
	if x.json {
		if entries == nil {
			entries = []history.Entry{}
		}
		return printJSON(map[string]any{"conversation": c, "entries": entries})
	}
	for _, line := range strings.Split(history.Markdown(c, entries, first), "\n") {
		switch {
		case strings.HasPrefix(line, "# "), strings.HasPrefix(line, "## "):
			line = paint(cAccB, line)
		case line == "**You:**":
			line = paint(cYou, "You:")
		case strings.HasPrefix(line, "**") && strings.HasSuffix(line, ":**"):
			line = paint(cAccB, strings.Trim(line, "*"))
		case strings.HasPrefix(line, "> **error:**"):
			line = paint(cErr, strings.TrimPrefix(line, "> **error:** "))
		case strings.HasPrefix(line, "- ") && !strings.Contains(line, "]("):
			line = paint(cDim, line)
		}
		fmt.Println(line)
	}
	return nil
}

// snippet is the part of text around the first match of re, on one line.
func snippet(text string, re *regexp.Regexp, width int) string {
	loc := re.FindStringIndex(text)
	if loc == nil {
		return ""
	}
	start := max(0, loc[0]-width/3)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	s := text[start:]
	if start > 0 {
		s = "…" + s
	}
	return history.Clip(s, width)
}

// historyRank lists the exchanges that best match the words of a query.
func (x *cli) historyRank(h *history.Store, prof, query string, n int) error {
	if len(memory.Tokens(query)) == 0 {
		return usageError("history search --rank: the query has no words to match (only stop words or one letter ones)")
	}
	hits, err := h.Rank(prof, query, 0)
	if err != nil {
		return err
	}
	more := 0
	if n > 0 && len(hits) > n {
		more, hits = len(hits)-n, hits[:n]
	}
	if x.json {
		if hits == nil {
			hits = []history.Hit{}
		}
		return printJSON(hits)
	}
	if len(hits) == 0 {
		fmt.Fprintln(os.Stderr, "wrapi: nothing found")
		return nil
	}
	var rows [][]string
	for _, hit := range hits {
		words := make([]string, len(hit.Terms))
		for i, t := range hit.Terms {
			words[i] = regexp.QuoteMeta(t)
		}
		re := regexp.MustCompile(`(?i)` + strings.Join(words, "|"))
		text, who := snippet(hit.Entry.Prompt, re, 70), paint(cYou, "you")
		if text == "" {
			if text = snippet(hit.Entry.Answer, re, 70); text != "" {
				who = hit.Entry.Driver
			} else {
				text, who = snippet(hit.Entry.Error, re, 70), paint(cErr, "error")
			}
		}
		rows = append(rows, []string{paint(cAcc, fmt.Sprintf("%s#%d", hit.Conversation, hit.Turn)), fmt.Sprintf("%.2f", hit.Score), paint(cDim, when(hit.Entry.Time)), who, printable(text)})
	}
	table(os.Stdout, []string{"WHERE", "SCORE", "TIME", "WHO", "MATCH"}, rows)
	if more > 0 {
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, fmt.Sprintf("… and %d more (-n)", more)))
	}
	return nil
}

func (x *cli) historySearch(h *history.Store, prof, expr string, n int) error {
	re, err := regexp.Compile(expr)
	if err != nil {
		return usageError(fmt.Sprintf("invalid regular expression: %v", err))
	}
	hits, err := h.Search(prof, re)
	if err != nil {
		return err
	}
	more := 0
	if n > 0 && len(hits) > n {
		more, hits = len(hits)-n, hits[:n]
	}
	if x.json {
		if hits == nil {
			hits = []history.Hit{}
		}
		return printJSON(hits)
	}
	if len(hits) == 0 {
		fmt.Fprintln(os.Stderr, "wrapi: nothing found")
		return nil
	}
	var rows [][]string
	for _, hit := range hits {
		text := snippet(hit.Entry.Prompt, re, 70)
		who := paint(cYou, "you")
		if text == "" {
			if text = snippet(hit.Entry.Answer, re, 70); text != "" {
				who = hit.Entry.Driver
			} else {
				text, who = snippet(hit.Entry.Error, re, 70), paint(cErr, "error")
			}
		}
		rows = append(rows, []string{paint(cAcc, fmt.Sprintf("%s#%d", hit.Conversation, hit.Turn)), paint(cDim, when(hit.Entry.Time)), who, printable(text)})
	}
	table(os.Stdout, []string{"WHERE", "TIME", "WHO", "MATCH"}, rows)
	if more > 0 {
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, fmt.Sprintf("… and %d more (-n)", more)))
	}
	return nil
}

func historyExport(h *history.Store, prof, id, format, out string) error {
	v, err := h.View(prof, id)
	if err != nil {
		return err
	}
	c, entries := v.Conversation, v.Entries
	var text string
	switch format {
	case "md", "markdown":
		text = history.Markdown(c, entries, v.First)
	case "json":
		if entries == nil {
			entries = []history.Entry{}
		}
		b, err := jsonIndent(map[string]any{"conversation": c, "entries": entries})
		if err != nil {
			return err
		}
		text = string(b) + "\n"
	default:
		return usageError(fmt.Sprintf("unknown format %q (want md or json)", format))
	}
	if out == "" || out == "-" {
		fmt.Print(text)
		return nil
	}
	// The history is private; so is what is exported from it.
	return os.WriteFile(out, []byte(text), 0o600)
}

func (x *cli) historyStats(h *history.Store, prof string) error {
	st, err := h.Stat(prof)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(st)
	}
	size := fmt.Sprintf("%.1f MiB", float64(st.Bytes)/(1<<20))
	if st.MaxBytes > 0 {
		size += paint(cDim, fmt.Sprintf(" of %d MiB", st.MaxBytes>>20))
	}
	table(os.Stdout, nil, [][]string{
		{paint(cAcc, "directory"), st.Root},
		{paint(cAcc, "conversations"), fmt.Sprint(st.Conversations)},
		{paint(cAcc, "exchanges"), fmt.Sprintf("%d (%d failed)", st.Exchanges, st.Errors)},
		{paint(cAcc, "size"), size},
		{paint(cAcc, "from"), when(st.First)},
		{paint(cAcc, "to"), when(st.Last)},
	})
	if len(st.Drivers) > 0 {
		var rows [][]string
		for _, d := range sortedKeys(st.Drivers) {
			rows = append(rows, []string{"  " + d, fmt.Sprint(st.Drivers[d])})
		}
		fmt.Println()
		table(os.Stdout, []string{"SITE", "EXCHANGES"}, rows)
	}
	return nil
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Most used first.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && (m[keys[j]] > m[keys[j-1]] || m[keys[j]] == m[keys[j-1]] && keys[j] < keys[j-1]); j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// --- carrying a conversation over ---

// carryReserve is room left in the first message for the system prompt and
// the notes of the site.
const carryReserve = 4000

// summaryRoom is room for the summary of the older part of a conversation.
const summaryRoom = 2500

// carryOver builds the context that continues conversation id (or the part of
// it that ID#N names) on the sites of spec: the conversation as a transcript, its older part summarized by
// those sites when it is too long to send whole.
func (x *cli) carryOver(ctx context.Context, id, spec string, prompt string) (string, error) {
	v, err := readHistory().View("", id)
	if err != nil {
		return "", err
	}
	c, entries := v.Conversation, v.Talk()
	if len(entries) == 0 {
		return "", fmt.Errorf("%s has no answered exchanges to carry over", c.ID)
	}
	drivers, err := x.api().Pick(ctx, spec)
	if err != nil {
		return "", err
	}
	limit := client.PromptLimit(drivers)
	if limit == 0 {
		limit = 12000
	}
	budget := limit - len(prompt) - carryReserve
	if budget < 1000 {
		return "", fmt.Errorf("the prompt leaves no room for the conversation in a message of %d characters", limit)
	}
	older, recent := history.Split(entries, budget)
	summary := ""
	if len(older) > 0 {
		older, recent = history.Split(entries, budget-summaryRoom)
		if summary, err = x.summarize(ctx, older, spec, limit); err != nil {
			return "", fmt.Errorf("summarizing the older part of %s: %w", c.ID, err)
		}
	}
	return history.CarryContext(summary, recent), nil
}

func (x *cli) summarize(ctx context.Context, older []history.Entry, spec string, limit int) (string, error) {
	const ask = "Summarize the following conversation between a user and an assistant in at most 300 words. Keep facts, decisions, names, code and open questions. Reply with the summary only.\n\n"
	text := history.Transcript(older)
	if room := limit - len(ask) - 200; len(text) > room {
		text = text[len(text)-room:]
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
	}
	var out apiAnswer
	err := x.api().Call(ctx, "POST", "/v1/ask", map[string]any{"prompt": ask + text, "driver": spec, "ephemeral": true, "system": "none"}, &out)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out.Answer) == "" {
		return "", errors.New("the summary came back empty")
	}
	return out.Answer, nil
}

// continueSession is the id of a conversation carried over from another.
func continueSession() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "cont-" + hex.EncodeToString(b)
}

func jsonIndent(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n"), err
}
