package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"wrapi/internal/driver"
	"wrapi/internal/prompts"
)

var promptVerbs = []string{"list", "show", "compose", "new", "path", "check", "install"}

func userPrompts() string { return filepath.Join(configDir(), "prompts") }

// promptDirs are the directories of prompts on disk, in the order they are
// searched; project is .wrapi/prompts of a project ("": none).
func promptDirs(project string) []string {
	dirs := filepath.SplitList(os.Getenv("WRAPI_PROMPTS_DIR"))
	dirs = append(dirs, userPrompts())
	if project != "" {
		dirs = append(dirs, filepath.Join(project, ".wrapi", "prompts"))
	}
	return dirs
}

// promptLibrary finds prompts: WRAPI_PROMPTS_DIR, the user's, those of the
// project in dir (the working directory when empty), the built-in ones. The
// user's come before the project's, so a project cannot quietly replace a
// system prompt the user chose.
func promptLibrary(dir string) *prompts.Library {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	return libraryOf(promptDirs(dir))
}

// serverPrompts is the library of the server, which has no project.
func serverPrompts() *prompts.Library { return libraryOf(promptDirs("")) }

func libraryOf(dirs []string) *prompts.Library {
	l := &prompts.Library{}
	for _, d := range dirs {
		if d != "" {
			l.Sources = append(l.Sources, prompts.Dir(d))
		}
	}
	l.Sources = append(l.Sources, prompts.Builtin())
	return l
}

// promptChoice holds the -system, -role and -context flags of a command.
type promptChoice struct{ system, role, context string }

func (x *cli) promptFlags() *promptChoice {
	p := &promptChoice{}
	x.fs.StringVar(&p.system, "system", "", "system prompt of new conversations: `name`s (a,b), text, auto (the default one) or none (see wrapi prompt list)")
	x.fs.StringVar(&p.role, "role", "", "`role` to take on: names of role prompts (coder, reviewer, …) or text")
	x.fs.StringVar(&p.context, "context", "", "`context` to give: names of context prompts or text")
	return p
}

// choice resolves the names of the flags with the prompts of the project in
// dir, so that the server gets their text. A nil choice (no flags, as when the
// MCP server builds the request) resolves like empty flags.
func (p *promptChoice) choice(dir string) (prompts.Choice, error) {
	if p == nil {
		p = &promptChoice{}
	}
	return promptLibrary(dir).ResolveChoice(prompts.Choice{System: p.system, Role: p.role, Context: p.context})
}

// body adds the choice to a request.
func (p *promptChoice) body(dir string, body map[string]any) error {
	c, err := p.choice(dir)
	if err != nil {
		return err
	}
	body["system"], body["role"], body["context"] = c.System, c.Role, c.Context
	return nil
}

// findPrompt accepts KIND/NAME or a bare name of any kind.
func findPrompt(l *prompts.Library, name string) (*prompts.Prompt, error) {
	if strings.Contains(name, "/") {
		return l.Get(name)
	}
	for _, kind := range []string{prompts.KindSystem, prompts.KindRole, prompts.KindContext, prompts.KindTask, prompts.KindDriver, prompts.KindSoul} {
		if p, err := l.Get(kind + "/" + name); err == nil {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w %q (see wrapi prompt list)", prompts.ErrUnknown, name)
}

func promptCmd(x *cli) error {
	x.withJSON()
	p := x.promptFlags()
	drv := x.fs.String("driver", "", "compose: the `driver` (site) whose notes go with the system prompt (default: the configured one)")
	dir := x.fs.String("C", "", "project `directory` whose .wrapi/prompts are searched (default: the working directory)")
	project := x.fs.Bool("project", false, "new: create the prompt in .wrapi/prompts of the project instead of your own")
	force := x.fs.Bool("force", false, "new, install: replace a `file` that exists")
	to := x.fs.String("to", ".", "install: the `directory` that receives the files (default: the working directory)")
	if err := x.parse(); err != nil {
		return err
	}
	verb := orDefault(x.arg(0), "list")
	var rest []string
	if len(x.args) > 1 {
		rest = x.args[1:]
	}
	l := promptLibrary(*dir)
	switch verb {
	case "list":
		return x.promptList(l, rest)
	case "show":
		if len(rest) != 1 {
			return usageError("usage: wrapi prompt show NAME")
		}
		pr, err := findPrompt(l, rest[0])
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(pr)
		}
		fmt.Println(pr.Text)
		return nil
	case "compose":
		return x.promptCompose(l, p, *drv)
	case "new":
		if len(rest) != 1 {
			return usageError("usage: wrapi prompt new KIND/NAME   (e.g. role/dba)")
		}
		return x.promptNew(rest[0], *dir, *project, *force)
	case "path":
		base := *dir
		if base == "" {
			base, _ = os.Getwd()
		}
		var rows [][]string
		var out []map[string]any
		for _, d := range promptDirs(base) {
			_, err := os.Stat(d)
			rows = append(rows, []string{d, map[bool]string{true: paint(cAcc, "exists"), false: paint(cDim, "absent")}[err == nil]})
			out = append(out, map[string]any{"dir": d, "exists": err == nil})
		}
		if x.json {
			return printJSON(out)
		}
		table(os.Stdout, []string{"DIRECTORY", "STATE"}, rows)
		fmt.Println(paint(cDim, "then the built-in prompts"))
		return nil
	case "check":
		return x.promptCheck(l)
	case "install":
		return x.promptInstall(l, *to, *force)
	}
	return usageError("usage: wrapi prompt [" + strings.Join(promptVerbs, "|") + "]")
}

func (x *cli) promptList(l *prompts.Library, kinds []string) error {
	list, err := l.List()
	if err != nil {
		return err
	}
	if len(kinds) > 0 {
		var keep []prompts.Prompt
		for _, pr := range list {
			for _, k := range kinds {
				if pr.Kind() == strings.TrimSuffix(k, "/") {
					keep = append(keep, pr)
				}
			}
		}
		list = keep
	}
	if x.json {
		return printJSON(list)
	}
	var rows [][]string
	for _, pr := range list {
		src := pr.Source
		if src != "built-in" {
			src = paint(cAcc, src)
		} else {
			src = paint(cDim, src)
		}
		rows = append(rows, []string{paint(cAccB, pr.Name), pr.About, src})
	}
	table(os.Stdout, []string{"NAME", "ABOUT", "SOURCE"}, rows)
	return nil
}

// offlineDrivers loads the driver specs without a server.
func offlineDrivers() (*driver.Registry, error) {
	return driver.LoadWith(wrapperStore().Drivers(), os.Getenv("WRAPI_DRIVER"), filepath.Join(configDir(), "drivers"), os.Getenv("WRAPI_DRIVERS_DIR"))
}

func (x *cli) promptCompose(l *prompts.Library, p *promptChoice, drv string) error {
	reg, err := offlineDrivers()
	if err != nil {
		return err
	}
	spec := reg.Default()
	if drv != "" {
		if spec, err = reg.Get(drv); err != nil {
			return err
		}
	}
	c := prompts.Choice{System: p.system, Role: p.role, Context: p.context}
	if c.System == "" {
		c.System = os.Getenv("WRAPI_SYSTEM")
	}
	text, err := l.Compose(c, prompts.Site{ID: spec.ID, Label: spec.Label})
	if err != nil {
		return err
	}
	n, limit := units(text), spec.Followup.MaxChars
	if x.json {
		return printJSON(map[string]any{"driver": spec.ID, "text": text, "chars": n, "max_chars": limit})
	}
	fmt.Println(text)
	size := fmt.Sprintf("%d characters", n)
	if limit > 0 {
		size += fmt.Sprintf(" of the %d %s takes per message", limit, spec.ID)
	}
	fmt.Fprintln(os.Stderr, paint(cDim, "── "+size))
	return nil
}

func units(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xffff {
			n++
		}
	}
	return n
}

func (x *cli) promptNew(name, dir string, project, force bool) error {
	name = strings.TrimSuffix(name, ".md")
	if !prompts.Valid(name) {
		return usageError("a prompt is named KIND/NAME in lower case, e.g. role/dba or system/terse")
	}
	base := userPrompts()
	if project {
		if dir == "" {
			dir, _ = os.Getwd()
		}
		base = filepath.Join(dir, ".wrapi", "prompts")
	}
	file := prompts.File(base, name)
	if _, err := os.Stat(file); err == nil && !force {
		return fmt.Errorf("%s exists (--force replaces it)", file)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	text := prompts.Template(name)
	// Start from the prompt it replaces, if there is one.
	if old, err := promptLibrary(dir).Get(name); err == nil {
		text = "---\nabout: " + old.About + "\n---\n\n" + old.Text + "\n"
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return err
	}
	return x.done(map[string]string{"created": file}, "created "+file)
}

// promptCheck reads every prompt and makes sure that the system prompt of
// each site leaves room for a message.
func (x *cli) promptCheck(l *prompts.Library) error {
	list, err := l.List()
	if err != nil {
		return err
	}
	type problem struct{ Name, Problem string }
	var problems []problem
	for _, pr := range list {
		full, err := l.Get(pr.Name)
		switch {
		case err != nil:
			problems = append(problems, problem{pr.Name, err.Error()})
		case strings.TrimSpace(full.Text) == "":
			problems = append(problems, problem{pr.Name, "empty"})
		}
	}
	reg, err := offlineDrivers()
	if err != nil {
		return err
	}
	for _, d := range reg.List() {
		id, _ := d["id"].(string)
		spec, err := reg.Get(id)
		if err != nil {
			continue
		}
		text, err := l.Compose(prompts.Choice{System: os.Getenv("WRAPI_SYSTEM")}, prompts.Site{ID: spec.ID, Label: spec.Label})
		if err != nil {
			problems = append(problems, problem{"driver " + id, err.Error()})
			continue
		}
		if limit := spec.Followup.MaxChars; limit > 0 && units(text) > limit/3 {
			problems = append(problems, problem{"driver " + id, fmt.Sprintf("the system prompt takes %d of the %d characters of a message", units(text), limit)})
		}
	}
	if x.json {
		if err := printJSON(map[string]any{"prompts": len(list), "problems": problems}); err != nil {
			return err
		}
	} else {
		for _, p := range problems {
			fmt.Printf("%s %s\n", paint(cErr, p.Name+":"), p.Problem)
		}
		if len(problems) == 0 {
			fmt.Printf("%d prompts, all fine\n", len(list))
		}
	}
	if len(problems) > 0 {
		return errors.New("some prompts have problems")
	}
	return nil
}

// promptInstall writes the soul pack into a directory as SOUL.md,
// MORALITY.md, …: the files agent harnesses and workspaces read. A file
// that is there already is kept, so a project's own AGENTS.md survives.
func (x *cli) promptInstall(l *prompts.Library, to string, force bool) error {
	names := x.args[1:]
	if x.arg(0) != "install" {
		names = x.args // install given through an alias
	}
	written, skipped, err := prompts.Install(l, to, names, force)
	if err != nil {
		return err
	}
	var text []string
	for _, w := range written {
		text = append(text, "wrote   "+w)
	}
	for _, s := range skipped {
		text = append(text, "kept    "+s+paint(cDim, "   (there already; --force overwrites)"))
	}
	if len(written)+len(skipped) > 0 {
		text = append(text, paint(cDim, "the pack: "+strings.Join(promptPackNames(), ", ")))
	}
	return x.done(map[string]any{"written": written, "kept": skipped}, strings.Join(text, "\n"))
}

func promptPackNames() (names []string) {
	for _, p := range prompts.Pack {
		names = append(names, p.File)
	}
	return names
}

// promptHelp explains the verbs and lists the soul pack.
func promptHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"list [KIND…]", "every prompt, with where it comes from"},
		{"show NAME", "the text of one prompt"},
		{"compose", "the system prompt a site gets (-driver, -role, -context, -task)"},
		{"new KIND/NAME", "a starting point for your own, in ~/.config/wrapi/prompts/"},
		{"path", "the directories of prompts, in the order they are searched"},
		{"check", "what is wrong with the prompts"},
		{"install [NAME…]", "the soul pack as SOUL.md, MORALITY.md, … into --to (default: here); a file that is there is kept"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "The soul pack"))
	fmt.Fprintf(w, "%s\n", paint(cDim, "who a Szmelc agent is and how it works: one mind, one document each. MORALITY outranks the rest."))
	rows = nil
	if list, err := promptLibrary("").List(); err == nil {
		for _, pr := range list {
			if file := prompts.PackFile(pr.Name); file != "" {
				rows = append(rows, []string{"  " + paint(cAccB, file), paint(cDim, pr.Name), pr.About})
			}
		}
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s\n", paint(cDim, "wrapi prompt install --to .          # the whole pack into this directory\nwrapi prompt install soul/atomic      # one document\nwrapi ask -system soul/skajnet …       # a document as the system prompt of a site"))
}
