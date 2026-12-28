package wrapper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"wrapi/internal/functions"
)

// envKey is the first variable of "A|B" that is set.
func envKey(names string) string {
	for _, n := range strings.Split(names, "|") {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

type apiDoc struct {
	OpenAPI string `json:"openapi"`
	Swagger string `json:"swagger"`
	Info    struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"info"`
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers"`
	Host     string   `json:"host"`
	BasePath string   `json:"basePath"`
	Schemes  []string `json:"schemes"`
	Paths    map[string]map[string]json.RawMessage
}

type apiParam struct {
	Ref         string         `json:"$ref"`
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Required    bool           `json:"required"`
	Description string         `json:"description"`
	Type        string         `json:"type"`
	Schema      map[string]any `json:"schema"`
}

type apiOp struct {
	ID          string     `json:"operationId"`
	Summary     string     `json:"summary"`
	Description string     `json:"description"`
	Parameters  []apiParam `json:"parameters"`
	RequestBody struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

func looksOpenAPI(b []byte) bool {
	var d apiDoc
	return json.Unmarshal(b, &d) == nil && (d.OpenAPI != "" || d.Swagger != "") && len(d.Paths) > 0
}

// maxActions bounds what one document may add.
const maxActions = 500

// fromOpenAPI adds one action per operation of a document. from is where it
// was read, for servers with a relative URL.
func fromOpenAPI(raw []byte, src Source, from string, s *Spec) error {
	var d apiDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		return fmt.Errorf("OpenAPI: %w (YAML is not read: convert it to JSON, e.g. with `yq -o json`)", err)
	}
	if !looksOpenAPI(raw) {
		return errors.New("this is no OpenAPI document with paths")
	}
	var root any
	_ = json.Unmarshal(raw, &root)
	base := ""
	switch {
	case len(d.Servers) > 0:
		base = d.Servers[0].URL
	case d.Host != "":
		scheme := "https"
		if len(d.Schemes) > 0 {
			scheme = d.Schemes[0]
		}
		base = scheme + "://" + d.Host + d.BasePath
	default:
		base = orText(d.BasePath, "/")
	}
	if !strings.Contains(base, "://") {
		b, err := url.Parse(from)
		if err != nil || from == "" {
			return fmt.Errorf("the document names no server (%q): give it by its URL", base)
		}
		ref, err := b.Parse(base)
		if err != nil {
			return err
		}
		base = ref.String()
	}
	base = strings.TrimRight(base, "/")
	s.Label, s.About = orText(s.Label, d.Info.Title), orText(s.About, firstLine(d.Info.Description))
	headers := map[string]string{}
	if src.KeyEnv != "" {
		headers["Authorization"] = "Bearer ${" + src.KeyEnv + "}"
	}
	paths := make([]string, 0, len(d.Paths))
	for p := range d.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		var shared []apiParam
		_ = json.Unmarshal(d.Paths[p]["parameters"], &shared)
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			opRaw, ok := d.Paths[p][method]
			if !ok {
				continue
			}
			if len(s.Actions) == maxActions {
				return fmt.Errorf("the document has more than %d operations", maxActions)
			}
			var op apiOp
			if err := json.Unmarshal(opRaw, &op); err != nil {
				return fmt.Errorf("%s %s: %w", method, p, err)
			}
			a, err := op.action(root, method, base+p, append(shared[:len(shared):len(shared)], op.Parameters...))
			if err != nil {
				return fmt.Errorf("%s %s: %w", method, p, err)
			}
			for k, v := range headers {
				a.HTTP.Headers[k] = v
			}
			a.HTTP.Browser, a.TimeoutS = src.Browser, src.TimeoutS
			name := slug(orText(op.ID, method+"-"+p))
			if len(name) > 60 {
				name = strings.Trim(name[:60], "-")
			}
			for n, i := name, 2; s.Actions[name] != nil || name == ""; i++ {
				name = fmt.Sprintf("%s-%d", orText(n, method), i)
			}
			s.Actions[name] = a
		}
	}
	if len(s.Actions) == 0 {
		return errors.New("the document has no operations")
	}
	return nil
}

// deref follows a local reference of the document.
func deref(root any, ref string) any {
	v := root
	for _, k := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[strings.NewReplacer("~1", "/", "~0", "~").Replace(k)]
	}
	return v
}

func schemaOf(root any, s map[string]any) map[string]any {
	for i := 0; i < 5; i++ {
		ref, ok := s["$ref"].(string)
		if !ok {
			break
		}
		s, _ = deref(root, ref).(map[string]any)
	}
	return s
}

func argType(s map[string]any) string {
	t, _ := s["type"].(string)
	switch t {
	case "number", "integer", "boolean", "object", "array":
		return t
	}
	return "string"
}

// argName makes a name of ours of a parameter's.
func argName(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			if i > 0 && s[i-1] >= 'a' && s[i-1] <= 'z' {
				b.WriteByte('_')
			}
			b.WriteRune(r + 'a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9' && i > 0, r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (op *apiOp) action(root any, method, u string, params []apiParam) (*Action, error) {
	a := &Action{About: orText(op.Summary, firstLine(op.Description)), HTTP: &HTTP{Method: strings.ToUpper(method), URL: u, Headers: map[string]string{}}}
	add := func(name, typ, about string, required bool) string {
		n := argName(name)
		if a.arg(n) == nil {
			a.Args = append(a.Args, Arg{Arg: functions.Arg{Name: n, Type: typ, About: firstLine(about), Required: required}})
		}
		return "{" + n + "}"
	}
	var query []string
	body := map[string]any{}
	fields := func(schema map[string]any) {
		schema = schemaOf(root, schema)
		need := map[string]bool{}
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				need[fmt.Sprint(r)] = true
			}
		}
		props, _ := schema["properties"].(map[string]any)
		names := make([]string, 0, len(props))
		for n := range props {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			ps, _ := props[n].(map[string]any)
			ps = schemaOf(root, ps)
			about, _ := ps["description"].(string)
			body[n] = add(n, argType(ps), about, need[n])
		}
	}
	for _, p := range params {
		if p.Ref != "" {
			b, _ := json.Marshal(deref(root, p.Ref))
			if err := json.Unmarshal(b, &p); err != nil {
				return nil, err
			}
		}
		typ := p.Type
		if typ == "" {
			typ = argType(schemaOf(root, p.Schema))
		} else {
			typ = argType(map[string]any{"type": typ})
		}
		switch p.In {
		case "path":
			a.HTTP.URL = strings.ReplaceAll(a.HTTP.URL, "{"+p.Name+"}", add(p.Name, typ, p.Description, true))
		case "query":
			query = append(query, url.QueryEscape(p.Name)+"="+add(p.Name, typ, p.Description, p.Required))
		case "header":
			if n := strings.ToLower(p.Name); n != "authorization" && n != "accept" && n != "content-type" {
				a.HTTP.Headers[p.Name] = add(p.Name, typ, p.Description, p.Required)
			}
		case "body":
			fields(p.Schema)
		}
	}
	if len(query) > 0 {
		a.HTTP.URL += "?" + strings.Join(query, "&")
	}
	for ct, c := range op.RequestBody.Content {
		if strings.Contains(ct, "json") {
			fields(c.Schema)
			break
		}
	}
	if len(body) > 0 {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		a.HTTP.JSON = b
	}
	return a, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return clip(strings.TrimSpace(s), 200)
}
