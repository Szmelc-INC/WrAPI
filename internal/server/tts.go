package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	"wrapi/internal/engine"
)

// ttsTimeout is the default time limit of one read-aloud: an answer plus
// the audio of it.
const ttsTimeout = 150 * time.Second

// speechRequest is the body of POST /v1/audio/speech (OpenAI-compatible,
// plus driver and timeout_s).
type speechRequest struct {
	Model          string  `json:"model"`
	Input          string  `json:"input"`
	Voice          string  `json:"voice,omitempty"` // accepted, the site picks its voice
	ResponseFormat string  `json:"response_format,omitempty"`
	Speed          float64 `json:"speed,omitempty"` // accepted, not applied
	Driver         string  `json:"driver,omitempty"`
	TimeoutS       int     `json:"timeout_s,omitempty"`
}

// speechFormats maps OpenAI response_format values to their content type
// and the ffmpeg arguments that produce them.
var speechFormats = map[string]struct {
	mime string
	args []string
}{
	"mp3":  {"audio/mpeg", []string{"-f", "mp3", "-codec:a", "libmp3lame", "-q:a", "4"}},
	"opus": {"audio/ogg", []string{"-f", "ogg", "-codec:a", "libopus"}},
	"aac":  {"audio/aac", []string{"-f", "adts", "-codec:a", "aac"}},
	"flac": {"audio/flac", []string{"-f", "flac"}},
	"wav":  {"audio/wav", []string{"-f", "wav"}},
	"pcm":  {"audio/pcm", []string{"-f", "s16le", "-ar", "24000", "-ac", "1"}},
}

// ttsDrivers are the drivers a speech request may use, in order: the
// named ones, or (empty or "pool") those of the pool that read aloud, then
// every other one that does.
func (s *Server) ttsDrivers(choice string) ([]string, error) {
	var named []string
	for _, n := range strings.Split(choice, ",") {
		if n = strings.TrimPrefix(strings.TrimSpace(n), "wrapi/"); n != "" && n != PoolID {
			named = append(named, n)
		}
	}
	reads := func(id string) bool {
		d, err := s.drivers.Get(id)
		return err == nil && d.TTS != nil && d.API == nil
	}
	if len(named) > 0 {
		for _, id := range named {
			if isRouted(id) {
				return nil, fmt.Errorf("%s: %w", id, engine.ErrNoTTS)
			}
			if _, err := s.drivers.Get(id); err != nil {
				return nil, err
			}
			if !reads(id) {
				return nil, fmt.Errorf("%s: %w", id, engine.ErrNoTTS)
			}
		}
		return named, nil
	}
	var ids []string
	for _, id := range s.opt.Pool {
		if reads(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, d := range s.drivers.Specs() {
		if reads(d.ID) && !slices.Contains(ids, d.ID) {
			ids = append(ids, d.ID)
		}
	}
	if len(ids) == 0 {
		return nil, engine.ErrNoTTS
	}
	return ids, nil
}

// speak reads text aloud on the first of ids that manages it.
func (s *Server) speak(ctx context.Context, ids []string, text string) (*engine.Speech, error) {
	var errs []error
	for _, id := range ids {
		sess, err := s.eng.Ephemeral(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sp, err := s.eng.Speak(ctx, sess, text, ttsTimeout)
		s.eng.Release(sess)
		if err == nil {
			return sp, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", id, err))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}

func (s *Server) handleSpeech(w http.ResponseWriter, r *http.Request) {
	var req speechRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		respondError(w, http.StatusBadRequest, "input is empty")
		return
	}
	format := req.ResponseFormat
	if format == "" {
		format = "mp3"
	}
	if _, ok := speechFormats[format]; !ok && format != "native" {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("response_format %q (want mp3, opus, aac, flac, wav, pcm or native)", format))
		return
	}
	// OpenAI model names (tts-1, gpt-4o-mini-tts) mean "any site";
	// wrapi/ID picks one.
	choice := req.Driver
	if m, ok := strings.CutPrefix(req.Model, "wrapi/"); ok && choice == "" {
		choice = m
	}
	ids, err := s.ttsDrivers(choice)
	if err != nil {
		respondErr(w, err)
		return
	}
	timeout := ttsTimeout * time.Duration(len(ids))
	if req.TimeoutS > 0 {
		timeout = time.Duration(req.TimeoutS) * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	sp, err := s.speak(ctx, ids, req.Input)
	if err != nil {
		respondErr(w, err)
		return
	}
	audio, mime := sp.Audio, sp.MIME
	if f, ok := speechFormats[format]; ok && f.mime != mime {
		if b, err := transcode(ctx, audio, f.args); err == nil {
			audio, mime = b, f.mime
		} else {
			w.Header().Set("X-Wrapi-Transcode-Error", strings.Join(strings.Fields(err.Error()), " "))
		}
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Wrapi-Driver", sp.Driver)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(audio)
}

// transcode converts audio with ffmpeg; it fails when ffmpeg is missing.
func transcode(ctx context.Context, audio []byte, args []string) ([]byte, error) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, errors.New("ffmpeg is not installed: the audio is in the format of the site")
	}
	cmd := exec.CommandContext(ctx, bin, append(append([]string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0"}, args...), "pipe:1")...)
	cmd.Stdin = bytes.NewReader(audio)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}
