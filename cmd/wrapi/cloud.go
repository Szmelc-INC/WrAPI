package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/cloud"
)

var cloudVerbs = []string{"providers", "show", "tunnel"}

func cloudHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"providers", "free cloud, compute and hosting offers (default; -category, -account, -all)"},
		{"show ID", "everything known about one offer"},
		{"tunnel [PORT|HOST:PORT]", "publish a local port on a public HTTPS URL, no account (default: this WRAPI server)"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s %s\n%s %s\n%s %s\n",
		paint(cDim, "categories:"), strings.Join(cloud.Categories, ", "),
		paint(cDim, "accounts:  "), "none (no sign-up) < account (free sign-up) < card (card on file)",
		paint(cDim, "tunnels:   "), tunnelIDs())
	fmt.Fprintf(w, "\n%s a tunnel makes the port reachable by anyone who learns the URL. WRAPI itself\nis only tunneled when it requires a token (set `token` in the config).\n", paint(cErr, "Note:"))
}

func tunnelIDs() string {
	var ids []string
	for _, t := range cloud.Tunnels {
		ids = append(ids, t.ID+" ("+t.Bin+")")
	}
	return strings.Join(ids, ", ")
}

func cloudCmd(x *cli) error {
	x.client()
	category := x.fs.String("category", "", "providers: only this `category`")
	account := x.fs.String("account", "", "providers: only offers that need at most `none|account|card`")
	all := x.fs.Bool("all", false, "providers: include trial-only and discontinued offers")
	via := x.fs.String("via", "", "tunnel: backend `pinggy|trycloudflare` (default: the first installed)")
	once := x.fs.Bool("once", false, "tunnel: do not reconnect when the tunnel ends (Pinggy ends free tunnels after 60 minutes)")
	verbose := x.fs.Bool("v", false, "tunnel: show the tunnel program's output")
	force := x.fs.Bool("force", false, "tunnel: publish even when nothing (or an unknown process) is listening on the port")
	if err := x.parse(); err != nil {
		return err
	}
	switch verb := x.arg(0); verb {
	case "", "providers", "ls", "list":
		if len(x.args) > 1 {
			return usageError("usage: wrapi cloud providers [-category C] [-account A] [-all]")
		}
		return x.cloudProviders(cloud.Filter{Category: *category, Account: *account, All: *all})
	case "show":
		if len(x.args) != 2 {
			return usageError("usage: wrapi cloud show ID")
		}
		return x.cloudShow(x.arg(1))
	case "tunnel":
		if len(x.args) > 2 {
			return usageError("usage: wrapi cloud tunnel [PORT|HOST:PORT]")
		}
		return x.cloudTunnel(x.arg(1), *via, *once, *verbose, *force)
	default:
		return usageError(fmt.Sprintf("unknown verb %q (see `wrapi cloud --help`)", verb))
	}
}

func (x *cli) cloudProviders(f cloud.Filter) error {
	if f.Category != "" && !contains(cloud.Categories, f.Category) {
		return usageError(fmt.Sprintf("unknown category %q (one of: %s)", f.Category, strings.Join(cloud.Categories, ", ")))
	}
	if f.Account != "" && !contains(cloud.Accounts, f.Account) {
		return usageError(fmt.Sprintf("unknown account %q (one of: %s)", f.Account, strings.Join(cloud.Accounts, ", ")))
	}
	ps, err := cloud.Catalog()
	if err != nil {
		return err
	}
	ps = append(ps, wrappedClouds()...)
	var sel []cloud.Provider
	for _, p := range ps {
		if f.Match(p) {
			sel = append(sel, p)
		}
	}
	if x.json {
		if sel == nil {
			sel = []cloud.Provider{}
		}
		return printJSON(sel)
	}
	var rows [][]string
	for _, p := range sel {
		id := paint(cAcc, p.ID)
		if p.Backend != "" {
			id = paint(cAccB, p.ID) + paint(cDim, " ["+p.Backend+"]")
		}
		rows = append(rows, []string{id, p.Category, accountCell(p.Account), statusCell(p.Status), clip(p.Limits, 70)})
	}
	table(os.Stdout, []string{"ID", "CATEGORY", "ACCOUNT", "STATUS", "FREE LIMITS"}, rows)
	fmt.Println(paint(cDim, fmt.Sprintf("%d offers; [tunnel], [media] = usable through `wrapi cloud tunnel`, `wrapi media`; `wrapi cloud show ID` for details", len(sel))))
	return nil
}

func accountCell(a string) string {
	if a == "card" {
		return paint(cErr, a)
	}
	if a == "none" {
		return paint(cAccB, a)
	}
	return a
}

func statusCell(s string) string {
	if s == "active" {
		return s
	}
	return paint(cErr, s)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (x *cli) cloudShow(id string) error {
	p, err := cloud.Find(id)
	for _, w := range wrappedClouds() {
		if err != nil && w.ID == id {
			p, err = w, nil
		}
	}
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(p)
	}
	fmt.Printf("%s %s\n\n", paint(cAccB, p.Label), paint(cDim, "("+p.ID+")"))
	rows := [][]string{
		{paint(cDim, "category"), p.Category},
		{paint(cDim, "account"), accountCell(p.Account)},
		{paint(cDim, "status"), statusCell(p.Status)},
		{paint(cDim, "runs"), p.Runs},
		{paint(cDim, "free limits"), p.Limits},
	}
	if p.Caveat != "" {
		rows = append(rows, []string{paint(cDim, "caveat"), paint(cErr, p.Caveat)})
	}
	rows = append(rows, []string{paint(cDim, "url"), paint(cURL, p.URL)})
	if p.Backend != "" {
		how := "wrapi cloud tunnel -via " + p.ID + " PORT"
		if p.Backend == "media" {
			how = "wrapi media " + p.Category + " PROMPT (see `wrapi media providers`)"
		}
		if p.Backend == "wrapper" {
			how = "wrapi x " + p.ID + " (see `wrapi wrap show " + p.ID + "`)"
		}
		rows = append(rows, []string{paint(cDim, "wrapi"), how})
	}
	table(os.Stdout, nil, rows)
	return nil
}

// tunnelTarget resolves the tunnel argument: empty is this WRAPI server, a
// bare number is a port on localhost.
func (x *cli) tunnelTarget(arg string) (host string, port int, self bool, err error) {
	if arg == "" {
		arg = x.addr
	}
	if p, err := strconv.Atoi(arg); err == nil {
		arg = net.JoinHostPort("127.0.0.1", strconv.Itoa(p))
	}
	h, ps, err := net.SplitHostPort(arg)
	if err != nil {
		return "", 0, false, usageError(fmt.Sprintf("bad target %q: want PORT or HOST:PORT", arg))
	}
	port, err = strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false, usageError(fmt.Sprintf("bad port %q", ps))
	}
	if h == "" {
		h = "127.0.0.1"
	}
	ah, aps, _ := net.SplitHostPort(x.addr)
	self = ps == aps && (h == ah || (isLocal(h) && isLocal(ah)))
	return h, port, self, nil
}

func isLocal(h string) bool {
	if h == "" || h == "localhost" || h == "0.0.0.0" || h == "::" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// requireToken refuses to publish a WRAPI server that answers without a
// token: it controls logged-in browser sessions.
func requireToken(addr string) error {
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + addr + "/v1/sessions")
	if err != nil {
		return fmt.Errorf("WRAPI is not answering on %s: start it first (`wrapi daemon start`)", addr)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return errors.New("refusing to publish WRAPI without a token: anyone with the URL would control your logged-in browser. Set `token` in the config (`wrapi config`), restart the server, then retry")
	}
	return nil
}

// refuseOpenWRAPI catches a WRAPI server reached under another address
// (a LAN IP, a second instance on another port): one that shows its health
// without a token is refused like the configured one. Anything else, or
// nothing listening yet, may be published.
func refuseOpenWRAPI(addr string) error {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/health")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var h struct {
		Model string `json:"model"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&h) != nil {
		return nil
	}
	if strings.HasPrefix(h.Model, "wrapi/") {
		return fmt.Errorf("refusing to publish %s: it is a WRAPI server without a token. Set `token` in the config and restart it first", addr)
	}
	return nil
}

func cloudStateDir() string {
	return filepath.Join(filepath.Dir(stateFilePath()), "cloud")
}

func (x *cli) cloudTunnel(arg, via string, once, verbose, force bool) error {
	host, port, self, err := x.tunnelTarget(arg)
	if err != nil {
		return err
	}
	t, err := cloud.FindTunnel(via)
	if err != nil {
		return err
	}
	if err := t.Available(); err != nil {
		return err
	}
	guard := refuseOpenWRAPI
	if self {
		guard = requireToken
	}
	if err := guard(net.JoinHostPort(host, strconv.Itoa(port))); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	target := net.JoinHostPort(host, strconv.Itoa(port))
	event := func(kind string, kv ...any) {
		if !x.json {
			return
		}
		m := map[string]any{"type": kind, "tunnel": t.ID, "target": target}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		printJSONLine(m)
	}
	var log io.Writer
	if verbose {
		log = os.Stderr
	}
	if !x.json {
		fmt.Fprintf(os.Stderr, "%s %s → %s %s\n", paint(cDim, "tunnel:"), target, t.ID, paint(cDim, "(Ctrl-C stops it)"))
	}
	// Name the process behind the port before its URL goes public; a port
	// nothing (or something unnameable) listens on is refused (SZTAB T-0185).
	pid, proc, ownerErr := cloud.PortOwner(host, port)
	switch {
	case ownerErr == nil:
		event("owner", "process", proc, "pid", pid)
		if !x.json {
			fmt.Fprintf(os.Stderr, "%s %s is %s (pid %d)\n", paint(cDim, "owner:"), target, proc, pid)
		}
	case force:
		if !x.json {
			fmt.Fprintf(os.Stderr, "%s %v — continuing (--force)\n", paint(cErr, "owner:"), ownerErr)
		}
	default:
		return fmt.Errorf("%w; refusing to publish %s — pass --force to override", ownerErr, target)
	}
	fails := 0
	for {
		start := time.Now()
		err := t.Run(ctx, cloudStateDir(), host, port, func(u string) {
			event("url", "url", u)
			if !x.json {
				fmt.Println(paint(cURL, u))
			}
		}, log)
		if ctx.Err() != nil {
			event("closed")
			return nil
		}
		if time.Since(start) < 15*time.Second {
			fails++
		} else {
			fails = 0
		}
		if once || fails >= 3 {
			if err == nil {
				err = fmt.Errorf("%s ended", t.ID)
			}
			if fails >= 3 {
				err = fmt.Errorf("%w (3 quick failures; -v shows the program's output)", err)
			}
			return err
		}
		reason := "ended"
		if err != nil {
			reason = err.Error()
		}
		event("reconnect", "reason", reason)
		if !x.json {
			fmt.Fprintf(os.Stderr, "%s %s, reconnecting (the URL will change)\n", paint(cDim, "tunnel:"), reason)
		}
		select {
		case <-ctx.Done():
			event("closed")
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}
