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

	"wrapi/internal/mcp"
	"wrapi/internal/media"
)

var mediaVerbs = []string{"image", "video", "music", "speech", "providers"}

func mediaHelp(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n", paint(cAccB, "Verbs"))
	var rows [][]string
	for _, k := range media.Kinds {
		var ids []string
		for _, p := range media.For(k) {
			ids = append(ids, p.ID)
		}
		rows = append(rows, []string{"  " + paint(cAcc, string(k)+" PROMPT…"), "with " + strings.Join(ids, ", ")})
	}
	rows = append(rows, []string{"  " + paint(cAcc, "providers"), "who makes what, the free limits, which keys are set"})
	table(w, nil, rows)
	fmt.Fprintf(w, "\n%s prompts go to third parties: nothing private.\n", paint(cErr, "Note:"))
}

// mediaCmd makes a picture, video, music or speech and saves the file.
func mediaCmd(x *cli) error {
	x.withJSON()
	out := x.fs.String("o", "", "write to this `file` (default: KIND-TIME.EXT here; - for stdout)")
	provider := x.fs.String("provider", "auto", "`provider` (auto | "+strings.Join(media.Names(), " | ")+")")
	model := x.fs.String("model", "", "`model`, for providers with several")
	voice := x.fs.String("voice", "", "speech: `voice`, by the provider's own name")
	width := x.fs.Int("width", 0, "image, video: width in `pixels`")
	height := x.fs.Int("height", 0, "image, video: height in `pixels`")
	seconds := x.fs.Int("seconds", 0, "video: length in `seconds`")
	seed := x.fs.Int64("seed", 0, "`seed` (default: random)")
	timeout := x.fs.Int("timeout", 600, "give up after `seconds`")
	if err := x.parse(); err != nil {
		return err
	}
	verb := x.arg(0)
	if verb == "" || verb == "providers" {
		return mediaProviders(x)
	}
	if !contains(mediaVerbs, verb) {
		return usageError(fmt.Sprintf("unknown verb %q (one of: %s)", verb, strings.Join(mediaVerbs, ", ")))
	}
	prompt, err := promptText(x.args[1:])
	if err != nil {
		return err
	}
	if prompt == "" || *width < 0 || *height < 0 || *seconds < 0 || *seed < 0 || *timeout <= 0 {
		return usageError("wrapi media " + verb + " PROMPT [-o FILE] [--provider P] (numbers must be positive)")
	}
	// Before spending an allowance on a file that cannot be written.
	if *out != "" && *out != "-" {
		if st, err := os.Stat(filepath.Dir(*out)); err != nil {
			return err
		} else if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", filepath.Dir(*out))
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(*timeout)*time.Second)
	defer cancel()
	r, err := media.Generate(ctx, *provider, media.Request{
		Kind: media.Kind(verb), Prompt: prompt, Model: *model, Voice: *voice,
		Width: *width, Height: *height, Seconds: *seconds, Seed: *seed,
	})
	if err != nil {
		return err
	}
	if *out == "-" {
		_, err := os.Stdout.Write(r.Data)
		return err
	}
	path := *out
	if path == "" {
		path = mediaName(r.Kind)
	}
	if path, err = r.Save(path); err != nil {
		return err
	}
	if x.json {
		return printJSON(mediaInfo(r, path))
	}
	fmt.Println(path)
	fmt.Fprintf(os.Stderr, "%d bytes of %s from %s\n", len(r.Data), r.Mime, r.Provider)
	return nil
}

func mediaName(k media.Kind) string {
	return string(k) + "-" + strings.Replace(time.Now().Format("20060102-150405.000"), ".", "-", 1)
}

func mediaInfo(r media.Result, path string) map[string]any {
	return map[string]any{"file": path, "bytes": len(r.Data), "kind": r.Kind, "mime": r.Mime, "provider": r.Provider, "seed": r.Seed}
}

func mediaProviders(x *cli) error {
	type entry struct {
		media.Provider
		Ready bool `json:"ready"`
	}
	var list []entry
	var rows [][]string
	for _, p := range media.Providers() {
		var kinds []string
		for _, k := range p.Kinds {
			kinds = append(kinds, string(k))
		}
		state := "ready"
		if p.Ready() != nil {
			state = "needs $" + strings.Join(p.Env, ", $")
		} else if p.Manual {
			state = "by name only"
		}
		list = append(list, entry{p, p.Ready() == nil})
		rows = append(rows, []string{paint(cAcc, p.ID), strings.Join(kinds, ","), state, p.Limits, paint(cDim, p.Note)})
	}
	if x.json {
		return printJSON(list)
	}
	table(os.Stdout, []string{"PROVIDER", "MAKES", "STATE", "FREE LIMIT", "NOTE"}, rows)
	return nil
}

// mediaTools is the MCP tool that makes a file in root, the directory being
// worked on. It needs write, and like uploads never works in a home
// directory or /.
func mediaTools(root string, write bool) []mcp.Tool {
	home, _ := os.UserHomeDir()
	if abs, err := filepath.Abs(root); !write || root == "" || err != nil || abs == home || abs == "/" {
		return nil
	}
	return []mcp.Tool{{
		Name:        "wrapi_media",
		Description: "Make an image, a short video, music or speech with free services and save it as a new file in the working directory: {file, bytes, kind, mime, provider, seed}. Images and speech take seconds, music minutes. The prompt goes to a third party: nothing private.",
		Schema: schema([]string{"kind", "prompt", "path"}, map[string]any{
			"kind":     prop("string", "image, video, music or speech"),
			"prompt":   prop("string", "what to make; for speech the text to read"),
			"path":     prop("string", "new file, relative to the working directory; without an extension it gets the right one"),
			"provider": prop("string", "auto (default) or one of: "+strings.Join(media.Names(), ", ")),
			"voice":    prop("string", "speech: the provider's name of a voice"),
			"width":    prop("integer", "image, video: pixels"),
			"height":   prop("integer", "image, video: pixels"),
			"seconds":  prop("integer", "video: length"),
		}),
		Run: func(ctx context.Context, c mcp.Call) (string, error) {
			var a struct {
				Kind, Prompt, Path, Provider, Voice string
				Width, Height, Seconds              int
			}
			if err := toolArgs(c, &a); err != nil {
				return "", err
			}
			if a.Width < 0 || a.Height < 0 || a.Seconds < 0 {
				return "", errors.New("width, height and seconds must be positive")
			}
			path, err := newFileIn(root, a.Path)
			if err != nil {
				return "", err
			}
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			r, err := media.Generate(ctx, a.Provider, media.Request{
				Kind: media.Kind(a.Kind), Prompt: a.Prompt, Voice: a.Voice,
				Width: a.Width, Height: a.Height, Seconds: a.Seconds,
			})
			if err != nil {
				return "", err
			}
			if filepath.Ext(path) == "" && r.Ext != "" {
				if path, err = newFileIn(root, a.Path+"."+r.Ext); err != nil {
					return "", err
				}
			}
			if path, err = r.Save(path); err != nil {
				return "", err
			}
			return jsonText(mediaInfo(r, path))
		},
	}}
}

// newFileIn resolves path to a file that does not exist yet, in an existing
// directory inside root, with nothing hidden on the way.
func newFileIn(root, path string) (string, error) {
	name := filepath.Base(path)
	if path == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		return "", errors.New("path must name a file")
	}
	dir, err := insideRoot(root, filepath.Dir(path))
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("%s: hidden files and directories are not written", rel)
		}
	}
	full := filepath.Join(dir, name)
	if _, err := os.Lstat(full); err == nil {
		return "", fmt.Errorf("%s already exists", rel)
	}
	return full, nil
}
