package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wrapi/internal/profile"
)

func profileHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, v := range [][2]string{
		{"list", "all profiles with size, cache and state (* current)"},
		{"current", "print the selected profile"},
		{"use NAME", "select a profile; a running server switches to it live"},
		{"new NAME", "create an empty profile (--use selects it)"},
		{"link NAME DIR", "register an existing directory without copying it"},
		{"copy NAME NEW", "copy a profile with all its logins"},
		{"rename OLD NEW", "rename a profile"},
		{"rm NAME", "delete a profile (a linked directory is only unregistered)"},
		{"export [NAME]", "write NAME to a .zip, or .tar.gz by the name of -o FILE (--cache, --force)"},
		{"export NAME --to-browser DIR", "copy NAME into another Chromium-family browser as a new profile (--to-profile X)"},
		{"import NAME SRC", "create NAME from an export, or from one profile of Chromium/Thorium/Brave/Chrome: its user-data dir or a .zip or .tar.gz of it (--from-profile X)"},
		{"import NAME ~/.mozilla/firefox", "create NAME with the cookies, passwords, history and bookmarks of a Firefox profile"},
		{"clean [NAME]", "delete regenerable caches, keep logins and site data"},
		{"path [NAME]", "print the profile directory"},
	} {
		rows = append(rows, []string{"  " + paint(cAcc, v[0]), v[1]})
	}
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s %s (default: all but sessions, extensions and cache)\n", paint(cAccB, "Kinds for --only:"), strings.Join(profile.AllKinds, ", "))
	fmt.Fprintf(w, "\n%s exports contain live logins (cookies, WhatsApp keys): treat them like passwords.\n", paint(cErr, "Note:"))
}

func profileCmd(x *cli) error {
	x.client()
	out := x.fs.String("o", "", "export: output `file` (default wrapi-NAME-DATE.zip)")
	cache := x.fs.Bool("cache", false, "export/import: include the regenerable caches")
	force := x.fs.Bool("force", false, "export/import: replace an existing file or profile (a replaced profile is kept as a backup)")
	use := x.fs.Bool("use", false, "new/link/copy/import: also select the profile")
	from := x.fs.String("from-profile", "", "import: `profile` directory inside the source user-data dir (default \"Default\"; Firefox: directory or name, default the one it starts with)")
	only := x.fs.String("only", "", "import/export to a browser: comma-separated `kinds` to copy (see Kinds above)")
	domains := x.fs.String("domains", "", "import: keep only these `sites`' cookies, passwords and IndexedDB, from Firefox also history and bookmarks (comma-separated)")
	keyApp := x.fs.String("keyring-app", "", "import: keyring `application` of the source's Safe Storage key (default: guessed, e.g. chromium, chrome, brave)")
	primary := x.fs.String("primary-password-file", "", "import from Firefox: `file` with its primary password, if one is set (- = stdin)")
	toBrowser := x.fs.String("to-browser", "", "export: the other browser's user-data `dir` (e.g. ~/.config/chromium)")
	toProfile := x.fs.String("to-profile", "", "export --to-browser: profile `directory` to create there (default \"WrAPI-NAME\")")
	if err := x.parse(); err != nil {
		return err
	}
	store, err := profile.Open("")
	if err != nil {
		return err
	}
	// Adopt an older profile directory on first use, as serve does.
	if _, err := store.Adopt(legacyProfiles()...); err != nil {
		return err
	}
	verb, name := x.arg(0), x.arg(1)
	need := map[string][2]int{
		"": {0, 1}, "list": {1, 1}, "current": {1, 1}, "use": {2, 2}, "new": {2, 2}, "link": {3, 3},
		"copy": {3, 3}, "rename": {3, 3}, "rm": {2, 2}, "export": {1, 2}, "import": {3, 3}, "clean": {1, 2}, "path": {1, 2},
	}
	if n, ok := need[verb]; !ok || len(x.args) < n[0] || len(x.args) > n[1] {
		return usageError("bad arguments (see `wrapi profile --help`)")
	}
	if name == "" {
		if name, err = store.Current(); err != nil {
			return err
		}
	}

	switch verb {
	case "", "list":
		return x.profileList(store)
	case "current":
		return x.done(map[string]any{"name": name}, name)
	case "path":
		p, err := store.Path(name)
		if err != nil {
			return err
		}
		return x.done(map[string]any{"name": name, "path": p}, p)
	case "use":
		return x.profileUse(store, name)
	case "new":
		p, err := store.Create(name)
		return x.created(store, name, p, *use, err)
	case "link":
		p, err := store.Link(name, x.arg(2))
		return x.created(store, name, p, *use, err)
	case "copy":
		dir, err := store.Path(name)
		if err != nil {
			return err
		}
		var p string
		if err := x.withBrowserStopped(dir, func() (err error) { p, err = store.Copy(name, x.arg(2)); return err }); err != nil {
			return err
		}
		return x.created(store, x.arg(2), p, *use, nil)
	case "rename":
		if err := store.Rename(name, x.arg(2)); err != nil {
			return x.hintInUse(err)
		}
		return x.done(map[string]any{"renamed": name, "to": x.arg(2)}, fmt.Sprintf("renamed %s to %s", name, x.arg(2)))
	case "rm":
		if err := store.Remove(name); err != nil {
			return x.hintInUse(err)
		}
		return x.done(map[string]any{"removed": name}, "removed "+name)
	case "import":
		kinds, err := profile.ParseKinds(*only, *cache)
		if err != nil {
			return usageError(err.Error())
		}
		pw, err := readSecret(*primary)
		if err != nil {
			return err
		}
		t, own, err := store.ImportAny(name, profile.BrowserImport{
			Src: x.arg(2), FromProfile: *from, Kinds: kinds, Domains: splitList(*domains), Force: *force, KeyringApp: *keyApp, PrimaryPassword: pw,
		})
		if err != nil {
			return x.hintInUse(err)
		}
		if !own {
			if err := x.transferDone(t); err != nil || !*use {
				return err
			}
			return x.profileUse(store, name)
		}
		if t.Backup != "" {
			fmt.Fprintf(os.Stderr, "the previous profile is kept as %s\n", t.Backup)
		}
		return x.created(store, name, t.Target, *use, nil)
	case "export":
		if *toBrowser != "" {
			return x.profileToBrowser(store, name, *toBrowser, *toProfile, *only, *cache, *force)
		}
		return x.profileExport(store, name, *out, *cache, *force)
	case "clean":
		dir, err := store.Path(name)
		if err != nil {
			return err
		}
		var freed int64
		if err := x.withBrowserStopped(dir, func() (err error) { freed, err = profile.Clean(dir); return err }); err != nil {
			return err
		}
		return x.done(map[string]any{"name": name, "freed_bytes": freed}, fmt.Sprintf("freed %s from %s", humanBytes(freed), name))
	}
	return nil
}

// readSecret reads one line from a file ("-" = stdin, "" = no secret), so
// that a password never shows up in the process list.
func readSecret(file string) (string, error) {
	if file == "" {
		return "", nil
	}
	var b []byte
	var err error
	if file == "-" {
		b, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
	} else {
		b, err = os.ReadFile(file)
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSuffix(line, "\r"), err
}

// done prints a result as JSON or text.
func (x *cli) done(v any, text string) error {
	if x.json {
		return printJSON(v)
	}
	fmt.Println(text)
	return nil
}

func (x *cli) hintInUse(err error) error {
	if errors.Is(err, profile.ErrInUse) {
		return fmt.Errorf("%w (close that browser, or run `wrapi browser stop`)", err)
	}
	return err
}

func (x *cli) profileList(store *profile.Store) error {
	list, err := store.List()
	if err != nil {
		return err
	}
	if x.json {
		return printJSON(map[string]any{"profiles": list})
	}
	var rows [][]string
	for _, p := range list {
		mark, name := " ", p.Name
		if p.Current {
			mark, name = paint(cAccB, "*"), paint(cAccB, name)
		}
		state := "idle"
		switch {
		case !p.Exists:
			state = paint(cErr, "missing")
		case p.InUse:
			state = paint(cAcc, "running")
		}
		if p.Linked {
			state += paint(cDim, " linked")
		}
		account := p.Account
		if account == "" {
			account = paint(cDim, "-")
		}
		rows = append(rows, []string{mark, name, humanBytes(p.Size), humanBytes(p.Cache), state, account, humanTime(p.Updated), paint(cDim, p.Path)})
	}
	table(os.Stdout, []string{" ", "PROFILE", "SIZE", "CACHE", "STATE", "ACCOUNT", "UPDATED", "PATH"}, rows)
	return nil
}

func (x *cli) created(store *profile.Store, name, path string, use bool, err error) error {
	if err != nil {
		return err
	}
	if use {
		return x.profileUse(store, name)
	}
	return x.done(map[string]any{"name": name, "path": path}, fmt.Sprintf("%s  %s", paint(cAccB, name), paint(cDim, path)))
}

// profileUse selects a profile and moves a running server to it.
func (x *cli) profileUse(store *profile.Store, name string) error {
	if _, err := store.Path(name); err != nil {
		return err
	}
	live := false
	if x.reachable() {
		if err := x.post("/v1/profile", map[string]any{"name": name}, nil); err != nil {
			return fmt.Errorf("switching the running server: %w", err)
		}
		live = true
	}
	path, err := store.Use(name)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("using %s  %s", paint(cAccB, name), paint(cDim, path))
	if live {
		text += "  (server switched)"
	}
	return x.done(map[string]any{"name": name, "path": path, "server_switched": live}, text)
}

func (x *cli) profileExport(store *profile.Store, name, file string, cache, force bool) error {
	dir, err := store.Path(name)
	if err != nil {
		return err
	}
	if file == "" {
		file = fmt.Sprintf("wrapi-%s-%s.zip", name, time.Now().Format("20060102-150405"))
	}
	if file, err = filepath.Abs(file); err != nil {
		return err
	}
	err = x.withBrowserStopped(dir, func() error { return profile.ExportFile(dir, file, cache, force) })
	if err != nil {
		return err
	}
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "the archive contains live logins: keep it as safe as a password")
	return x.done(map[string]any{"name": name, "file": file, "size_bytes": fi.Size()}, fmt.Sprintf("%s  %s", file, paint(cDim, humanBytes(fi.Size()))))
}

// withBrowserStopped runs fn while no browser holds dir. When our own
// server is what holds it, its browser is closed for the duration.
func (x *cli) withBrowserStopped(dir string, fn func() error) error {
	if !profile.InUse(dir) {
		return fn()
	}
	var state struct {
		State string `json:"state"`
		Path  string `json:"path"`
	}
	if err := x.get("/v1/browser", &state); err != nil || !sameDir(state.Path, dir) {
		return x.hintInUse(profile.ErrInUse)
	}
	fmt.Fprintln(os.Stderr, "closing the server's browser for a moment")
	// Ctrl-C must not leave the server without its browser.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := x.post("/v1/browser", map[string]any{"action": "stop"}, nil); err != nil {
		return err
	}
	err := waitFree(ctx, dir)
	if err == nil {
		err = fn()
	}
	if serr := x.post("/v1/browser", map[string]any{"action": "start"}, nil); serr != nil {
		err = errors.Join(err, fmt.Errorf("starting the browser again: %w (try `wrapi browser start`)", serr))
	}
	return err
}

// waitFree waits until the browser process released the profile.
func waitFree(ctx context.Context, dir string) error {
	for i := 0; i < 100; i++ {
		if !profile.InUse(dir) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return profile.ErrInUse
}

// profileToBrowser copies a profile into another browser's user-data dir.
func (x *cli) profileToBrowser(store *profile.Store, name, dst, to, only string, cache, force bool) error {
	dir, err := store.Path(name)
	if err != nil {
		return err
	}
	kinds, err := profile.ParseKinds(only, cache)
	if err != nil {
		return usageError(err.Error())
	}
	if to == "" {
		to = "WrAPI-" + name
	}
	if dst, err = filepath.Abs(dst); err != nil {
		return err
	}
	var t profile.Transfer
	err = x.withBrowserStopped(dir, func() (err error) {
		t, err = profile.ExportBrowser(dir, profile.BrowserExport{Dst: dst, ToProfile: to, Label: "WrAPI " + name, Kinds: kinds, Force: force})
		return err
	})
	if err != nil {
		return x.hintInUse(err)
	}
	t.Name = name
	if err := x.transferDone(t); err != nil {
		return err
	}
	if !x.json {
		fmt.Fprintf(os.Stderr, "start it with: <browser> --user-data-dir=%q --profile-directory=%q\n", dst, to)
	}
	return nil
}

// transferDone reports a browser import or export.
func (x *cli) transferDone(t profile.Transfer) error {
	if x.json {
		return printJSON(t)
	}
	var total int64
	var parts []string
	for _, k := range t.Kinds {
		total += t.Bytes[k]
		parts = append(parts, fmt.Sprintf("%s %s", k, humanBytes(t.Bytes[k])))
	}
	account := t.Account
	if account == "" {
		account = "not signed in"
	}
	fmt.Printf("%s  %s\n", paint(cAccB, t.Target), paint(cDim, "from "+t.Source))
	fmt.Printf("  %d cookies, %d passwords, %d history pages, %d bookmarks, %d IndexedDB origins; account: %s\n", t.Cookies, t.Passwords, t.Pages, t.Bookmarks, t.Origins, account)
	fmt.Printf("  copied %s: %s\n", humanBytes(total), strings.Join(parts, ", "))
	if t.Recrypted > 0 || t.Lost > 0 {
		fmt.Printf("  re-encrypted %d values, %d could not be decrypted (key unavailable)\n", t.Recrypted, t.Lost)
	}
	if t.Backup != "" {
		fmt.Printf("  the previous profile is kept as %s\n", t.Backup)
	}
	for _, w := range t.Warnings {
		fmt.Fprintf(os.Stderr, "%s %s\n", paint(cErr, "warning:"), w)
	}
	return nil
}

func sameDir(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}
