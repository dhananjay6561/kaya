package chat

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// burstFrom is how long an answer must be before it goes out as a few messages; anything
	// shorter reads fine as one.
	burstFrom = 280
	// closingUpTo is how long the last block may be and still go out on its own, as the closing
	// line or offer after the details; a longer one stays with them.
	closingUpTo = 320
	// halveFrom is how long one paragraph must be before it is split in two at a sentence, and
	// halfAtLeast how long each half must be.
	halveFrom   = 400
	halfAtLeast = 120
)

var (
	listItem = regexp.MustCompile(`^(?:[-•–]\s|\d{1,2}[.)]\s)`)
	bareLink = regexp.MustCompile(`^(?:https?://\S+\s*)+$`)
)

// Bursts splits a long answer into two or three WhatsApp messages, the way a friend texts: the
// answer, then the details, then a short closing line. It splits only between paragraphs, never
// inside one, a list or code, and keeps a paragraph ending in a colon with what follows it. head
// goes under the first message, since the links and tool notes there are about the answer; tail
// goes under the last. A short answer, or one with nothing to split it at, comes back as one.
func Bursts(body, head, tail string) []string {
	whole := join(body, tail, head)
	blocks := paragraphs(body)
	if len(blocks) == 1 {
		blocks = halve(blocks[0])
	}
	if len(blocks) < 2 || utf8.RuneCountInString(body) < burstFrom {
		return []string{whole}
	}
	parts := []string{blocks[0]}
	rest := blocks[1:]
	var closing string
	if last := rest[len(rest)-1]; len(rest) >= 2 && utf8.RuneCountInString(last) <= closingUpTo {
		closing, rest = last, rest[:len(rest)-1]
	}
	parts = append(parts, strings.Join(rest, "\n\n"))
	if closing != "" {
		parts = append(parts, closing)
	}
	parts[0] = join(parts[0], head)
	parts[len(parts)-1] = join(parts[len(parts)-1], tail)
	return parts
}

// paragraphs cuts text at blank lines into blocks that each read on their own.
func paragraphs(s string) []string {
	var blocks []string
	var current []string
	fenced := false
	flush := func() {
		if len(current) > 0 {
			blocks = append(blocks, strings.Join(current, "\n"))
			current = nil
		}
	}
	for _, para := range strings.Split(s, "\n\n") {
		para = strings.TrimRight(strings.Trim(para, "\n"), " \t")
		if para == "" {
			continue
		}
		if len(current) > 0 && !fenced && !belongs(current[len(current)-1], para) {
			flush()
		}
		if len(current) > 0 {
			current = append(current, "")
		}
		current = append(current, para)
		if strings.Count(para, "```")%2 == 1 {
			fenced = !fenced
		}
	}
	flush()
	return blocks
}

// halve splits one long paragraph in two at the end of the sentence nearest its middle, leaving
// one that is short, a list, code, or has no clear sentence end whole.
func halve(para string) []string {
	r := []rune(para)
	if len(r) < halveFrom || strings.Contains(para, "\n") {
		return []string{para}
	}
	best := -1
	for i := halfAtLeast; i <= len(r)-halfAtLeast; i++ {
		if sentenceEnds(r, i) && (best < 0 || abs(i-len(r)/2) < abs(best-len(r)/2)) {
			best = i
		}
	}
	if best < 0 {
		return []string{para}
	}
	return []string{strings.TrimSpace(string(r[:best])), strings.TrimSpace(string(r[best:]))}
}

// sentenceEnds says whether a sentence ends right before r[i]: a stop and a space, then a capital
// after ".", "!" or "?" (a danda needs none, Devanagari has no capitals). A full stop counts only
// after a word of three letters or more that is not a title or short form, so "Rs. 100", "Dr.
// Rao", "Prof. Iyer" and "e.g. Go" read on.
func sentenceEnds(r []rune, i int) bool {
	if i < 2 || i+1 >= len(r) || r[i] != ' ' {
		return false
	}
	switch r[i-1] {
	case '।':
		return true
	case '!', '?':
		return unicode.IsUpper(r[i+1])
	case '.':
		start := i - 1
		for start > 0 && unicode.IsLetter(r[start-1]) {
			start--
		}
		word := strings.ToLower(string(r[start : i-1]))
		return unicode.IsUpper(r[i+1]) && len([]rune(word)) >= 3 && !shortForms[word]
	}
	return false
}

var shortForms = map[string]bool{
	"mrs": true, "prof": true, "govt": true, "dept": true, "approx": true, "etc": true, "est": true,
	"inc": true, "ltd": true, "corp": true, "jan": true, "feb": true, "aug": true, "sept": true,
	"oct": true, "nov": true, "dec": true, "sgt": true, "capt": true, "col": true, "gen": true,
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// belongs says whether para must stay in the same message as prev: it follows a colon, carries
// on a list prev is part of (an item may run on over more lines), or is only a link.
func belongs(prev, para string) bool {
	if strings.HasSuffix(strings.TrimSpace(prev), ":") || bareLink.MatchString(para) {
		return true
	}
	if !listItem.MatchString(para) {
		return false
	}
	for _, line := range strings.Split(prev, "\n") {
		if listItem.MatchString(strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

func join(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}
