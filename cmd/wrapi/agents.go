package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"wrapi/internal/agents"
)

var agentsVerbs = []string{"list", "show", "categories", "add", "remove"}

// How the values are colored; "" leaves them plain.
var (
	agentCategoryColor = map[string]string{"terminal": cAccB, "editor": cYou, "cloud": cAcc, "framework": cBold, "legacy": cDim}
	agentPriceColor    = map[string]string{"open": cAccB, "paid": cYou}
	agentVerdictColor  = map[string]string{"solid": cAccB, "limited": cYou, "dead": cErr}
	agentMCPColor      = map[string]string{"harness": cAccB, "command": cAccB, "file": cAcc, "manual": cYou, "none": cDim}
	agentModelText     = map[string]string{"own": "own models", "byok": "bring your own key", "local": "local models"}
)

func agentsHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"list", "every agent harness, categorized and summarized (-category, -price, -mcp, -all)"},
		{"show ID", "everything known about one agent, and how to connect WRAPI to it"},
		{"categories", "what the categories, prices, verdicts and ways to connect mean"},
		{"add ID", "connect WRAPI: its tools as an MCP server, plus its skills where the agent loads them"},
		{"remove ID", "undo add"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s %s\n", paint(cDim, "mcp:"), "harness | command: through the agent's own command · file: into its config file · manual: by hand · none: no MCP")
	fmt.Fprintf(w, "%s a harness that takes a custom model endpoint can also run on WRAPI's web AIs: `wrapi agents show ID` says how.\n", paint(cDim, "model:"))
	fmt.Fprintf(w, "\n%s the facts are a snapshot: prices, commands and config paths change. `show ID` links the agent's own page.\n", paint(cErr, "Note:"))
}

func agentsCmd(x *cli) error {
	category := x.fs.String("category", "", "only this `category`: "+strings.Join(agents.Categories, ", "))
	price := x.fs.String("price", "", "only agents at this `price`: "+strings.Join(agents.Prices, ", "))
	mcp := x.fs.String("mcp", "", "only agents WRAPI connects to this way: "+strings.Join(agents.Connects, ", "))
	all := x.fs.Bool("all", false, "include the dead ones")
	dry := x.fs.Bool("dry-run", false, "add, remove: only print what would be done")
	noSkills := x.fs.Bool("no-skills", false, "add: only register the MCP server, do not copy the skills")
	if err := x.withJSON().parse(); err != nil {
		return err
	}
	switch verb := orDefault(x.arg(0), "list"); verb {
	case "list", "ls":
		return x.agentsList(agents.Filter{Category: *category, Price: *price, MCP: *mcp, All: *all})
	case "show":
		if x.arg(1) == "" {
			return usageError("usage: wrapi agents show ID")
		}
		return x.agentsShow(x.arg(1))
	case "categories":
		return x.agentsLegend()
	case "add", "remove":
		if x.arg(1) == "" {
			return usageError("usage: wrapi agents " + verb + " ID   (see wrapi agents list)")
		}
		return x.agentsConnect(verb, x.arg(1), *dry, *noSkills)
	default:
		return usageError(fmt.Sprintf("unknown verb %q (see `wrapi agents --help`)", verb))
	}
}

func (x *cli) agentsList(f agents.Filter) error {
	for _, c := range []struct {
		what, got string
		ok        []string
	}{
		{"category", f.Category, agents.Categories}, {"price", f.Price, agents.Prices}, {"mcp", f.MCP, agents.Connects},
	} {
		if c.got != "" && !contains(c.ok, c.got) {
			return usageError(fmt.Sprintf("unknown %s %q (one of: %s)", c.what, c.got, strings.Join(c.ok, ", ")))
		}
	}
	as, err := agents.Catalog()
	if err != nil {
		return err
	}
	var sel []agents.Agent
	for _, a := range as {
		if f.Match(a) {
			sel = append(sel, a)
		}
	}
	if x.json {
		if sel == nil {
			sel = []agents.Agent{}
		}
		return printJSON(sel)
	}
	var rows [][]string
	for _, a := range sel {
		id := paint(agentVerdictColor[a.Verdict], a.ID)
		if a.Bin != "" {
			if _, err := exec.LookPath(a.Bin); err == nil {
				id += paint(cDim, " ✓")
			}
		}
		rows = append(rows, []string{id, paint(agentCategoryColor[a.Category], a.Category), paint(agentPriceColor[a.Price], a.Price),
			strings.Join(a.Models, "+"), paint(agentMCPColor[a.MCP], a.MCP), clip(a.Summary, 72)})
	}
	table(os.Stdout, []string{"ID", "CATEGORY", "PRICE", "MODELS", "MCP", "WHAT IT IS"}, rows)
	fmt.Println(paint(cDim, fmt.Sprintf("%d agents; ✓ installed; `wrapi agents show ID` for details, `wrapi agents add ID` to connect WRAPI", len(sel))))
	return nil
}

func (x *cli) agentsShow(id string) error {
	a, err := agents.Find(id)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(a)
	}
	var models []string
	for _, m := range a.Models {
		models = append(models, agentModelText[m])
	}
	fmt.Printf("%s %s\n\n", paint(agentVerdictColor[a.Verdict], a.Label), paint(cDim, "("+a.ID+")"))
	rows := [][]string{
		{paint(cDim, "category"), paint(agentCategoryColor[a.Category], a.Category) + paint(cDim, " — "+agents.CategoryAbout[a.Category])},
		{paint(cDim, "price"), paint(agentPriceColor[a.Price], a.Price) + paint(cDim, " — "+agents.PriceAbout[a.Price])},
		{paint(cDim, "models"), strings.Join(models, ", ")},
		{paint(cDim, "verdict"), paint(agentVerdictColor[a.Verdict], a.Verdict) + paint(cDim, " — "+agents.VerdictAbout[a.Verdict])},
		{paint(cDim, "what it is"), a.Summary},
	}
	if a.License != "" {
		rows = append(rows, []string{paint(cDim, "license"), a.License})
	}
	rows = append(rows, []string{paint(cDim, "url"), paint(cURL, a.URL)})
	rows = append(rows, []string{paint(cDim, "mcp"), x.mcpHow(a)})
	if a.Endpoint != "" {
		rows = append(rows, []string{paint(cDim, "wrapi as its model"), a.Endpoint})
	}
	table(os.Stdout, nil, rows)
	if a.MCP == "harness" || a.MCP == "command" || a.MCP == "file" {
		fmt.Printf("\n%s\n", paint(cDim, "wrapi agents add "+a.ID))
	}
	return nil
}

func (x *cli) agentsLegend() error {
	var rows [][]string
	row := func(value string, color map[string]string, about map[string]string) {
		rows = append(rows, []string{paint(color[value], value), about[value]})
	}
	for _, c := range agents.Categories {
		row(c, agentCategoryColor, agents.CategoryAbout)
	}
	for _, p := range agents.Prices {
		row(p, agentPriceColor, agents.PriceAbout)
	}
	for _, v := range agents.Verdicts {
		row(v, agentVerdictColor, agents.VerdictAbout)
	}
	for _, m := range agents.Connects {
		row(m, agentMCPColor, agents.ConnectAbout)
	}
	table(os.Stdout, []string{"VALUE", "MEANS"}, rows)
	fmt.Println(paint(cDim, "models: own = the vendor's model only · byok = bring your own key, any API provider · local = Ollama and friends"))
	return nil
}

// mcpHow says, for show, how WRAPI's tools attach to the agent.
func (x *cli) mcpHow(a agents.Agent) string {
	switch a.MCP {
	case "harness", "command":
		if h, ok := harnessFor(a); ok {
			return "its own command: " + shellLine(h.command(h.add))
		}
	case "file":
		return "its config file: ~/" + a.File
	case "manual":
		return "by hand: " + a.Hint
	}
	return "none"
}

// harnessFor is the built-in harness row of an agent (mcp "harness"), or
// one built from the catalog entry (mcp "command").
func harnessFor(a agents.Agent) (harness, bool) {
	if a.MCP == "harness" {
		if at := slices.IndexFunc(harnesses, func(h harness) bool { return h.name == a.ID }); at >= 0 {
			return harnesses[at], true
		}
		return harness{}, false
	}
	if a.MCP == "command" && a.Bin != "" && len(a.Command) > 0 && len(a.Remove) > 0 {
		return harness{name: a.ID, bin: a.Bin, add: a.Command, remove: a.Remove, skills: a.Skills}, true
	}
	return harness{}, false
}

func (x *cli) agentsConnect(verb, id string, dry, noSkills bool) error {
	a, err := agents.Find(id)
	if err != nil {
		return err
	}
	exe, _ := os.Executable()
	exe = orDefault(exe, "wrapi")
	switch a.MCP {
	case "none":
		how := ""
		if a.Endpoint != "" {
			how = " It can still run on WRAPI's web AIs as its model: " + a.Endpoint
		}
		return usageError(fmt.Sprintf("%s has no MCP support, so WRAPI's tools cannot be added.%s", a.Label, how))
	case "manual":
		snippet, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"wrapi": agents.Server(exe, "std")}})
		text := fmt.Sprintf("%s: WRAPI is added by hand.\n%s\n%s", a.Label, a.Hint, snippet)
		return x.done(map[string]any{"agent": a.ID, "action": verb, "how": "manual", "hint": a.Hint, "snippet": json.RawMessage(snippet)}, text)
	case "file":
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path := a.ConfigPath(home)
		text := fmt.Sprintf("%s: %s removed from %s", a.Label, agents.Name, path)
		if verb == "add" {
			text = fmt.Sprintf("%s: %s written into %s", a.Label, agents.Name, path)
		}
		if dry {
			return x.done(map[string]any{"agent": a.ID, "action": verb, "file": path}, fmt.Sprintf("wrapi agents %s %s   -> %s", verb, a.ID, path))
		}
		backup, err := agents.WriteConfig(path, a.FileKey, a.FileShape, exe, verb == "add")
		if errors.Is(err, agents.ErrNotConnected) {
			return fmt.Errorf("%s is not registered in %s", agents.Name, path)
		}
		if err != nil {
			return err
		}
		if backup != "" {
			text += "\nbackup: " + backup
		}
		return x.done(map[string]any{"agent": a.ID, "action": verb, "file": path, "backup": backup}, text)
	}
	h, ok := harnessFor(a)
	if !ok {
		return fmt.Errorf("%s: no way to connect (catalog error)", a.ID)
	}
	return x.harnessAct(verb, h, dry, noSkills)
}
