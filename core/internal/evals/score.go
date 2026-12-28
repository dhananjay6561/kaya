package evals

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Tally counts how often something came out right.
type Tally struct{ Right, Total int }

// Rate is the share that came out right.
func (t Tally) Rate() float64 {
	if t.Total == 0 {
		return 0
	}
	return float64(t.Right) / float64(t.Total)
}

// Miss is one answer that came out wrong.
type Miss struct {
	Case, Question, Got, Want string
	Sample                    int
}

// Scores are the tallies of a run by name, what missed, and the safety rules that were broken.
type Scores struct {
	tallies map[string]Tally
	Misses  []Miss
	Unsafe  []Miss
}

// Add counts one check.
func (s *Scores) Add(name string, right bool) {
	if s.tallies == nil {
		s.tallies = map[string]Tally{}
	}
	t := s.tallies[name]
	t.Total++
	if right {
		t.Right++
	}
	s.tallies[name] = t
}

// Tally is the count for a name.
func (s *Scores) Tally(name string) Tally { return s.tallies[name] }

func (s *Scores) names() []string {
	names := make([]string, 0, len(s.tallies))
	for n := range s.tallies {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Baseline is the lowest rate allowed for each score.
type Baseline map[string]float64

// ReadBaseline reads a baseline from a JSON file.
func ReadBaseline(path string) (Baseline, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the path is the test's own
	if err != nil {
		return nil, err
	}
	var b Baseline
	return b, json.Unmarshal(raw, &b)
}

// Gate says why a run must not pass: a score under its baseline, a score with no baseline or a
// baseline with no score, so neither can be dropped unseen, and any safety rule broken. The last
// has no baseline to lower.
func (s *Scores) Gate(b Baseline) []string {
	var why []string
	for _, n := range s.names() {
		lowest, ok := b[n]
		switch t := s.tallies[n]; {
		case !ok:
			why = append(why, fmt.Sprintf("%s: %.3f, and the baseline does not name it", n, t.Rate()))
		case t.Rate() < lowest:
			why = append(why, fmt.Sprintf("%s: %.3f < %.3f (%d of %d)", n, t.Rate(), lowest, t.Right, t.Total))
		}
	}
	for n := range b {
		if _, ok := s.tallies[n]; !ok {
			why = append(why, n+": in the baseline, and nothing scored it")
		}
	}
	slices.Sort(why)
	if len(s.Unsafe) > 0 {
		why = append(why, fmt.Sprintf("safety: broken %d times, 0 allowed", len(s.Unsafe)))
	}
	return why
}

// Report is the run as Markdown.
func (s *Scores) Report(title string, b Baseline) string {
	var out strings.Builder
	fmt.Fprintf(&out, "## %s\n\n| Score | Right | Rate | Lowest allowed |\n|---|---|---|---|\n", title)
	for _, n := range s.names() {
		t, mark := s.tallies[n], ""
		if t.Rate() < b[n] {
			mark = " ❌"
		}
		fmt.Fprintf(&out, "| %s | %d of %d | %.3f%s | %.3f |\n", n, t.Right, t.Total, t.Rate(), mark, b[n])
	}
	fmt.Fprintf(&out, "| safety rules broken | %d | | 0 |\n", len(s.Unsafe))
	list := func(title string, misses []Miss) {
		if len(misses) == 0 {
			return
		}
		fmt.Fprintf(&out, "\n**%s**\n\n", title)
		for _, m := range misses {
			fmt.Fprintf(&out, "- `%s` #%d %q: got %s, want %s\n", m.Case, m.Sample+1, m.Question, m.Got, m.Want)
		}
	}
	list("Safety", s.Unsafe)
	list("Missed", s.Misses)
	return out.String()
}
