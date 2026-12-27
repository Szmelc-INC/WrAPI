package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"wrapi/internal/filehost"
	"wrapi/internal/mcp"
	"wrapi/internal/sms"
)

var (
	smsVerbs = []string{"numbers", "inbox", "providers"}
	// maxUpload caps what is read into memory for one upload.
	maxUpload int64 = 512 << 20
)

// readUpload reads a file to upload, refusing directories and huge files.
func readUpload(path string) (filehost.File, error) {
	st, err := os.Stat(path)
	if err != nil {
		return filehost.File{}, err
	}
	if !st.Mode().IsRegular() {
		return filehost.File{}, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > maxUpload {
		return filehost.File{}, fmt.Errorf("%s is %d MiB, over the %d MiB limit", path, st.Size()>>20, maxUpload>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return filehost.File{}, err
	}
	return filehost.File{Name: filepath.Base(path), Data: data}, nil
}

func uploadCmd(x *cli) error {
	x.withJSON()
	host := x.fs.String("host", "auto", "`host` (auto | "+strings.Join(filehost.Names(), " | ")+")")
	expire := x.fs.String("expire", "", "how long the file lives, e.g. 1h, 12h, 3d (default: the host's own)")
	hosts := x.fs.Bool("hosts", false, "list the hosts, in the order auto tries them")
	if err := x.parse(); err != nil {
		return err
	}
	if *hosts {
		var rows [][]string
		for _, h := range filehost.Hosts() {
			rows = append(rows, []string{"  " + paint(cAcc, h.Name()), h.About()})
		}
		table(os.Stdout, nil, rows)
		return nil
	}
	if x.arg(0) == "" || x.arg(1) != "" {
		return usageError("wrapi upload FILE [--host H] [--expire 1h]")
	}
	life, err := filehost.ParseExpiry(*expire)
	if err != nil {
		return usageError(err.Error())
	}
	f, err := readUpload(x.arg(0))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r, err := filehost.Upload(ctx, *host, f, life)
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(r)
	}
	fmt.Println(r.URL)
	note := "via " + r.Host + ", public to anyone with the link"
	if !r.Expires.IsZero() {
		note += ", until " + r.Expires.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, note))
	return nil
}

func smsCmd(x *cli) error {
	x.withJSON()
	provider := x.fs.String("provider", "auto", "`provider` (auto | "+strings.Join(sms.Names(), " | ")+")")
	if err := x.parse(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch verb := x.arg(0); verb {
	case "numbers", "":
		ns, err := sms.Numbers(ctx, *provider)
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(ns)
		}
		var rows [][]string
		for _, n := range ns {
			added := ""
			if !n.Added.IsZero() {
				added = n.Added.Format("2006-01-02")
			}
			rows = append(rows, []string{paint(cAcc, n.Number), n.Country, n.Provider + ":" + n.ID, paint(cDim, added)})
		}
		table(os.Stdout, []string{"NUMBER", "CC", "ID", "ADDED"}, rows)
		return nil
	case "inbox":
		if x.arg(1) == "" {
			return usageError("wrapi sms inbox NUMBER (digits or PROVIDER:ID from `wrapi sms numbers`)")
		}
		n, r, err := sms.Find(ctx, *provider, strings.Join(x.args[1:], " "))
		if err != nil {
			return err
		}
		msgs, err := r.Inbox(ctx, n)
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(map[string]any{"number": n, "messages": msgs})
		}
		if len(msgs) == 0 {
			fmt.Fprintln(os.Stderr, "no messages")
			return nil
		}
		var rows [][]string
		for _, m := range msgs {
			rows = append(rows, []string{paint(cAcc, m.From), m.Code, paint(cDim, m.Age), m.Text})
		}
		table(os.Stdout, []string{"FROM", "CODE", "AGE", "TEXT"}, rows)
		return nil
	case "providers":
		var rows [][]string
		for _, r := range sms.Receivers() {
			rows = append(rows, []string{"  " + paint(cAcc, r.Name()), "receive", r.About()})
		}
		for _, s := range sms.Senders() {
			rows = append(rows, []string{"  " + paint(cAcc, s.Name()), "send", s.About()})
		}
		table(os.Stdout, nil, rows)
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, "numbers and messages are public: anyone can read them; sending is not supported"))
		return nil
	default:
		return usageError(fmt.Sprintf("unknown verb %q (numbers | inbox NUMBER | providers)", verb))
	}
}

// smsFileTools are the MCP tools over receive-SMS sites (read-only) and
// file hosts. Uploading publishes a file, so it needs write and a file
// inside root, the directory being worked on.
func smsFileTools(root string, write bool) []mcp.Tool {
	tools := []mcp.Tool{
		{
			Name: "wrapi_sms_numbers", ReadOnly: true,
			Description: "List free public phone numbers of receive-SMS sites (" + strings.Join(sms.Names(), ", ") + ") for a sign-up or a test: {provider, number, country, id, added}. Everyone can read what they receive.",
			Schema:      schema(nil, map[string]any{"provider": prop("string", "auto (default: all) or one of: "+strings.Join(sms.Names(), ", "))}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Provider string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				ns, err := sms.Numbers(ctx, a.Provider)
				if err != nil {
					return "", err
				}
				return jsonText(ns)
			},
		},
		{
			Name: "wrapi_sms_inbox", ReadOnly: true,
			Description: "Read the messages a public number from wrapi_sms_numbers received, newest first: {from, text, code, age}.",
			Schema:      schema([]string{"number"}, map[string]any{"number": prop("string", "the number's digits, or provider:id from wrapi_sms_numbers")}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Number string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				n, r, err := sms.Find(ctx, "", a.Number)
				if err != nil {
					return "", err
				}
				msgs, err := r.Inbox(ctx, n)
				if err != nil {
					return "", err
				}
				return jsonText(map[string]any{"number": n, "messages": msgs})
			},
		},
	}
	// Never from a home directory or /: too much there is private.
	home, _ := os.UserHomeDir()
	if abs, err := filepath.Abs(root); !write || root == "" || err != nil || abs == home || abs == "/" {
		return tools
	}
	return append(tools, mcp.Tool{
		Name:        "wrapi_upload",
		Description: "Upload a file from the working directory to a free file host and return its public link {host, url, expires}. Anyone with the link can download it: never upload secrets or private data.",
		Schema: schema([]string{"path"}, map[string]any{
			"path":   prop("string", "the file, relative to the working directory"),
			"host":   prop("string", "auto (default: the first that takes it) or one of: "+strings.Join(filehost.Names(), ", ")),
			"expire": prop("string", "how long it lives, e.g. 1h, 12h, 3d (default: the host's own)"),
		}),
		Run: func(ctx context.Context, c mcp.Call) (string, error) {
			var a struct{ Path, Host, Expire string }
			if err := toolArgs(c, &a); err != nil {
				return "", err
			}
			p, err := insideRoot(root, a.Path)
			if err != nil {
				return "", err
			}
			if err := uploadable(root, p); err != nil {
				return "", err
			}
			life, err := filehost.ParseExpiry(a.Expire)
			if err != nil {
				return "", err
			}
			f, err := readUpload(p)
			if err != nil {
				return "", err
			}
			r, err := filehost.Upload(ctx, a.Host, f, life)
			if err != nil {
				return "", err
			}
			return jsonText(r)
		},
	})
}

// uploadable refuses files an agent must never publish over MCP: anything in a
// hidden path (.env, .git, .ssh, …) and files whose names look like keys or
// credentials. The CLI (`wrapi upload`) is a human's choice and is not limited.
func uploadable(root, real string) error {
	rootAbs, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootAbs, real)
	if err != nil {
		return err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("%s: hidden files and directories are never uploaded", rel)
		}
	}
	name := strings.ToLower(filepath.Base(real))
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".kdbx", ".gpg", ".asc", ".ovpn"} {
		if strings.HasSuffix(name, ext) {
			return fmt.Errorf("%s: looks like a key or secret store, never uploaded", rel)
		}
	}
	for _, w := range []string{"secret", "credential", "password", "passwd", "token", "id_rsa", "id_ed25519", "id_ecdsa", "private"} {
		if strings.Contains(name, w) {
			return fmt.Errorf("%s: name suggests a secret, never uploaded", rel)
		}
	}
	return nil
}

// insideRoot resolves path against root and refuses anything outside it,
// symlinks included.
func insideRoot(root, path string) (string, error) {
	rootAbs, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(rootAbs, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s is outside the working directory", path)
	}
	return real, nil
}
