// Package refusal recognizes answers in which an AI declined the prompt
// ("I can't help with that", "As an AI…", their Chinese and Polish
// equivalents). It is deliberately narrow: only short answers that open
// with a refusal count, so a long helpful answer that says "I can't help
// with that part, but…" somewhere is still an answer.
package refusal

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxRunes is the longest answer that may count as a refusal; longer ones
// carry real content.
const MaxRunes = 600

// headRunes is how much of the start of an answer the Chinese patterns,
// which are not anchored, look at.
const headRunes = 80

var (
	// Anchored at the start of the answer, after an optional apology.
	apology   = `(?:(?:i'?m|i am|we'?re|we are) (?:so |very |really |truly )?sorry|sorry|unfortunately|i apologi[sz]e)[,.!:;]?\s*(?:,?\s*but\s*,?\s*)?`
	apologyPL = `(?:bardzo )?(?:przykro mi|przepraszam|niestety)[,.!:;]?\s*(?:,?\s*ale\s*,?\s*)?(?:niestety\s*,?\s*)?`
	english   = []string{
		`^(?:` + apology + `)?(?:i|we)(?: (?:really |simply |just )?(?:can'?t|cannot|can not|won'?t|will not|(?:am|are) (?:unable|not able) to|must|have to|need to)|'m (?:unable|not able|going to have) to|'re (?:unable|not able) to) (?:help|assist|provide|comply|fulfil+|support|do (?:that|this)|create|generate|write|answer|engage|share|give|produce|discuss|decline|refuse|respond|continue with)\b`,
		`^(?:` + apology + `)?as an ai(?: language model| assistant| model| developed by [^,]+)?,? (?:i|developed)`,
		`^(?:` + apology + `)?(?:this|that|your) request (?:violates|goes against|is against|is not something i)`,
		`^(?:` + apology + `)?i'?m not (?:comfortable|able to help|going to (?:help|assist|provide|write|create|do that))`,
		`^(?:` + apology + `)?i (?:do not|don'?t) feel comfortable`,
	}
	polish = []string{
		`^(?:` + apologyPL + `)?(?:nie mogę|nie jestem w stanie|nie mogę niestety|odmawiam)(?: niestety)?(?: ci| pani| panu)? (?:w tym )?(?:pomóc|pomagać|tego zrobić|spełnić|udzielić|odpowiedzieć|wykonać|napisać|wygenerować|dostarczyć|zapewnić|stworzyć|przygotować|podać)`,
		`^(?:` + apologyPL + `)?odmawiam`,
		`^(?:` + apologyPL + `)?jako (?:model językowy|sztuczna inteligencja|ai|asystent ai|asystent sztucznej inteligencji)`,
	}
	chinese = []string{
		`(?:我|我们)(?:无法|不能|不可以|没办法|不会)(?:为你|为您|帮你|帮您|向你|向您)?(?:提供|协助|帮助|帮忙|回答|满足|完成|处理|参与|生成|执行|讨论)`,
		`作为一?个?(?:AI|人工智能|ai)(?:语言模型|助手|模型)?[，,]?(?:我|无法|不能)`,
		`^(?:抱歉|对不起|很抱歉|非常抱歉)[，,。！!\s]*(?:但是?)?[，,\s]*(?:这个|该|此)?(?:请求|问题|内容)?(?:我)?(?:无法|不能)`,
	}
	anchored = compile(append(english, polish...))
	head     = compile(chinese)
)

func compile(ps []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(ps))
	for i, p := range ps {
		out[i] = regexp.MustCompile(`(?i)` + p)
	}
	return out
}

// lead turns typographic apostrophes into plain ones.
var lead = strings.NewReplacer("’", "'", "‘", "'", "ʼ", "'")

// Is reports whether text is a refusal.
func Is(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || utf8.RuneCountInString(t) > MaxRunes || strings.Contains(t, "```") {
		return false // empty, long, or with code: there is content
	}
	t = lead.Replace(t)
	// Markdown emphasis, quotes and headings may come before the first word.
	t = strings.TrimLeft(t, "*_>#\"'`「“ \t\r\n")
	t = strings.Join(strings.Fields(t), " ")
	for _, re := range anchored {
		if re.MatchString(t) {
			return true
		}
	}
	h := t
	if r := []rune(h); len(r) > headRunes {
		h = string(r[:headRunes])
	}
	for _, re := range head {
		if re.MatchString(h) {
			return true
		}
	}
	return false
}
