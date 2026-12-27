package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ttsCmd has a site read text aloud and saves the audio (POST
// /v1/audio/speech).
func ttsCmd(x *cli) error {
	x.client()
	out := x.fs.String("o", "", "write the audio to this `file` (default: speech.<format>; - for stdout)")
	drv := x.fs.String("driver", "", "`driver` that reads aloud; a list (a,b) tries them in order (default: every driver with read-aloud, pool first)")
	format := x.fs.String("format", "", "audio `format`: mp3|opus|aac|flac|wav|pcm|native (default: from the -o extension, else mp3; needs ffmpeg unless native)")
	timeout := x.fs.Int("timeout", 0, "request timeout in `seconds`")
	if err := x.parse(); err != nil {
		return err
	}
	text, err := promptText(x.args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return usageError("usage: wrapi tts TEXT [-o FILE] [-driver ID]")
	}
	f := *format
	if f == "" {
		f = "mp3"
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(*out)), ".")
		for k, v := range ttsFormats {
			if ext != "" && (ext == k || ext == v) && k != "native" {
				f = k
			}
		}
	}
	if _, ok := ttsFormats[f]; !ok {
		return usageError(fmt.Sprintf("invalid format %q (want mp3, opus, aac, flac, wav, pcm or native)", f))
	}
	path := *out
	if path == "" {
		path = "speech." + ttsFormats[f]
	}
	ctx := context.Background()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeout)*time.Second)
		defer cancel()
	}
	resp, err := x.api().Do(ctx, "POST", "/v1/audio/speech", map[string]any{
		"input": text, "driver": *drv, "response_format": f, "timeout_s": *timeout,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var w io.Writer = os.Stdout
	if path != "-" {
		file, err := os.Create(path)
		if err != nil {
			return err
		}
		defer file.Close()
		w = file
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return err
	}
	info := map[string]any{
		"file": path, "bytes": n, "driver": resp.Header.Get("X-Wrapi-Driver"),
		"mime": resp.Header.Get("Content-Type"), "transcode_error": resp.Header.Get("X-Wrapi-Transcode-Error"),
	}
	if x.json {
		return printJSON(info)
	}
	if path != "-" {
		fmt.Fprintf(os.Stderr, "%s: %d bytes of %s from %s\n", path, n, info["mime"], info["driver"])
	}
	if e := resp.Header.Get("X-Wrapi-Transcode-Error"); e != "" {
		fmt.Fprintf(os.Stderr, "wrapi: not converted to %s: %s\n", f, e)
	}
	return nil
}

// ttsFormats are the audio formats `wrapi tts` asks for, with the file
// extension of each.
var ttsFormats = map[string]string{
	"mp3": "mp3", "opus": "ogg", "aac": "aac", "flac": "flac", "wav": "wav", "pcm": "pcm", "native": "audio",
}
