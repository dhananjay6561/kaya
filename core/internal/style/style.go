// Package style learns how the owner types from their own messages, so Kaya can text back the
// same way: case, punctuation, emoji and length are measured, a few of their questions to Kaya are
// kept as samples, and marks the owner never types are taken out of Kaya's answers in code.
package style

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// minMessages is how many messages a profile needs before it says anything or changes an answer.
const minMessages = 50

// Profile is how the owner types, measured from their recent messages.
type Profile struct {
	// Messages is how many messages were measured.
	Messages int
	// Cased is how many messages have letters that have a case at all (Latin, not Devanagari), and
	// Lowercase the share of those with no capital letter.
	Cased     int
	Lowercase float64
	// CapitalStarts is the share of sentence starts written with a capital letter.
	CapitalStarts float64
	// NoEndMark and FullStop are the shares of messages ending in no punctuation, and in a full stop.
	NoEndMark, FullStop float64
	// Emoji is the share of messages with an emoji, and TopEmoji the ones they use most.
	Emoji    float64
	TopEmoji []string
	// Words is the median number of words in a message.
	Words int
	// Marks counts, over all messages, each typographic mark models write and phones rarely do.
	Marks map[rune]int
	// Bold counts the messages with *bold* in them.
	Bold int
	// Samples are a few short questions they asked Kaya, as they typed them.
	Samples []string
}

// marks are the typographic marks a model writes and their plain forms; one the owner never types
// is replaced in Kaya's answers.
var marks = map[rune]string{
	'—': ", ", '–': ", ", '‑': "-", '‐': "-", '…': "...", '‘': "'", '’': "'", '“': `"`, '”': `"`,
}

var (
	emojiRe    = regexp.MustCompile(`[\x{1F300}-\x{1F3FA}\x{1F400}-\x{1FAFF}\x{2600}-\x{27BF}\x{2B00}-\x{2BFF}]|[\x{1F1E6}-\x{1F1FF}]{2}`)
	sentenceRe = regexp.MustCompile(`(?:^|[.!?]\s+|\n)\s*(\pL)`)
	// codeRe finds code, which is never touched, and linkRe links, of which only a non-breaking
	// hyphen is mended.
	codeRe = regexp.MustCompile("```[\\s\\S]*?```|`[^`\n]*`")
	linkRe = regexp.MustCompile(`https?://\S+`)
	// boldRe is bold as WhatsApp reads it: a star after a space or punctuation and before a
	// non-space, then one after a non-space and before a space or punctuation.
	boldRe = regexp.MustCompile(`(^|[\s(\["'])\*([^\s*](?:[^*\n]*[^\s*])?)\*($|[\s.,!?;:)\]"'])`)
	// The dashes, in the order they are mended: one that starts a line becomes a bullet, one
	// between two non-spaces with no space around it a hyphen when it is an en dash or between
	// digits, one after punctuation or at the end of a line goes, and any other a comma.
	bulletDash  = regexp.MustCompile(`(?m)^([ \t]*)[—–][ \t]+`)
	digitDash   = regexp.MustCompile(`(\d)[ \t]*[—–][ \t]*(\d)`)
	joinDash    = regexp.MustCompile(`(\S)–(\S)`)
	afterMark   = regexp.MustCompile(`([,;:.!?])[ \t]*[—–][ \t]*`)
	endDash     = regexp.MustCompile(`(?m)[ \t]*[—–][ \t]*$`)
	anyDash     = regexp.MustCompile(`[ \t]*[—–][ \t]*`)
	sampleQuote = strings.NewReplacer("«", `"`, "»", `"`, "\n", " ")
)

// Measure works out a profile from the owner's messages; samples are kept as they are.
func Measure(messages, samples []string) Profile {
	p := Profile{Marks: map[rune]int{}, Samples: samples}
	var words []int
	var cased, lower, starts, capital, ended, none, stop, withEmoji int
	used := map[string]int{}
	for _, m := range messages {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		p.Messages++
		words = append(words, len(strings.Fields(m)))
		if strings.ContainsFunc(m, func(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) }) {
			cased++
			if !strings.ContainsFunc(m, unicode.IsUpper) {
				lower++
			}
		}
		for _, s := range sentenceRe.FindAllStringSubmatch(m, -1) {
			r, _ := utf8.DecodeRuneInString(s[1])
			if unicode.IsUpper(r) || unicode.IsLower(r) {
				starts++
				if unicode.IsUpper(r) {
					capital++
				}
			}
		}
		last, _ := utf8.DecodeLastRuneInString(m)
		ended++
		switch {
		case last == '.':
			stop++
		case !unicode.IsPunct(last):
			none++
		}
		if found := emojiRe.FindAllString(m, -1); len(found) > 0 {
			withEmoji++
			for _, e := range found {
				used[e]++
			}
		}
		for _, r := range m {
			if _, ok := marks[r]; ok {
				p.Marks[r]++
			}
		}
		if boldRe.MatchString(m) {
			p.Bold++
		}
	}
	if p.Messages == 0 {
		return p
	}
	share := func(n, of int) float64 {
		if of == 0 {
			return 0
		}
		return float64(n) / float64(of)
	}
	p.Cased = cased
	p.Lowercase = share(lower, cased)
	p.CapitalStarts = share(capital, starts)
	p.NoEndMark, p.FullStop = share(none, ended), share(stop, ended)
	p.Emoji = share(withEmoji, p.Messages)
	sort.Ints(words)
	p.Words = words[len(words)/2]
	for e := range used {
		p.TopEmoji = append(p.TopEmoji, e)
	}
	slices.SortFunc(p.TopEmoji, func(a, b string) int {
		if used[a] != used[b] {
			return used[b] - used[a]
		}
		return strings.Compare(a, b)
	})
	p.TopEmoji = p.TopEmoji[:min(3, len(p.TopEmoji))]
	return p
}

// Note tells the model how the owner types, in numbers, with their samples when withSamples; mask
// hides private details in a sample before it leaves. A profile of too few messages says nothing.
func (p Profile) Note(withSamples bool, mask func(string) string) string {
	if p.Messages < minMessages {
		return ""
	}
	pct := func(f float64) string { return fmt.Sprintf("%.0f%%", 100*f) }
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nHow they type, measured from their last %d messages:", p.Messages)
	if p.Cased*2 >= p.Messages {
		fmt.Fprintf(&b, " %s have no capital letter at all and %s of their sentences start with one;", pct(p.Lowercase), pct(p.CapitalStarts))
	}
	fmt.Fprintf(&b, " %s end with no punctuation and %s with a full stop; about %d words each; emoji in %s",
		pct(p.NoEndMark), pct(p.FullStop), p.Words, pct(p.Emoji))
	if len(p.TopEmoji) > 0 {
		b.WriteString(" (" + strings.Join(p.TopEmoji, " ") + ")")
	}
	b.WriteString(".")
	if withSamples && len(p.Samples) > 0 {
		b.WriteString(" A few they sent you:")
		for _, s := range p.Samples {
			if mask != nil {
				s = mask(s)
			}
			b.WriteString(" «" + sampleQuote.Replace(s) + "»")
		}
	}
	b.WriteString(" Text back in their style: their use of capitals, punctuation and emoji, and their spelling and short forms. What the answer needs still decides its length and whether it is a list.")
	return b.String()
}

// Tidy takes out of an answer the marks the owner (almost) never types, in under 1% of their
// messages, putting plain ones in their place: dashes by the rules above, curly quotes
// straight, an ellipsis as three dots, *bold* plain. Code is left alone, and in links only a
// non-breaking hyphen, never part of a real address, is mended. A profile of too few messages
// changes nothing.
func (p Profile) Tidy(answer string) string {
	if p.Messages < minMessages {
		return answer
	}
	return outside(codeRe, answer, func(text string) string {
		return outside(linkRe, text, p.tidy, func(link string) string {
			if p.rare('‑') {
				return strings.ReplaceAll(link, "‑", "-")
			}
			return link
		})
	}, func(code string) string { return code })
}

// rare says whether the owner types mark in under 1% of their messages.
func (p Profile) rare(mark rune) bool { return p.Marks[mark]*100 < p.Messages }

func (p Profile) tidy(text string) string {
	if p.rare('—') && p.rare('–') {
		text = bulletDash.ReplaceAllString(text, "$1- ")
		text = digitDash.ReplaceAllString(text, "$1-$2")
		text = joinDash.ReplaceAllString(text, "$1-$2")
		text = afterMark.ReplaceAllString(text, "$1 ")
		text = endDash.ReplaceAllString(text, "")
		text = anyDash.ReplaceAllString(text, ", ")
	}
	text = strings.Map(func(r rune) rune {
		if plain, ok := marks[r]; ok && p.rare(r) && utf8.RuneCountInString(plain) == 1 {
			return []rune(plain)[0]
		}
		return r
	}, text)
	if p.rare('…') {
		text = strings.ReplaceAll(text, "…", "...")
	}
	if p.Bold*100 < p.Messages {
		for prev := ""; prev != text; {
			prev, text = text, boldRe.ReplaceAllString(text, "$1$2$3")
		}
	}
	return text
}

// outside runs in on the parts of s re matches and out on the rest, and joins them back up.
func outside(re *regexp.Regexp, s string, out, in func(string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringIndex(s, -1) {
		b.WriteString(out(s[last:m[0]]))
		b.WriteString(in(s[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(out(s[last:]))
	return b.String()
}
