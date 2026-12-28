package agent

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	mapFiles  = 3000      // files a map looks at
	mapSource = 512 << 10 // larger files are generated or data
	mapOthers = 15        // other files named per directory
	mapUnits  = 16000     // longest map
	// Shares of the first message.
	firstMap          = 6000
	firstInstructions = 8000
)

// instructionFiles are read for the agent, most general first.
var instructionFiles = []string{"AGENTS.md", "CLAUDE.md", ".wrapi/instructions.md"}

// instructions returns what the directory tells agents, in at most n units,
// or "". Only the files themselves count: imports in them are not followed,
// and nothing outside the directory is read, because all of it goes to the
// site.
func (w *Workspace) instructions(n int) string {
	var names, texts []string
	seen := map[string]bool{"": true, "@AGENTS.md": true}
	for _, name := range instructionFiles {
		p, err := w.resolve(name)
		if err != nil {
			continue
		}
		text, err := w.load(p)
		// CLAUDE.md is often a link to AGENTS.md or a copy.
		if text = strings.TrimSpace(text); err != nil || seen[text] {
			continue
		}
		seen[text] = true
		names, texts = append(names, name), append(texts, text)
	}
	var b strings.Builder
	for i, text := range texts {
		head := "PROJECT INSTRUCTIONS from " + names[i] + " (the TASK goes first):\n"
		share := (n-Units(b.String()))/(len(texts)-i) - Units(head) - 1
		if share < 100 {
			continue
		}
		b.WriteString(head + clipLines(text, share, "[… cut; for the rest: @read "+names[i]+"]") + "\n")
	}
	return b.String()
}

// clipLines shortens text to n units at the end of a line and adds mark.
func clipLines(s string, n int, mark string) string {
	if Units(s) <= n {
		return s
	}
	n -= Units(mark)
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if n -= Units(l); n < 0 {
			break
		}
		b.WriteString(l)
	}
	return b.String() + mark
}

// mapped is a source file with its symbols, or the other files of a
// directory.
type mapped struct {
	name    string
	lines   int
	symbols []string
	others  []string
	more    int
}

func (m *mapped) line(symbols int) string {
	if m.lines == 0 {
		s := m.name + " " + strings.Join(m.others, " ")
		if m.more > 0 {
			s += fmt.Sprintf(" … %d more", m.more)
		}
		return s
	}
	s := fmt.Sprintf("%s (%d lines)", m.name, m.lines)
	syms := m.symbols[:min(len(m.symbols), symbols)]
	if len(syms) > 0 {
		s += ": " + strings.Join(syms, " ")
	}
	if left := len(m.symbols) - len(syms); left > 0 {
		s += fmt.Sprintf(" … %d more", left)
	}
	return s
}

// Map lists the files below a path with their top-level symbols and the
// lines these begin at, in at most n units: what does not fit is left out,
// symbols first. source tells whether any file has symbols.
func (w *Workspace) Map(ctx context.Context, arg string, n int) (text string, source bool, err error) {
	if strings.TrimSpace(arg) == "" {
		arg = "."
	}
	p, err := w.resolve(arg)
	if err != nil {
		return "", false, err
	}
	root := filepath.ToSlash(p)
	var entries []*mapped
	dirs := map[string]*mapped{}
	count, most := 0, 0
	err = fs.WalkDir(w.root.FS(), root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if p == root {
				return err
			}
			return nil
		}
		name := d.Name()
		if p != root && (strings.HasPrefix(name, ".") || skipDirs[name] || secret(name)) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if count++; count > mapFiles {
			return fs.SkipAll
		}
		if find := symbolsOf(name); find != nil {
			if info, err := d.Info(); err == nil && info.Size() <= mapSource {
				if text, err := w.load(filepath.FromSlash(p)); err == nil {
					text = strings.ReplaceAll(text, "\r\n", "\n")
					m := &mapped{name: p, lines: strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1, symbols: find(text)}
					most = max(most, len(m.symbols))
					entries = append(entries, m)
					return nil
				}
			}
		}
		dir := path.Dir(p)
		m := dirs[dir]
		if m == nil {
			m = &mapped{name: dir + "/:"}
			if dir == "." {
				m.name = "./:"
			}
			dirs[dir] = m
			entries = append(entries, m)
		}
		if len(m.others) < mapOthers {
			m.others = append(m.others, name)
		} else {
			m.more++
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	if len(entries) == 0 {
		return "(no files)", false, nil
	}
	end := ""
	if count > mapFiles {
		end = fmt.Sprintf("\n[… only the first %d files; @map DIR for a part]", mapFiles)
	}
	render := func(symbols int) string {
		var lines []string
		for _, m := range entries {
			lines = append(lines, m.line(symbols))
		}
		text := strings.Join(lines, "\n") + end
		if symbols < most {
			text += "\n[symbols left out; @map DIR or @map FILE shows more]"
		}
		return text
	}
	if text = render(most); Units(text) <= n {
		return text, most > 0, nil
	}
	// The most symbols per file that fit, else only names.
	k := sort.Search(most, func(k int) bool { return Units(render(k+1)) > n })
	if k > 0 {
		return render(k), true, nil
	}
	text = strings.Join(byDir(entries), "\n") + end + "\n[symbols left out; @map DIR or @map FILE shows them]"
	return clipLines(text, n, "[… more left out; @map DIR for a part]"), most > 0, nil
}

// byDir names all files, one line per directory.
func byDir(entries []*mapped) []string {
	var order []string
	names := map[string][]string{}
	add := func(dir string, more ...string) {
		if names[dir] == nil {
			order = append(order, dir)
		}
		names[dir] = append(names[dir], more...)
	}
	for _, m := range entries {
		if m.lines > 0 {
			dir, file := path.Split(m.name)
			if dir == "" {
				dir = "./"
			}
			add(dir+":", file)
			continue
		}
		add(m.name, m.others...)
		if m.more > 0 {
			add(m.name, fmt.Sprintf("(%d more)", m.more))
		}
	}
	var out []string
	for _, d := range order {
		out = append(out, d+" "+strings.Join(names[d], " "))
	}
	return out
}

// symbolsOf returns what finds the top-level symbols of a file, nil when
// its language is unknown. Tests are only named: their symbols help little.
func symbolsOf(name string) func(string) []string {
	if strings.HasSuffix(name, "_test.go") {
		return nil
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".go" {
		return goSymbols
	}
	res := symbolRE[ext]
	if res == nil {
		return nil
	}
	return func(text string) []string {
		var out []string
		for i, l := range strings.Split(text, "\n") {
			for _, re := range res {
				if m := re.FindStringSubmatch(l); m != nil && !cKeyword[m[1]] {
					out = append(out, fmt.Sprintf("%s:%d", strings.Join(strings.Fields(m[1]), " "), i+1))
					break
				}
			}
		}
		return out
	}
}

// goSymbols lists functions, methods and types; a file that does not
// compile gives those before the error.
func goSymbols(text string) []string {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, "", text, parser.SkipObjectResolution)
	if f == nil {
		return nil
	}
	var out []string
	add := func(name string, pos token.Pos) {
		out = append(out, fmt.Sprintf("%s:%d", name, fset.Position(pos).Line))
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				t := d.Recv.List[0].Type
				if s, ok := t.(*ast.StarExpr); ok {
					t = s.X
				}
				switch g := t.(type) { // generic receivers
				case *ast.IndexExpr:
					t = g.X
				case *ast.IndexListExpr:
					t = g.X
				}
				if id, ok := t.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			add(name, d.Pos())
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if t, ok := s.(*ast.TypeSpec); ok {
					add(t.Name.Name, t.Pos())
				}
			}
		}
	}
	return out
}

// cKeyword are words that look like a function to the C pattern.
var cKeyword = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "return": true, "else": true, "sizeof": true, "defined": true}

// symbolRE finds declarations at the beginning of a line, by extension.
var symbolRE = func() map[string][]*regexp.Regexp {
	js := []*regexp.Regexp{
		regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(?:function\s*\*?|class|interface|enum|namespace)\s+([\w$]+)`),
		regexp.MustCompile(`^(?:export\s+)?(?:declare\s+)?type\s+([\w$]+)[^=]*=`),
		regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+([\w$]+)[^=]*=\s*(?:async\b\s*)?(?:function\b|\(|[\w$]+\s*=>)`),
		regexp.MustCompile(`^export\s+(?:const|let|var)\s+([\w$]+)`),
	}
	py := []*regexp.Regexp{regexp.MustCompile(`^(?:async\s+)?(?:def|class)\s+(\w+)`)}
	rust := []*regexp.Regexp{
		regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:(?:default|const|async|unsafe|extern(?:\s+"[^"]*")?)\s+)*(?:fn|struct|enum|trait|union|type|mod|macro_rules!)\s+(\w+)`),
		regexp.MustCompile(`^(?:unsafe\s+)?(impl\b[^{]*[^{\s])`),
	}
	c := []*regexp.Regexp{
		regexp.MustCompile(`^(?:typedef\s+)?(?:struct|enum|union|class|namespace)\s+(\w+)[^;()]*$`),
		regexp.MustCompile(`^[A-Za-z_][\w\s*&:<>,~]*?[\s*&:~](\w+)\s*\([^;]*$`),
	}
	header := append(c[:len(c):len(c)], regexp.MustCompile(`^[A-Za-z_][\w\s*&:<>,~]*?[\s*&:~](\w+)\s*\(.*\)[^()]*;\s*$`))
	sh := []*regexp.Regexp{regexp.MustCompile(`^(?:function\s+)?([\w:.-]+)\s*\(\)`)}
	out := map[string][]*regexp.Regexp{".py": py, ".rs": rust}
	for _, e := range []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts"} {
		out[e] = js
	}
	for _, e := range []string{".c", ".cc", ".cpp", ".cxx"} {
		out[e] = c
	}
	for _, e := range []string{".h", ".hh", ".hpp"} {
		out[e] = header
	}
	for _, e := range []string{".sh", ".bash", ".zsh"} {
		out[e] = sh
	}
	return out
}()
