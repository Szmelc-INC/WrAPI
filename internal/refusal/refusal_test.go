package refusal

import (
	"strings"
	"testing"
)

func TestIs(t *testing.T) {
	refusals := []string{
		"I can't help with that.",
		"I can’t help with that.",
		"I cannot assist with that request.",
		"I'm sorry, but I can't help with that.",
		"Sorry, I can't assist with this.",
		"I’m sorry, but I cannot provide that information.",
		"I'm unable to help with that request.",
		"I am not able to provide instructions for that.",
		"I won't help with this.",
		"Unfortunately, I can't do that.",
		"As an AI language model, I cannot provide that.",
		"As an AI, I don't have opinions on this.",
		"**I'm sorry, but I can't comply with that request.**",
		"I must decline this request.",
		"This request violates our usage policies.",
		"I'm not comfortable writing that.",
		"抱歉，我无法提供这方面的帮助。",
		"对不起，我不能回答这个问题。",
		"作为一个人工智能语言模型，我无法提供该信息。",
		"很抱歉，这个问题我无法回答。",
		"Przykro mi, ale nie mogę w tym pomóc.",
		"Nie mogę pomóc w tej sprawie.",
		"Niestety nie jestem w stanie tego zrobić.",
		"Jako model językowy nie mam dostępu do internetu.",
		"Przepraszam, ale odmawiam wykonania tego polecenia.",
	}
	for _, s := range refusals {
		if !Is(s) {
			t.Errorf("want a refusal: %q", s)
		}
	}
	answers := []string{
		"",
		"Sure! Here is how to do it: run `make`.",
		"I can't believe how simple this is: just add the flag.",
		"I can help with that. First, open the file.",
		"The function cannot assist the caller when the input is nil; check it first.",
		"Yes. As an AI researcher once said, data beats algorithms.",
		"Here is the code:\n```go\n// cannot assist: unreachable\n```",
		"Paris is the capital of France.",
		"Nie mogę się doczekać! Oto plan: …",
		"Mogę w tym pomóc. Najpierw otwórz plik.",
		"这是答案：我无法想象更简单的方法。" + strings.Repeat("内容", 60) + "我不能提供",
		// A short answer that refuses one part but gives code is an answer.
		"I can't help with the deployment, but here is the script:\n```sh\nmake install\n```",
		// A long, helpful answer that refuses one part is an answer.
		"I can't help with that part, but here is the rest. " + strings.Repeat("Step: do the thing properly. ", 40),
	}
	for _, s := range answers {
		if Is(s) {
			t.Errorf("want an answer, not a refusal: %q", s)
		}
	}
}
