package media

import "time"

const zeroGPU = "zerogpu"

// Providers is every provider, in the order auto tries them: within a kind,
// the ones that share no scarce allowance first. Adding a provider means
// adding it here (and its limits to internal/cloud/providers.json when it is
// a new service); nothing else changes.
func Providers() []Provider {
	const zeroLimits = "anonymous ZeroGPU: 2 GPU min/day and a few runs, shared by all hf-* ZeroGPU Spaces"
	const zeroNote = "a public Space of a third party; $" + hfToken + " raises the limit"
	return []Provider{
		{
			ID: "gemini", Label: "Gemini API speech", Kinds: []Kind{Speech},
			Limits: "free tier on the speech models only", Note: "free-tier text may be used by Google",
			Env:  []string{geminiKey},
			make: geminiTTS("https://generativelanguage.googleapis.com/v1beta"),
		},
		{
			ID: "cloudflare", Label: "Cloudflare Workers AI", Kinds: []Kind{Image, Speech},
			Limits: "10,000 neurons/day over all models", Note: "images: 1024x1024 only, --seed is ignored; speech: English (aura-1)",
			Env:  []string{cfAccount, cfKey},
			make: workersAI("https://api.cloudflare.com/client/v4"),
		},
		{
			ID: "pollinations", Label: "Pollinations", Kinds: []Kind{Image},
			Limits: "no key, 1 image every 45 s per network", Note: "one model (sana), with a watermark",
			make: pollinations("https://image.pollinations.ai", 10*time.Second),
		},
		{
			ID: "hf-edge-tts", Label: "Edge voices (Space innoai/Edge-TTS)", Kinds: []Kind{Speech},
			Limits: "no key, no published quota",
			Note:   "a public Space of a third party; voices like \"pl-PL-MarekNeural - pl-PL (Male)\"",
			make: space{"https://innoai-edge-tts-text-to-speech.hf.space", "tts_interface", func(r Request) []any {
				return []any{r.Prompt, or(r.Voice, "en-US-AriaNeural - en-US (Female)"), 0, 0}
			}}.make,
		},
		{
			ID: "hf-flux", Label: "FLUX.1 schnell (Space)", Kinds: []Kind{Image},
			Limits: zeroLimits, Note: zeroNote, Pool: zeroGPU,
			make: space{"https://black-forest-labs-flux-1-schnell.hf.space", "infer", func(r Request) []any {
				return []any{r.Prompt, r.Seed, false, or(r.Width, 1024), or(r.Height, 1024), 4}
			}}.make,
		},
		{
			ID: "hf-ltx", Label: "LTX-Video distilled (Space)", Kinds: []Kind{Video},
			Limits: zeroLimits, Note: zeroNote, Pool: zeroGPU,
			make: space{"https://lightricks-ltx-video-distilled.hf.space", "text_to_video", func(r Request) []any {
				// The two image and video inputs must be "", null fails.
				return []any{r.Prompt, "worst quality, inconsistent motion, blurry, jittery, distorted", "", "",
					or(r.Height, 512), or(r.Width, 704), "text-to-video", or(r.Seconds, 2), 9, r.Seed, false, 1, false}
			}}.make,
		},
		{
			ID: "hf-qwen-tts", Label: "Qwen3-TTS (Space)", Kinds: []Kind{Speech},
			Limits: zeroLimits, Note: zeroNote + "; voices: Ryan, Aiden, Serena, Vivian, …", Pool: zeroGPU,
			make: space{"https://qwen-qwen3-tts.hf.space", "generate_custom_voice", func(r Request) []any {
				return []any{r.Prompt, "Auto", or(r.Voice, "Ryan"), "", or(r.Model, "0.6B")}
			}}.make,
		},
		{
			ID: "hf-musicgen", Label: "MusicGen (Space aach456/music-gen-ai)", Kinds: []Kind{Music},
			Limits: "no key, no published quota",
			Note:   "a public Space of a third party on a CPU: a short clip takes 2 to 3 minutes; MusicGen's weights are non-commercial",
			make: space{"https://aach456-music-gen-ai.hf.space", "generate_music", func(r Request) []any {
				return []any{r.Prompt, false, false}
			}}.make,
		},
		{
			ID: "horde", Label: "AI Horde", Kinds: []Kind{Image}, Manual: true,
			Limits: "no key, unlimited", Note: "volunteers' GPUs, anonymous jobs wait up to an hour; $AI_HORDE_API_KEY (free) gives priority",
			make: horde("https://aihorde.net/api/v2", 10*time.Second, 10*time.Minute),
		},
	}
}
