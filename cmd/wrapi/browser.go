package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"wrapi/internal/browser"
)

// browserAreaVerbs lists the verbs of an area.
func browserAreaVerbs(area string) (out []string) {
	for _, o := range browser.Ops {
		if o.Area == area {
			out = append(out, o.Verb)
		}
	}
	return out
}

func opArgs(o *browser.Op) string {
	var out []string
	for _, a := range o.Args {
		w := strings.ToUpper(a.Name)
		if a.Type == "boolean" {
			w = "--" + a.Name
		}
		if !a.Required {
			w = "[" + w + "]"
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// browserHelp shows the areas, or the operations of the one that was named.
func browserHelp(w io.Writer, x *cli) {
	area := ""
	for _, a := range append([]string{x.cmd.name}, x.raw...) {
		if browser.AreaAbout[a] != "" {
			area = a
			break
		}
	}
	var rows [][]string
	if area == "" {
		fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Areas"))
		for _, a := range browser.Areas() {
			rows = append(rows, []string{"  " + paint(cAcc, a), browser.AreaAbout[a], paint(cDim, strings.Join(browserAreaVerbs(a), " | "))})
		}
		table(w, nil, rows)
		fmt.Fprintf(w, `
%s
  wrapi browser help AREA                    the commands of an area
  wrapi browser ext search dark reader       wrapi browser ext add ID | FILE.zip | DIR
  wrapi browser bookmarks add https://example.org Example "Bookmarks bar/Later"
  wrapi browser tabs open example.org        … tabs shot t3 -o page.png
  wrapi browser dev network t3 --reload      requests, ready for wrapi add --browser --curl

Values go in order or as name=value; - reads one from stdin. Every command is
POST /v1/browser/AREA/VERB with the arguments as JSON (GET /v1/browser/ops
lists them) and needs the admin key, which this command sends by itself.
`, paint(cAccB, "Use"))
		return
	}
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "wrapi browser "+area)+paint(cDim, "  "+browser.AreaAbout[area]))
	for i := range browser.Ops {
		o := &browser.Ops[i]
		if o.Area != area {
			continue
		}
		about := o.About
		if o.Danger {
			about += paint(cErr, "  (--yes)")
		}
		rows = append(rows, []string{"  " + paint(cAcc, o.Verb) + " " + opArgs(o), about})
		for _, a := range o.Args {
			rows = append(rows, []string{"", paint(cDim, "  "+a.Name+": "+a.About)})
		}
	}
	table(w, nil, rows)
}

func browserCmd(x *cli) error {
	x.client()
	yes := x.fs.Bool("yes", false, "confirm what cannot be undone or shows secrets")
	out := x.fs.String("o", "", "write the result to this `file` (- is stdout)")
	// The switches of all operations; each is only sent when it was given.
	flags := map[string]*bool{}
	for _, o := range browser.Ops {
		for _, a := range o.Args {
			if a.Type == "boolean" && flags[a.Name] == nil {
				flags[a.Name] = x.fs.Bool(a.Name, false, o.Area+" "+o.Verb+": "+a.About)
			}
		}
	}
	if x.cmd.name == "ext" {
		x.raw = append([]string{"ext"}, x.raw...)
	}
	if err := x.parse(); err != nil {
		return err
	}
	area := x.arg(0)
	switch area {
	case "", "status", "start", "stop", "restart":
		return x.browserState(area)
	case "help":
		x.raw = x.args[1:]
		browserHelp(os.Stdout, x)
		return nil
	}
	if x.arg(1) == "help" {
		browserHelp(os.Stdout, x)
		return nil
	}
	o, err := browser.Find(area, x.arg(1))
	if err != nil {
		return usageError(err.Error() + "; see `wrapi browser --help`")
	}
	var words []string
	if len(x.args) > 2 {
		words = x.args[2:]
	}
	var names []string
	for _, a := range o.Args {
		if a.Type != "boolean" {
			names = append(names, a.Name)
		}
	}
	// One text argument takes all the words: ext search dark reader.
	if len(names) == 1 && len(words) > 1 && names[0] == "query" {
		words = []string{strings.Join(words, " ")}
	}
	args, err := callArgs(names, words)
	if err != nil {
		return err
	}
	for name, v := range flags {
		if *v {
			args[name] = true
		}
	}
	for _, a := range o.Args {
		if v, ok := args[a.Name].(string); ok && a.Type == "path" {
			if args[a.Name], err = filepath.Abs(v); err != nil {
				return err
			}
		} else if ok && a.Type == "file" && !strings.Contains(v, "://") {
			// The server works in another directory. Ids are no files.
			if _, err := os.Stat(v); err == nil {
				if args[a.Name], err = filepath.Abs(v); err != nil {
					return err
				}
			}
		}
	}
	if *yes {
		args["yes"] = true
	}
	return x.browserRun(o, args, *out)
}

func (x *cli) browserRun(o *browser.Op, args map[string]any, file string) error {
	resp, err := x.api().Do(context.Background(), "POST", "/v1/browser/"+o.Area+"/"+o.Verb, args)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		_, p, _ := mime.ParseMediaType(cd)
		text := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/")
		if file == "" && !text && isTerminal(os.Stdout) {
			file = filepath.Base(orDefault(p["filename"], "download"))
			if _, err := os.Stat(file); err == nil {
				return fmt.Errorf("%s is there already; name another file with -o", file)
			}
		}
		return save(file, resp.Body)
	}
	var out struct {
		Result any `json:"result"`
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return err
	}
	if t, ok := out.Result.(string); ok && !x.json {
		return save(file, strings.NewReader(t+"\n"))
	}
	if file != "" && file != "-" {
		b, err := json.MarshalIndent(out.Result, "", "  ")
		if err != nil {
			return err
		}
		return save(file, strings.NewReader(string(b)+"\n"))
	}
	list, ok := out.Result.([]any)
	if x.json || !ok || len(o.Columns) == 0 {
		return printJSON(out.Result)
	}
	if len(list) == 0 {
		fmt.Println(paint(cDim, "nothing"))
		return nil
	}
	var rows [][]string
	for _, v := range list {
		m, _ := v.(map[string]any)
		row := make([]string, len(o.Columns))
		for i, c := range o.Columns {
			row[i] = cell(c, m[c])
			if i == 0 {
				row[i] = paint(cAcc, row[i])
			}
		}
		rows = append(rows, row)
	}
	head := make([]string, len(o.Columns))
	for i, c := range o.Columns {
		head[i] = strings.ToUpper(strings.ReplaceAll(c, "_", " "))
	}
	table(os.Stdout, head, rows)
	return nil
}

// cell shows one value of a list.
func cell(column string, v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case bool:
		if t {
			return "yes"
		}
		return "no"
	case json.Number:
		if n, err := t.Int64(); err == nil && strings.HasSuffix(column, "_bytes") {
			return humanBytes(n)
		}
		if f, err := t.Float64(); err == nil && f != float64(int64(f)) {
			return strconv.FormatFloat(f, 'f', 1, 64)
		}
		return t.String()
	case string:
		limit := 60
		if column == "password" || column == "value" || column == "id" {
			limit = 1000
		}
		return clip(strings.Join(strings.Fields(t), " "), limit)
	}
	b, _ := json.Marshal(v)
	return clip(string(b), 60)
}

// save writes a result to a file only the user can read, or to stdout.
func save(file string, r io.Reader) error {
	if file == "" || file == "-" {
		_, err := io.Copy(os.Stdout, r)
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s %s\n", file, paintTo(os.Stderr, cDim, humanBytes(n)))
	return nil
}

func (x *cli) browserState(verb string) error {
	var out struct {
		State   string `json:"state"`
		Profile string `json:"profile"`
		Path    string `json:"path"`
	}
	var err error
	if verb == "" || verb == "status" {
		err = x.get("/v1/browser", &out)
	} else {
		err = x.post("/v1/browser", map[string]any{"action": verb}, &out)
	}
	if err != nil {
		return err
	}
	return x.done(out, fmt.Sprintf("%s  profile %s  %s", paint(cAccB, out.State), out.Profile, paint(cDim, out.Path)))
}
