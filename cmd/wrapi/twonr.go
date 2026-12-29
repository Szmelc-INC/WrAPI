package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"wrapi/internal/twonr"
)

var twonrVerbs = []string{"login", "numbers", "inbox", "send", "calls", "status", "logout"}

func twonrFile() string { return filepath.Join(stateDir(), "2nr.json") }

func twonrHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"login EMAIL", "log in; the password is asked for, or read from stdin"},
		{"login -with-token", "use the token of an open session, asked for or read from stdin (accounts made with Google have no password)"},
		{"numbers", "your numbers and until when they are yours"},
		{"inbox", "messages of all numbers"},
		{"inbox NUMBER PHONE", "the conversation of one of your numbers with PHONE"},
		{"send TO TEXT…", "text a Polish number from your only number, or -from NUMBER; asks first, or takes -yes"},
		{"calls [NUMBER]", "the call log, of all numbers or one"},
		{"status", "who is logged in, and the account's identity check"},
		{"logout", "end the session and forget it"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s NUMBER is an ID from `wrapi 2nr numbers` or the number itself.\n", paint(cDim, "numbers:"))
	fmt.Fprintf(w, "%s the token stays in %s (mode 0600); the password is never saved.\n", paint(cDim, "secrets:"), twonrFile())
	fmt.Fprintf(w, "%s unofficial, read from the Android app 2.1.18 and not yet tried on the live service.\n", paint(cDim, "state:  "))
}

// readSecret reads one line: from a terminal without showing it, or from
// a pipe.
func readSecret(prompt string) (string, error) {
	if isTerminal(os.Stdin) {
		stty := func(arg string) error {
			c := exec.Command("stty", arg)
			c.Stdin = os.Stdin
			return c.Run()
		}
		if err := stty("-echo"); err != nil {
			return "", errors.New("cannot hide what you type here; pipe the secret into the command instead")
		}
		defer stty("echo")
		// Ctrl-C must not leave the terminal without echo.
		sig := make(chan os.Signal, 1)
		done := make(chan struct{})
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		defer func() { signal.Stop(sig); close(done) }()
		go func() {
			select {
			case <-sig:
				stty("echo")
				fmt.Fprintln(os.Stderr)
				os.Exit(130)
			case <-done:
			}
		}()
		fmt.Fprint(os.Stderr, prompt)
		defer fmt.Fprintln(os.Stderr)
	}
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, 64<<10)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	if line = strings.TrimRight(line, "\r\n"); line == "" {
		return "", errors.New("nothing was entered")
	}
	return line, nil
}

func twonrCmd(x *cli) error {
	x.withJSON()
	withToken := x.fs.Bool("with-token", false, "login: read a session token instead of a password")
	from := x.fs.String("from", "", "send: your `number` to text from")
	yes := x.fs.Bool("yes", false, "send: do not ask")
	if err := x.parse(); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	s, err := twonr.Load(twonrFile())
	if err != nil {
		return err
	}
	c := &twonr.Client{Base: envStr("WRAPI_2NR_URL", twonr.DefaultBase), Token: s.Token}
	if err := twonr.CheckBase(c.Base); err != nil {
		return err
	}
	verb := x.arg(0)
	if verb != "login" { // there Ctrl-C has to restore the terminal first
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	switch verb {
	case "login":
		return twonrLogin(ctx, x, c, s, *withToken)
	case "numbers", "":
		ns, err := c.Numbers(ctx)
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(ns)
		}
		var rows [][]string
		for _, n := range ns {
			rows = append(rows, []string{n.ID, paint(cAcc, n.Number), n.Name, paint(cDim, n.Until)})
		}
		return twonrTable(rows, "no numbers", "ID", "NUMBER", "NAME", "UNTIL")
	case "inbox":
		var ms []twonr.Message
		switch len(x.args) {
		case 1:
			ms, err = c.Inbox(ctx)
		case 3:
			var n twonr.Number
			if n, err = twonrNumber(ctx, c, x.arg(1)); err == nil {
				ms, err = c.Thread(ctx, n.ID, x.arg(2))
			}
		default:
			return usageError("usage: wrapi 2nr inbox [NUMBER PHONE]")
		}
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(ms)
		}
		var rows [][]string
		for _, m := range ms {
			rows = append(rows, []string{paint(cDim, m.Date), m.NumberID, direction(m.Outgoing), paint(cAcc, m.Phone), strings.Join(strings.Fields(m.Text), " ")})
		}
		return twonrTable(rows, "no messages", "DATE", "ID", "", "PHONE", "TEXT")
	case "send":
		return twonrSend(ctx, x, c, *from, *yes)
	case "calls":
		if len(x.args) > 2 {
			return usageError("usage: wrapi 2nr calls [NUMBER]")
		}
		var ns []twonr.Number
		if x.arg(1) != "" {
			n, err := twonrNumber(ctx, c, x.arg(1))
			if err != nil {
				return err
			}
			ns = append(ns, n)
		} else if ns, err = c.Numbers(ctx); err != nil {
			return err
		}
		all := []twonr.Call{}
		for _, n := range ns {
			cs, err := c.Calls(ctx, n.ID)
			if err != nil {
				return err
			}
			all = append(all, cs...)
		}
		if x.json {
			return printJSON(all)
		}
		var rows [][]string
		for _, k := range all {
			phone := k.From
			if k.Outgoing {
				phone = k.To
			}
			rows = append(rows, []string{paint(cDim, k.Date), k.NumberID, direction(k.Outgoing), paint(cAcc, phone), k.Result, fmt.Sprintf("%ds", k.Seconds)})
		}
		return twonrTable(rows, "no calls", "DATE", "ID", "", "PHONE", "RESULT", "TALKED")
	case "status":
		id, err := c.Status(ctx)
		if err != nil {
			return err
		}
		if x.json {
			return printJSON(map[string]string{"email": s.Email, "identity_status": id})
		}
		fmt.Printf("%s %s\n%s %s\n", paint(cDim, "account: "), s.Email, paint(cDim, "identity:"), id)
		return nil
	case "logout":
		if s.Token == "" {
			fmt.Fprintln(os.Stderr, "not logged in")
			return nil
		}
		err := c.Logout(ctx)
		// Forget the token even when the service could not be told; the
		// device id stays, so the next login is the same device.
		if serr := (twonr.Session{Device: s.Device}).Save(twonrFile()); serr != nil {
			return serr
		}
		if err != nil && !errors.Is(err, twonr.ErrLogin) {
			return fmt.Errorf("forgotten here, but the service was not told: %w", err)
		}
		fmt.Fprintln(os.Stderr, "logged out")
		return nil
	default:
		return usageError(fmt.Sprintf("unknown verb %q (have: %s)", verb, strings.Join(twonrVerbs, ", ")))
	}
}

func twonrLogin(ctx context.Context, x *cli, c *twonr.Client, s twonr.Session, withToken bool) error {
	email := x.arg(1)
	if len(x.args) > 2 || email == "" && !withToken {
		return usageError("usage: wrapi 2nr login EMAIL (the password is asked for) | login -with-token")
	}
	if s.Device == "" {
		s.Device = twonr.NewDevice()
	}
	if withToken {
		token, err := readSecret("2nr session token: ")
		if err != nil {
			return err
		}
		if strings.ContainsAny(token, "; \t") {
			return errors.New("that is not a token: give only its value, without \"token=\" and \";\"")
		}
		c.Token = token
		if _, err := c.Status(ctx); err != nil {
			return err
		}
	} else {
		password, err := readSecret("2nr password for " + email + ": ")
		if err != nil {
			return err
		}
		c.Token = ""
		if err := c.Login(ctx, email, password, s.Device); err != nil {
			return err
		}
	}
	s.Email, s.Token = email, c.Token
	if err := s.Save(twonrFile()); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "logged in")
	return nil
}

// twonrSend texts somebody, after a yes: from the terminal or -yes.
func twonrSend(ctx context.Context, x *cli, c *twonr.Client, from string, yes bool) error {
	if len(x.args) < 3 {
		return usageError("usage: wrapi 2nr send [-from NUMBER] [-yes] TO TEXT…")
	}
	to, err := twonr.Recipient(x.arg(1))
	if err != nil {
		return usageError(err.Error())
	}
	if !yes && !isTerminal(os.Stdin) {
		return usageError("an SMS reaches a real person: confirm in a terminal, or pass -yes")
	}
	body := strings.Join(x.args[2:], " ")
	n, err := twonrNumber(ctx, c, from)
	if err != nil {
		return err
	}
	if !yes {
		fmt.Fprintf(os.Stderr, "from %s to %s: %q (%d characters)\nsend? [y/N] ", n.Number, to, body, len([]rune(body)))
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not sent")
		}
	}
	if err := c.Send(ctx, n.ID, to, body); err != nil {
		return fmt.Errorf("%w (look at `wrapi 2nr inbox` before sending it again)", err)
	}
	if x.json {
		return printJSON(map[string]string{"from": n.Number, "to": to, "text": body})
	}
	fmt.Fprintln(os.Stderr, "sent from "+n.Number+" to "+to)
	return nil
}

// twonrNumber is the account's number called want, or its only one.
func twonrNumber(ctx context.Context, c *twonr.Client, want string) (twonr.Number, error) {
	ns, err := c.Numbers(ctx)
	if err != nil {
		return twonr.Number{}, err
	}
	if want != "" {
		return twonr.Find(ns, want)
	}
	if len(ns) != 1 {
		return twonr.Number{}, usageError(fmt.Sprintf("the account has %d numbers: choose one with -from (see wrapi 2nr numbers)", len(ns)))
	}
	return ns[0], nil
}

func twonrTable(rows [][]string, none string, header ...string) error {
	if len(rows) == 0 {
		fmt.Fprintln(os.Stderr, none)
		return nil
	}
	table(os.Stdout, header, rows)
	return nil
}

func direction(outgoing bool) string {
	if outgoing {
		return "→"
	}
	return "←"
}
