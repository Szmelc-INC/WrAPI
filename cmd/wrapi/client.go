package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wrapi/internal/admin"
	"wrapi/internal/client"
	"wrapi/internal/driver"
	"wrapi/internal/engine"
	"wrapi/internal/prompts"
)

// --- HTTP ---

// api is the server this invocation talks to.
// adminKey is the key of the management endpoints. The one of this machine
// only goes to this machine; for another server set WRAPI_ADMIN_KEY.
func adminKey(addr string) string {
	if k := os.Getenv("WRAPI_ADMIN_KEY"); k != "" {
		return k
	}
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return ""
	}
	return admin.Read(stateDir())
}

func (x *cli) api() *client.Client {
	return &client.Client{Addr: x.addr, Token: x.token, Admin: adminKey(x.addr), NoLocal: os.Getenv("WRAPI_NO_LOCAL") != ""}
}

// request performs an API call; the caller closes the body.
func (x *cli) request(method, path string, body any) (*http.Response, error) {
	return x.api().Do(context.Background(), method, path, body)
}

func (x *cli) call(method, path string, body, out any) error {
	return x.api().Call(context.Background(), method, path, body, out)
}

func (x *cli) get(path string, out any) error        { return x.call("GET", path, nil, out) }
func (x *cli) post(path string, body, out any) error { return x.call("POST", path, body, out) }

func (x *cli) reachable() bool { return x.api().Reachable() }

type apiAnswer = client.Answer

// --- current session ---

func stateDir() string {
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "wrapi")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "wrapi")
}

// stateFilePath is where `wrapi say` remembers the current session id.
func stateFilePath() string { return filepath.Join(stateDir(), "session") }

func loadCurrentSession() string {
	b, _ := os.ReadFile(stateFilePath())
	if s := strings.TrimSpace(string(b)); s != "" {
		return s
	}
	return "default"
}

func saveCurrentSession(id string) {
	_ = os.MkdirAll(filepath.Dir(stateFilePath()), 0o700)
	_ = os.WriteFile(stateFilePath(), []byte(id), 0o600)
}

// --- ask / say ---

func promptText(args []string) (string, error) {
	if len(args) == 1 && args[0] == "-" {
		b, err := io.ReadAll(os.Stdin)
		return strings.TrimSpace(string(b)), err
	}
	return strings.TrimSpace(strings.Join(args, " ")), nil
}

func askCmd(x *cli) error { return x.prompt(false) }
func sayCmd(x *cli) error { return x.prompt(true) }

func (x *cli) prompt(say bool) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (say: default is the current one)")
	drv := x.fs.String("driver", "", "`driver` (site) to use; a list (a,b, pool, auto or auto:TAG) tries them in order; ask: each or each:a,b asks all of the pool or list and prints every answer, race or race:a,b the first valid one")
	sources := x.fs.Bool("sources", false, "print sources too")
	timeout := x.fs.Int("timeout", 0, "request timeout in `seconds`")
	pc := x.promptFlags()
	task := x.fs.String("task", "", "wrap the prompt in a task prompt: a `name` (explain, review, fix, …) whose {{input}} it fills")
	attached := x.fileFlag()
	var carry *string
	if say {
		carry = x.fs.String("continue", "", "carry conversation `ID` of the history over to a new one (on -driver), as its context; it becomes the current one; ID#N: only up to exchange N, ID#-K: without the last K")
	}
	if err := x.parse(); err != nil {
		return err
	}
	if slices.Contains(*attached, "-") && len(x.args) == 1 && x.args[0] == "-" {
		return usageError("stdin cannot be the prompt and a file at once")
	}
	// After -- everything is text by request.
	if !slices.Contains(x.raw, "--") {
		if err := strayFile(x.args); err != nil {
			return err
		}
	}
	mode, spec := driver.Route(*drv)
	if mode != "" && (say || *session != "") {
		return errNoRoute
	}
	text, err := promptText(x.args)
	if err != nil {
		return err
	}
	if text == "" {
		if len(*attached) == 0 {
			return usageError("usage: wrapi " + x.cmd.name + " PROMPT")
		}
		text = summarize
	}
	if *task != "" {
		t, err := promptLibrary("").Get(prompts.Qualify(prompts.KindTask, *task))
		if err != nil {
			return err
		}
		text = prompts.Task(t.Text, text)
	}
	text = x.expandMemory(text)
	body := map[string]any{"prompt": text, "driver": *drv, "session": *session, "timeout_s": *timeout}
	if err := pc.body("", body); err != nil {
		return err
	}
	carried := carry != nil && *carry != ""
	if carried {
		if *session != "" {
			return usageError("-continue starts a conversation of its own; leave out -session")
		}
		from, err := x.carryOver(context.Background(), *carry, *drv, text)
		if err != nil {
			return err
		}
		if own, _ := body["context"].(string); strings.TrimSpace(own) != "" {
			from = own + "\n\n" + from
		}
		body["context"], body["session"] = from, continueSession()
	}
	path := "/v1/ask"
	switch {
	case carried:
		path = "/v1/say"
	case say:
		path = "/v1/say"
		if *session == "" {
			// Each site keeps its own running conversation.
			body["session"] = loadCurrentSession()
			if *drv != "" {
				body["session"] = "say-" + *drv
			}
		}
	case *session == "":
		body["ephemeral"] = true
	}
	var sites []string
	if mode != "" {
		if sites, err = x.routeSites(context.Background(), mode, spec); err != nil {
			return err
		}
	}
	var every []fanned[apiAnswer] // of -driver each
	post := func(prompt string) (apiAnswer, error) {
		body["prompt"] = prompt
		if mode != "" {
			outs, err := x.fanAsk(context.Background(), mode, sites, body)
			if err != nil {
				return apiAnswer{}, err
			}
			if mode == driver.RouteEach {
				every = outs
				return apiAnswer{}, nil
			}
			won := outs[0].out
			won.Driver = outs[0].site
			return won, nil
		}
		var out apiAnswer
		err := x.post(path, body, &out)
		return out, err
	}
	var out apiAnswer
	if len(*attached) > 0 {
		ctx := context.Background()
		inputs, err := loadFiles(ctx, *attached, x.args)
		if err != nil {
			return err
		}
		extra := map[string]any{"timeout_s": *timeout, "system": body["system"], "role": body["role"], "context": body["context"]}
		_, err = x.withFiles(ctx, text, inputs, orDefault(spec, "pool"), spec, extra, false, func(_ context.Context, prompt string) (string, error) {
			var err error
			out, err = post(prompt)
			return out.Answer, err
		})
		if err != nil {
			return err
		}
	} else if out, err = post(text); err != nil {
		return err
	}
	if say && *session == "" && (*drv == "" || carried) {
		saveCurrentSession(out.Session)
	}
	if mode == driver.RouteEach {
		return x.printEach(every, *sources)
	}
	if x.json {
		return printJSON(out)
	}
	fmt.Println(out.Answer)
	if mode == driver.RouteRace {
		fmt.Fprintln(os.Stderr, "wrapi: race won by "+out.Driver)
	}
	if out.Partial {
		fmt.Fprintln(os.Stderr, "wrapi: the timeout cut this answer short")
	}
	if *sources {
		printSources(out)
	}
	return nil
}

func printSources(out apiAnswer) {
	var rows [][]string
	for _, s := range out.Sources {
		name := s.Site
		if name == "" {
			name = s.Title
		}
		rows = append(rows, []string{"  " + paint(cAcc, name), paint(cURL, s.URL)})
	}
	table(os.Stdout, nil, rows)
}

// --- conversations ---

func newCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	if err := x.parse(); err != nil {
		return err
	}
	var out struct {
		Session string `json:"session"`
		Driver  string `json:"driver"`
	}
	id := fmt.Sprintf("s%d", time.Now().Unix())
	if err := x.post("/v1/sessions", map[string]any{"id": id, "driver": *drv}, &out); err != nil {
		return err
	}
	saveCurrentSession(out.Session)
	return x.done(out, out.Session)
}

func clearCmd(x *cli) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (default: the current one)")
	if err := x.parse(); err != nil {
		return err
	}
	id := *session
	if id == "" {
		id = loadCurrentSession()
	}
	if err := x.post("/v1/reset?session="+url.QueryEscape(id), nil, nil); err != nil {
		return err
	}
	return x.done(map[string]any{"cleared": id}, "cleared session "+id)
}

type sessionInfo struct {
	ID      string `json:"id"`
	Driver  string `json:"driver"`
	Turns   int    `json:"turns"`
	URL     string `json:"url"`
	Created string `json:"created"`
}

func (x *cli) sessions() ([]sessionInfo, error) {
	var out struct {
		Sessions []sessionInfo `json:"sessions"`
	}
	err := x.get("/v1/sessions", &out)
	return out.Sessions, err
}

func sessionsCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	list, err := x.sessions()
	if err != nil {
		return err
	}
	cur := loadCurrentSession()
	if x.json {
		return printJSON(map[string]any{"current": cur, "sessions": list})
	}
	var rows [][]string
	for _, s := range list {
		mark := " "
		if s.ID == cur {
			mark = paint(cAccB, "*")
		}
		created, _ := time.Parse(time.RFC3339, s.Created)
		rows = append(rows, []string{mark, s.ID, s.Driver, fmt.Sprint(s.Turns), humanTime(created)})
	}
	table(os.Stdout, []string{" ", "SESSION", "DRIVER", "TURNS", "CREATED"}, rows)
	return nil
}

func rmCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	if len(x.args) != 1 {
		return usageError("usage: wrapi rm SESSION_ID")
	}
	if err := x.call("DELETE", "/v1/sessions?id="+url.QueryEscape(x.arg(0)), nil, nil); err != nil {
		return err
	}
	return x.done(map[string]any{"deleted": x.arg(0)}, "deleted session "+x.arg(0))
}

// --- drivers / login / browser / window ---

func driversCmd(x *cli) error {
	x.client()
	byRank := x.fs.Bool("rank", false, "order the sites as `auto` would try them now, with what it goes by")
	category := x.fs.String("category", "", "catalog: only this `category`: "+strings.Join(driver.Categories, ", "))
	routes := x.fs.Bool("routes", false, "list the router/ROUTE drivers of the szmelc-router behind the server, one per line")
	if err := x.parse(); err != nil {
		return err
	}
	if *routes {
		ids, err := x.api().Routes(context.Background())
		if err != nil {
			return err
		}
		for _, id := range ids {
			fmt.Println(id)
		}
		return nil
	}
	switch verb := x.arg(0); verb {
	case "":
	case "catalog":
		return x.driversCatalog(*category)
	case "show":
		if x.arg(1) == "" {
			return usageError("usage: wrapi drivers show ID")
		}
		return x.driverShow(x.arg(1))
	default:
		return usageError(fmt.Sprintf("unknown verb %q (see `wrapi drivers --help`)", verb))
	}
	list, err := x.api().Drivers(context.Background())
	if err != nil {
		return err
	}
	if *byRank {
		return x.driversRank(rankRows(list))
	}
	if x.json {
		var raw struct {
			Data json.RawMessage `json:"data"`
		}
		if err := x.get("/v1/models", &raw); err != nil {
			return err
		}
		return printJSON(raw.Data)
	}
	var rows [][]string
	for _, d := range list {
		mark := " "
		if d.Default {
			mark = paint(cAccB, "*")
		}
		login := paint(cDim, "no login")
		if d.LoginURL != "" {
			login = "wrapi login " + d.ID
		} else if len(d.Members) > 0 {
			login = ""
		}
		status := d.Status
		if status == "cooling" {
			status = paint(cErr, "back in "+backIn(d.CooldownS))
		} else if d.AvgMS > 0 {
			status = fmt.Sprintf("%s, %.0f s", d.Status, float64(d.AvgMS)/1000)
		}
		what := "" // auto and pool are names for sites, not sites
		if len(d.Members) == 0 {
			if e, ok := driver.Find(d.ID); ok {
				what = clip(e.Summary, 56)
			}
		}
		rows = append(rows, []string{mark, driverColor(d.ID), d.Label, login, status, what})
	}
	table(os.Stdout, []string{" ", "DRIVER", "SITE", "LOGIN", "STATUS", "WHAT IT IS"}, rows)
	return nil
}

// rankRow is what "auto" knows about one site.
type rankRow struct {
	Site      string   `json:"site"`
	Score     *float64 `json:"score"`   // 0-100, less penalties; null: never chosen
	Success   *float64 `json:"success"` // percent of the recent requests; null: none yet
	Recent    int      `json:"recent"`  // how many requests that is
	Today     int      `json:"today"`   // answers
	Daily     int      `json:"daily"`   // the cap (0: none)
	AvgMS     int      `json:"avg_ms"`
	Good      []string `json:"good"`
	Weak      []string `json:"weak"`
	Cooling   int      `json:"cooldown_s"`
	Excluded  string   `json:"excluded"` // "": may be chosen
	LastError string   `json:"last_error"`
}

// rankRows puts the sites in the order in which "auto" tries them, those it
// never chooses last.
func rankRows(list []client.Driver) []rankRow {
	place := map[string]int{}
	for _, d := range list {
		if d.ID == driver.AutoID {
			for i, m := range d.Members {
				place[m] = i - len(d.Members)
			}
		}
	}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b client.Driver) int { return place[a.ID] - place[b.ID] })
	percent := func(v float64) *float64 {
		v = math.Round(v*1000) / 10
		return &v
	}
	rows := []rankRow{}
	for _, d := range list {
		if len(d.Members) > 0 {
			continue // auto and pool themselves
		}
		r := rankRow{
			Site: d.ID, Recent: d.Recent, Today: d.Today, AvgMS: d.AvgMS, Good: []string{}, Weak: []string{},
			Cooling: d.CooldownS, Excluded: d.Excluded, LastError: d.LastError,
		}
		if d.Recent > 0 {
			r.Success = percent(float64(d.RecentOK) / float64(d.Recent))
		}
		if _, ok := place[d.ID]; ok && d.Auto != nil {
			r.Score, r.Daily = percent(d.Score), d.Auto.Daily
			r.Good, r.Weak = append(r.Good, d.Auto.Good...), append(r.Weak, d.Auto.Weak...)
		}
		rows = append(rows, r)
	}
	return rows
}

func (x *cli) driversRank(list []rankRow) error {
	if x.json {
		return printJSON(list)
	}
	var rows [][]string
	for _, r := range list {
		score, success, today, avg := "-", "-", fmt.Sprint(r.Today), "-"
		if r.Score != nil {
			score = fmt.Sprintf("%.0f", *r.Score)
		}
		if r.Success != nil {
			success = fmt.Sprintf("%.0f%% of %d", *r.Success, r.Recent)
		}
		if r.Daily > 0 {
			today = fmt.Sprintf("%d/%d", r.Today, r.Daily)
		}
		if r.AvgMS > 0 {
			avg = fmt.Sprintf("%.0f s", float64(r.AvgMS)/1000)
		}
		state := paint(cDim, r.Excluded)
		if r.Cooling > 0 {
			state = paint(cErr, "back in "+backIn(r.Cooling))
			if r.LastError != "" {
				state += paint(cDim, ": "+oneLine(r.LastError, 60))
			}
		}
		rows = append(rows, []string{
			paint(cAcc, r.Site), score, success, today, avg, strings.Join(r.Good, ","), strings.Join(r.Weak, ","), state,
		})
	}
	table(os.Stdout, []string{"DRIVER", "SCORE", "SUCCESS", "TODAY", "TIME", "GOOD AT", "WEAK AT", "NOT NOW"}, rows)
	return nil
}

// backIn shows the rest of a cooldown.
func backIn(seconds int) string {
	d := time.Duration(seconds) * time.Second
	if d >= time.Minute {
		return strings.TrimSuffix(d.Round(time.Minute).String(), "0s")
	}
	return d.String()
}

func loginCmd(x *cli) error {
	x.client()
	wait := x.fs.Duration("wait", 2*time.Minute, "how long to wait for the login (0: do not wait)")
	qr := x.fs.String("qr", "", "save a screenshot of the login page (QR code) to this `file`")
	if err := x.parse(); err != nil {
		return err
	}
	if len(x.args) != 1 {
		return usageError("usage: wrapi login DRIVER   (see wrapi drivers)")
	}
	type result struct {
		Status   string `json:"status"`
		LoggedIn bool   `json:"logged_in"`
		Session  string `json:"session"`
		Hint     string `json:"hint"`
	}
	var out result
	body := map[string]any{"driver": x.arg(0)}
	if err := x.post("/v1/login", body, &out); err != nil {
		return err
	}
	if !out.LoggedIn {
		fmt.Fprintln(os.Stderr, out.Hint)
	}
	for deadline := time.Now().Add(*wait); !out.LoggedIn; {
		// The QR code rotates: keep the saved one fresh.
		if *qr != "" {
			if err := x.download("/v1/screenshot?session="+url.QueryEscape(out.Session), *qr); err != nil {
				return err
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(3 * time.Second)
		if err := x.post("/v1/login", body, &out); err != nil {
			return err
		}
	}
	if !out.LoggedIn && *wait > 0 {
		return fmt.Errorf("no login within %s", *wait)
	}
	return x.done(out, out.Status)
}

func (x *cli) download(path, file string) error {
	resp, err := x.request("GET", path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o600)
}

func browserCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	var out struct {
		State   string `json:"state"`
		Profile string `json:"profile"`
		Path    string `json:"path"`
	}
	var err error
	switch verb := x.arg(0); verb {
	case "", "status":
		err = x.get("/v1/browser", &out)
	case "start", "stop", "restart":
		err = x.post("/v1/browser", map[string]any{"action": verb}, &out)
	default:
		return usageError("usage: wrapi browser [status|start|stop|restart]")
	}
	if err != nil {
		return err
	}
	return x.done(out, fmt.Sprintf("%s  profile %s  %s", paint(cAccB, out.State), out.Profile, paint(cDim, out.Path)))
}

type windowState struct {
	Present   bool   `json:"present"`
	Error     string `json:"error,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Display   string `json:"display,omitempty"`
	Desktop   string `json:"desktop,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
	Workspace int    `json:"workspace,omitempty"`
	Floating  bool   `json:"floating,omitempty"`
	At        []int  `json:"at,omitempty"`
	Size      []int  `json:"size,omitempty"`
}

func (w windowState) String() string {
	if w.Mode == engine.ModeVirtual {
		return strings.TrimSpace("none (virtual display " + w.Display + ")")
	}
	if w.Mode == engine.ModeHeadless {
		return "none (headless)"
	}
	if !w.Present && w.Desktop == "" && w.Error != "" {
		return "not managed: " + w.Error
	}
	if !w.Present {
		return "not found (" + w.Error + ")"
	}
	s := fmt.Sprintf("mode=%s workspace=%d floating=%v", w.Mode, w.Workspace, w.Floating)
	if w.Hidden {
		s += " hidden"
	}
	if len(w.At) == 2 && len(w.Size) == 2 {
		s += fmt.Sprintf(" at=%d,%d size=%dx%d", w.At[0], w.At[1], w.Size[0], w.Size[1])
	}
	if w.Desktop != "" {
		s += " on " + w.Desktop
	}
	return s
}

func windowCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	var out windowState
	var err error
	if mode := x.arg(0); mode == "" {
		err = x.get("/v1/window", &out)
	} else {
		err = x.post("/v1/window", map[string]any{"mode": mode}, &out)
	}
	if err != nil {
		return err
	}
	return x.done(out, out.String())
}

// --- service ---

func statusCmd(x *cli) error {
	if err := x.client().parse(); err != nil {
		return err
	}
	service := unitState()
	var health struct {
		Status  string `json:"status"`
		Browser string `json:"browser"`
		Profile string `json:"profile"`
		Model   string `json:"model"`
		Mode    string `json:"mode"`
		PID     int    `json:"pid"`
		Uptime  int64  `json:"uptime_s"`
	}
	herr := x.get("/health", &health)
	var win windowState
	var list []sessionInfo
	if herr == nil {
		_ = x.get("/v1/window", &win)
		list, _ = x.sessions()
	}
	if x.json {
		v := map[string]any{"service": service, "current_session": loadCurrentSession()}
		if herr != nil {
			v["error"] = herr.Error()
		} else {
			v["server"], v["window"], v["sessions"] = health, win, len(list)
		}
		return printJSON(v)
	}
	rows := [][]string{{paint(cDim, "service"), service}}
	if herr != nil {
		rows = append(rows, []string{paint(cDim, "server"), paint(cErr, "unreachable: ") + herr.Error()})
	} else {
		rows = append(rows,
			[]string{paint(cDim, "server"), fmt.Sprintf("%s (%s)", health.Status, health.Model)},
			[]string{paint(cDim, "uptime"), fmt.Sprintf("%s (pid %d)", time.Duration(health.Uptime)*time.Second, health.PID)},
			[]string{paint(cDim, "browser"), health.Browser},
			[]string{paint(cDim, "profile"), health.Profile},
			[]string{paint(cDim, "window"), win.String()},
			[]string{paint(cDim, "sessions"), fmt.Sprintf("%d (current: %s)", len(list), loadCurrentSession())})
	}
	table(os.Stdout, nil, rows)
	return nil
}

func logsCmd(x *cli) error {
	n := x.fs.Int("n", 50, "number of lines")
	follow := x.fs.Bool("f", false, "keep following")
	if err := x.parse(); err != nil {
		return err
	}
	args := []string{"--user", "-u", "wrapi.service", "-n", fmt.Sprint(*n), "--no-pager"}
	if *follow {
		args = append(args, "-f")
	}
	return passthrough("journalctl", args...)
}

func passthrough(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	return err
}

// --- chat ---

func chatCmd(x *cli) error {
	x.client()
	session := x.fs.String("session", "", "session `id` (default: the current one)")
	drv := x.fs.String("driver", "", "`driver` (site) to use")
	fresh := x.fs.Bool("new", false, "start a fresh session")
	pc := x.promptFlags()
	attached := x.fileFlag()
	if err := x.parse(); err != nil {
		return err
	}
	if slices.Contains(*attached, "-") {
		return usageError("chat reads its messages from stdin; name the files")
	}
	choice, err := pc.choice("")
	if err != nil {
		return err
	}
	id := *session
	switch {
	case id != "":
	case *fresh:
		id = fmt.Sprintf("chat-%d", time.Now().Unix())
	case *drv != "":
		id = "say-" + *drv
	default:
		id = loadCurrentSession()
	}
	var out struct {
		Session string `json:"session"`
		Driver  string `json:"driver"`
	}
	if err := x.post("/v1/sessions", map[string]any{"id": id, "driver": *drv}, &out); err != nil {
		return err
	}
	saveCurrentSession(out.Session)
	runChat(x, out.Driver, out.Session, choice, *attached)
	return nil
}

// --- pipe (JSONL bridge) ---

func pipeCmd(x *cli) error {
	x.client()
	drv := x.fs.String("driver", "", "default `driver` (site)")
	if err := x.parse(); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	fail := func(msg string) { _ = enc.Encode(map[string]any{"error": msg}) }
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			Prompt   string `json:"prompt"`
			Session  string `json:"session"`
			Driver   string `json:"driver"`
			Fresh    *bool  `json:"fresh"`
			Followup bool   `json:"followup"`
			TimeoutS int    `json:"timeout_s"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fail("invalid JSONL: " + err.Error())
			continue
		}
		if req.Prompt == "" {
			fail(`field "prompt" required`)
			continue
		}
		if req.Driver == "" {
			req.Driver = *drv
		}
		body := map[string]any{
			"prompt": req.Prompt, "session": req.Session, "driver": req.Driver, "timeout_s": req.TimeoutS,
		}
		path := "/v1/ask"
		switch {
		case req.Followup:
			path = "/v1/followup"
		case req.Fresh != nil && !*req.Fresh:
			// Continue the conversation, or begin it.
			path = "/v1/say"
		case req.Session == "":
			body["ephemeral"] = true
		}
		var out json.RawMessage
		if err := x.post(path, body, &out); err != nil {
			fail(err.Error())
			continue
		}
		_ = enc.Encode(out)
	}
	return sc.Err()
}
