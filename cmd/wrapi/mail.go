package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/mail"
	"wrapi/internal/mcp"
)

var mailVerbs = []string{"new", "inbox", "read", "wait-otp", "ls", "rm", "providers"}

func mailStore() mail.Store { return mail.Store{Dir: filepath.Join(stateDir(), "mail")} }

func mailHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"new", "make a disposable mailbox and make it current (-provider, default auto: the first that works)"},
		{"inbox [ADDRESS]", "list the messages (default: the current mailbox)"},
		{"read ID [ADDRESS]", "show one message as text, with its code and verification links"},
		{"wait-otp [ADDRESS]", "wait for a mail with a one-time code or verification link (-timeout, -from, -subject, -fresh); exit 3 on timeout"},
		{"ls", "saved mailboxes (* marks the current one)"},
		{"rm ADDRESS", "forget a saved mailbox"},
		{"providers", "the providers, in the order auto tries them"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s %s\n%s mailbox secrets stay in %s (mode 0600) and are never printed.\n",
		paint(cDim, "providers:"), strings.Join(mail.Names(), ", "), paint(cDim, "secrets:  "), mailStore().Dir)
}

func mailCmd(x *cli) error {
	x.withJSON()
	provider := x.fs.String("provider", "auto", "new: `provider` (auto | "+strings.Join(mail.Names(), " | ")+")")
	timeout := x.fs.Duration("timeout", 2*time.Minute, "wait-otp: give up after this long")
	interval := x.fs.Duration("interval", 5*time.Second, "wait-otp: poll this often")
	from := x.fs.String("from", "", "wait-otp: only senders containing `text`")
	subject := x.fs.String("subject", "", "wait-otp: only subjects containing `text`")
	fresh := x.fs.Bool("fresh", false, "wait-otp: skip the messages already in the mailbox")
	if err := x.parse(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st := mailStore()
	switch verb := x.arg(0); verb {
	case "new":
		b, err := mail.New(ctx, *provider)
		if err != nil {
			return err
		}
		if err := st.Save(b); err != nil {
			return err
		}
		if x.json {
			return printJSON(b.Public())
		}
		fmt.Println(b.Address)
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, "via "+b.Provider))
		return nil
	case "inbox", "list":
		b, p, err := mailOpen(st, x.arg(1))
		if err != nil {
			return err
		}
		msgs, err := p.List(ctx, b)
		if err != nil {
			return err
		}
		if x.json {
			if msgs == nil {
				msgs = []mail.Message{}
			}
			return printJSON(map[string]any{"provider": b.Provider, "address": b.Address, "messages": msgs})
		}
		if len(msgs) == 0 {
			fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, b.Address+": no mail yet"))
			return nil
		}
		var rows [][]string
		for _, m := range msgs {
			rows = append(rows, []string{m.ID, mailDate(m.Date), clip(m.From, 32), clip(m.Subject, 60)})
		}
		table(os.Stdout, []string{"ID", "DATE", "FROM", "SUBJECT"}, rows)
		return nil
	case "read", "show":
		if x.arg(1) == "" || len(x.args) > 3 {
			return usageError("usage: wrapi mail read ID [ADDRESS]")
		}
		b, p, err := mailOpen(st, x.arg(2))
		if err != nil {
			return err
		}
		m, err := p.Read(ctx, b, x.arg(1))
		if err != nil {
			return err
		}
		f := mail.Extract(m)
		if x.json {
			return printJSON(struct {
				mail.Message
				mail.Found
			}{m, f})
		}
		fmt.Printf("%s %s\n%s %s\n%s %s\n\n%s\n", paint(cDim, "From:   "), m.From, paint(cDim, "Subject:"), m.Subject, paint(cDim, "Date:   "), mailDate(m.Date), m.Body())
		if f.Code != "" {
			fmt.Printf("\n%s %s\n", paint(cAccB, "code:"), f.Code)
		}
		for _, l := range f.Links {
			fmt.Printf("%s %s\n", paint(cAccB, "link:"), paint(cURL, l))
		}
		return nil
	case "wait-otp", "wait":
		b, p, err := mailOpen(st, x.arg(1))
		if err != nil {
			return err
		}
		if !x.json {
			fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, fmt.Sprintf("waiting up to %s for mail at %s…", *timeout, b.Address)))
		}
		hit, err := mail.Wait(ctx, p, b, mail.WaitOptions{Timeout: *timeout, Interval: *interval, From: *from, Subject: *subject, Fresh: *fresh})
		if errors.Is(err, mail.ErrTimeout) {
			if x.json {
				printJSON(map[string]string{"provider": b.Provider, "address": b.Address, "error": "timeout"})
			}
			fmt.Fprintf(os.Stderr, "%s %v\n", paintTo(os.Stderr, cErr, "wrapi:"), err)
			os.Exit(exitSteps)
		}
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(mailHit(b, hit))
		}
		if hit.Code != "" {
			fmt.Println(hit.Code)
		} else {
			fmt.Println(hit.Link)
		}
		fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, fmt.Sprintf("from %s: %s", hit.Message.From, hit.Message.Subject)))
		return nil
	case "ls", "":
		boxes, cur, err := st.List()
		if err != nil {
			return err
		}
		if x.json {
			pub := []mail.Public{}
			for _, b := range boxes {
				pub = append(pub, b.Public())
			}
			return printJSON(map[string]any{"current": cur, "mailboxes": pub})
		}
		if len(boxes) == 0 {
			fmt.Fprintln(os.Stderr, paintTo(os.Stderr, cDim, "no mailboxes yet (wrapi mail new)"))
			return nil
		}
		var rows [][]string
		for _, b := range boxes {
			mark := " "
			if strings.EqualFold(b.Address, cur) {
				mark = "*"
			}
			rows = append(rows, []string{mark, b.Address, b.Provider, mailDate(b.Created)})
		}
		table(os.Stdout, []string{"", "ADDRESS", "PROVIDER", "CREATED"}, rows)
		return nil
	case "rm":
		if len(x.args) != 2 {
			return usageError("usage: wrapi mail rm ADDRESS")
		}
		return st.Remove(x.arg(1))
	case "providers":
		var rows [][]string
		var list []map[string]string
		for _, p := range mail.Providers() {
			send := "no"
			if _, ok := p.(mail.Sender); ok {
				send = "yes"
			}
			rows = append(rows, []string{paint(cAcc, p.Name()), send, p.About()})
			list = append(list, map[string]string{"name": p.Name(), "send": send, "about": p.About()})
		}
		if x.json {
			return printJSON(list)
		}
		table(os.Stdout, []string{"PROVIDER", "SEND", "ABOUT"}, rows)
		return nil
	default:
		return usageError(fmt.Sprintf("unknown verb %q (see `wrapi mail --help`)", verb))
	}
}

func mailOpen(st mail.Store, address string) (mail.Box, mail.Provider, error) {
	b, err := st.Load(address)
	if err != nil {
		return b, nil, err
	}
	p, err := mail.For(b)
	return b, p, err
}

func mailDate(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// mailResult is what wait-otp prints with --json and the MCP tool returns.
type mailResult struct {
	Provider string    `json:"provider"`
	Address  string    `json:"address"`
	ID       string    `json:"id"`
	From     string    `json:"from"`
	Subject  string    `json:"subject"`
	Date     time.Time `json:"date,omitzero"`
	mail.Found
}

func mailHit(b mail.Box, h mail.Hit) mailResult {
	return mailResult{b.Provider, b.Address, h.Message.ID, h.Message.From, h.Message.Subject, h.Message.Date, h.Found}
}

func jsonText(v any) (string, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	return string(data), err
}

// mailTools are the MCP tools over disposable mailboxes. Making one
// (an account at the provider, a file here) needs write.
func mailTools(write bool) []mcp.Tool {
	st := mailStore()
	addr := prop("string", "the mailbox address (default: the one made last)")
	tools := []mcp.Tool{
		{
			Name:        "wrapi_mail_new",
			Description: "Make a disposable e-mail address (mail.tm, Guerrilla Mail, temp-mail.io, 1secmail) for a sign-up or a test, and make it current. Returns {provider, address, created}. Receive only.",
			Schema: schema(nil, map[string]any{
				"provider": prop("string", "auto (default: the first that works) or one of: "+strings.Join(mail.Names(), ", ")),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Provider string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				b, err := mail.New(ctx, a.Provider)
				if err != nil {
					return "", err
				}
				if err := st.Save(b); err != nil {
					return "", err
				}
				return jsonText(b.Public())
			},
		},
		{
			Name: "wrapi_mail_inbox", ReadOnly: true,
			Description: "List the messages in a disposable mailbox made by wrapi_mail_new: id, from, subject, date, intro.",
			Schema:      schema(nil, map[string]any{"address": addr}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ Address string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				b, p, err := mailOpen(st, a.Address)
				if err != nil {
					return "", err
				}
				msgs, err := p.List(ctx, b)
				if err != nil {
					return "", err
				}
				if msgs == nil {
					msgs = []mail.Message{}
				}
				return jsonText(map[string]any{"address": b.Address, "messages": msgs})
			},
		},
		{
			Name: "wrapi_mail_read", ReadOnly: true,
			Description: "Read one message of a disposable mailbox as text, with the one-time code and verification links found in it.",
			Schema:      schema([]string{"id"}, map[string]any{"id": prop("string", "the message id (wrapi_mail_inbox)"), "address": addr}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct{ ID, Address string }
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				b, p, err := mailOpen(st, a.Address)
				if err != nil {
					return "", err
				}
				m, err := p.Read(ctx, b, a.ID)
				if err != nil {
					return "", err
				}
				return jsonText(map[string]any{"id": m.ID, "from": m.From, "subject": m.Subject, "date": m.Date, "text": m.Body(), "found": mail.Extract(m)})
			},
		},
		{
			Name: "wrapi_mail_wait_otp", ReadOnly: true,
			Description: "Wait until a disposable mailbox receives a mail with a one-time code or a verification link, and return {code, link, links, id, from, subject}.",
			Schema: schema(nil, map[string]any{
				"address":   addr,
				"timeout_s": prop("integer", "give up after this many seconds (default 120)"),
				"from":      prop("string", "only senders containing this"),
				"subject":   prop("string", "only subjects containing this"),
				"fresh":     prop("boolean", "skip messages already in the mailbox"),
			}),
			Run: func(ctx context.Context, c mcp.Call) (string, error) {
				var a struct {
					Address, From, Subject string
					TimeoutS               int `json:"timeout_s"`
					Fresh                  bool
				}
				if err := toolArgs(c, &a); err != nil {
					return "", err
				}
				b, p, err := mailOpen(st, a.Address)
				if err != nil {
					return "", err
				}
				hit, err := mail.Wait(ctx, p, b, mail.WaitOptions{Timeout: time.Duration(a.TimeoutS) * time.Second, From: a.From, Subject: a.Subject, Fresh: a.Fresh})
				if err != nil {
					return "", err
				}
				return jsonText(mailHit(b, hit))
			},
		},
	}
	if !write {
		tools = tools[1:]
	}
	return tools
}
