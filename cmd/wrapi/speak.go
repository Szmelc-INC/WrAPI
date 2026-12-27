package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// speakPlayers are the audio players `wrapi speak` tries, in order, with the
// format each is fed (pw-play and paplay read files through libsndfile, so
// they get WAV; mpv and ffplay take MP3) and the arguments that make them
// play one file and quit.
var speakPlayers = []struct {
	name, format string
	args         []string
}{
	{"pw-play", "wav", nil},
	{"paplay", "wav", nil},
	{"mpv", "mp3", []string{"--no-video", "--really-quiet"}},
	{"ffplay", "mp3", []string{"-nodisp", "-autoexit", "-loglevel", "quiet"}},
}

// speakCmd is a `say`-like front end to text to speech: it synthesizes the
// text over /v1/audio/speech and plays it with the first player found.
func speakCmd(x *cli) error {
	x.client()
	maxChars := x.fs.Int("max-chars", 0, "speak at most this many `characters` (cut at a word boundary; 0: all)")
	player := x.fs.String("player", "", "audio `player` to use (default: first of pw-play, paplay, mpv, ffplay)")
	drv := x.fs.String("driver", "", "`driver` that reads aloud (default: every driver with read-aloud, pool first)")
	keep := x.fs.String("o", "", "also keep the audio in this `file`")
	timeout := x.fs.Int("timeout", 0, "request timeout in `seconds`")
	if err := x.parse(); err != nil {
		return err
	}
	args := x.args
	if len(args) == 0 {
		args = []string{"-"}
	}
	text, err := promptText(args)
	if err != nil {
		return err
	}
	text = cutText(strings.ToValidUTF8(text, ""), *maxChars)
	if text == "" {
		return usageError("usage: wrapi speak [TEXT…|-] [-max-chars N] [-player P]")
	}
	name, format, pargs, err := pickPlayer(*player)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeout)*time.Second)
		defer cancel()
	}
	resp, err := x.api().Do(ctx, "POST", "/v1/audio/speech", map[string]any{
		"input": text, "driver": *drv, "response_format": format, "timeout_s": *timeout,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if e := resp.Header.Get("X-Wrapi-Transcode-Error"); e != "" {
		fmt.Fprintf(os.Stderr, "wrapi: not converted to %s: %s\n", format, e)
	}
	path := *keep
	if path == "" {
		f, err := os.CreateTemp("", "wrapi-speak-*."+ttsFormats[format])
		if err != nil {
			return err
		}
		path = f.Name()
		f.Close()
		defer os.Remove(path)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cmd := exec.Command(name, append(pargs, path)...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// pickPlayer returns the named player, or the first known one on PATH.
func pickPlayer(want string) (name, format string, args []string, err error) {
	for _, p := range speakPlayers {
		if want != "" && p.name != want {
			continue
		}
		if _, err := exec.LookPath(p.name); err == nil {
			return p.name, p.format, p.args, nil
		}
	}
	if want != "" {
		if _, err := exec.LookPath(want); err != nil {
			return "", "", nil, fmt.Errorf("player %q not found", want)
		}
		return want, "mp3", nil, nil
	}
	return "", "", nil, fmt.Errorf("no audio player found (install pipewire, pulseaudio-utils, mpv or ffmpeg)")
}

// cutText trims text to at most max runes (0: no limit), cutting at the last
// space before the limit when there is one, so a word or a multi-byte
// letter (ą, ż, …) is never split.
func cutText(text string, max int) string {
	text = strings.TrimSpace(text)
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	r := []rune(text)[:max]
	if i := strings.LastIndexFunc(string(r), unicode.IsSpace); i > 0 {
		return strings.TrimSpace(string(r)[:i])
	}
	return string(r)
}
