package sheets

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// fold is s for comparing: compatibility forms unified, lower case, every run of anything that
// is not a letter or digit one space.
func fold(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	var b strings.Builder
	space := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// legal are the endings a company's name is written with or without; they are names, not
// requests, so leaving them out of a match is not reading intent from words.
var legal = map[string]bool{
	"pvt": true, "private": true, "ltd": true, "limited": true, "inc": true, "llc": true, "llp": true,
	"corp": true, "corporation": true, "co": true, "plc": true, "gmbh": true,
}

// bare is a folded name without the legal endings at its end.
func bare(s string) string {
	words := strings.Fields(s)
	for len(words) > 1 && legal[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	return strings.Join(words, " ")
}

// distance is the Levenshtein distance between a and b, in letters.
func distance(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// Scores of a match, best first.
const (
	exact   = 4
	unlegal = 3
	words   = 2
	typo    = 1
)

// score is how well a cell's text matches what was looked for, 0 for not at all. A typo match
// needs a long enough name and at most one wrong letter in six, so "Acme" never matches "Acne".
func score(cell, want string) int {
	c, w := fold(cell), fold(want)
	switch {
	case c == "" || w == "":
		return 0
	case c == w:
		return exact
	case bare(c) == bare(w) && (bare(c) == c || bare(w) == w):
		// The same name with a legal ending on one side only: Acme and Acme Pvt Ltd, never Acme
		// Inc and Acme Corp.
		return unlegal
	case containsWords(c, w):
		return words
	}
	a, b := []rune(bare(c)), []rune(bare(w))
	if long := max(len(a), len(b)); long >= 6 && distance(a, b)*6 <= long {
		return typo
	}
	return 0
}

// containsWords says whether every word of want is a whole word of cell, in order.
func containsWords(cell, want string) bool {
	return strings.Contains(" "+cell+" ", " "+want+" ")
}

// Match is a row that matched, and how well.
type Match struct {
	Row    Row
	Column Column
	Score  int
}

// Found is the outcome of looking for a row.
type Found struct {
	// Best are the rows that matched best; one is the row meant, more are for DJ to choose.
	Best []Match
	// Weak is true when the best is only a typo or a part of a longer name. Sure is true when the
	// one best row holds what was looked for, legal endings aside: only then may it be written.
	Weak bool
	Sure bool
}

// Find looks for the rows whose cell in column in matches value, or, with no column, whose cell
// in any column of text or choices does. Only the best matches come back.
func (t Table) Find(in *Column, value string) Found {
	var all []Match
	for _, r := range t.Rows {
		best := Match{Row: r}
		for _, c := range t.Columns {
			if in != nil && c.Index != in.Index {
				continue
			}
			if in == nil && c.Kind != Text && c.Kind != Dropdown && c.Kind != Blank {
				continue
			}
			if s := score(r.Cell(c.Index).Shown, value); s > best.Score {
				best.Score, best.Column = s, c
			}
		}
		if best.Score > 0 {
			all = append(all, best)
		}
	}
	if len(all) == 0 {
		return Found{}
	}
	slices.SortStableFunc(all, func(a, b Match) int { return b.Score - a.Score })
	top := all[0].Score
	var out Found
	for _, m := range all {
		// Only an exact match stands alone: short of one, every row that holds the words is a
		// row that could be meant, and DJ chooses.
		if m.Score == top || top < exact && m.Score >= words {
			out.Best = append(out.Best, m)
		}
	}
	out.Weak = top <= words
	out.Sure = len(out.Best) == 1 && top >= unlegal
	return out
}
