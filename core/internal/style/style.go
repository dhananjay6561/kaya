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
	// Lowercase is the share of messages with letters but no capital letter at all.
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
	emojiRe    = regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}]`)
	boldRe     = regexp.MustCompile(`\*([^*\n]+)\*`)
	sentenceRe = regexp.MustCompile(`(?:^|[.!?]\s+|\n)\s*(\pL)`)
	rangeRe    = regexp.MustCompile(`(\d)\s*[—–]\s*(\d)`)
	dashRe     = regexp.MustCompile(`\s*[—–]\s*`)
)

// Measure works out a profile from the owner's messages; samples are kept as they are.
func Measure(messages, samples []string) Profile {
	p := Profile{Marks: map[rune]int{}, Samples: samples}
	var words []int
	var lettered, lower, starts, capital, ended, none, stop, withEmoji int
	used := map[string]int{}
	for _, m := range messages {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		p.Messages++
		words = append(words, len(strings.Fields(m)))
		if letters := strings.IndexFunc(m, unicode.IsLetter) >= 0; letters {
			lettered++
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
		case unicode.IsLetter(last) || unicode.IsNumber(last):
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
	p.Lowercase = share(lower, lettered)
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
	fmt.Fprintf(&b, "\n\nHow they type, measured from their last %d messages: %s have no capital letter at all and %s of their sentences start with one; %s end with no punctuation and %s with a full stop; about %d words each; emoji in %s",
		p.Messages, pct(p.Lowercase), pct(p.CapitalStarts), pct(p.NoEndMark), pct(p.FullStop), p.Words, pct(p.Emoji))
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
			b.WriteString(" «" + strings.ReplaceAll(s, "\n", " ") + "»")
		}
	}
	b.WriteString(" Text back in their style: their use of capitals, punctuation and emoji, and their spelling and short forms. What the answer needs still decides its length and whether it is a list.")
	return b.String()
}

// Tidy takes out of an answer the marks the owner never types, putting plain ones in their place:
// dashes become commas (a hyphen between numbers), and *bold* becomes plain text. A profile of too
// few messages changes nothing.
func (p Profile) Tidy(answer string) string {
	if p.Messages < minMessages {
		return answer
	}
	if p.Marks['—'] == 0 && p.Marks['–'] == 0 {
		answer = rangeRe.ReplaceAllString(answer, "$1-$2")
		answer = dashRe.ReplaceAllString(answer, ", ")
	}
	answer = strings.Map(func(r rune) rune {
		if plain, ok := marks[r]; ok && p.Marks[r] == 0 && utf8.RuneCountInString(plain) == 1 {
			return []rune(plain)[0]
		}
		return r
	}, answer)
	if p.Marks['…'] == 0 {
		answer = strings.ReplaceAll(answer, "…", "...")
	}
	if p.Bold == 0 {
		answer = boldRe.ReplaceAllString(answer, "$1")
	}
	return answer
}
