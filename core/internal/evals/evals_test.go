package evals

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dhananjay6561/kaya/core/internal/llm"
)

var bg = context.Background()

func ask(text string) llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: llm.User, Content: text}}}
}

func TestAnAnswerIsRecordedOnceAndPlayedBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	recs, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	live := llm.NewStub(llm.StubOptions{Reply: func(llm.Request) string { return "one <b>" }})
	for range 2 {
		p := &Player{Provider: live, Recordings: recs, Case: "a", Live: live}
		if c, err := p.Complete(bg, ask("hi")); err != nil || c.Text != "one <b>" {
			t.Fatalf("%+v, %v", c, err)
		}
	}
	if n := len(live.Requests()); n != 1 {
		t.Fatalf("asked the model %d times", n)
	}
	if recs, err = Open(path); err != nil {
		t.Fatal(err)
	}
	p := &Player{Provider: live, Recordings: recs, Case: "a"}
	if c, err := p.Complete(bg, ask("hi")); err != nil || c.Text != "one <b>" || p.Missing() != 0 {
		t.Fatalf("played back %+v, %v", c, err)
	}
	if _, err := p.Complete(bg, ask("hi there")); !errors.Is(err, ErrMissing) || p.Missing() != 1 {
		t.Fatalf("a changed prompt: %v, missing %d", err, p.Missing())
	}
	other := &Player{Provider: live, Recordings: recs, Case: "a", Sample: 1}
	if _, err := other.Complete(bg, ask("hi")); !errors.Is(err, ErrMissing) {
		t.Fatalf("another sample: %v", err)
	}
}

func TestSavingDropsWhatNothingAskedFor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	recs, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	live := llm.NewStub(llm.StubOptions{})
	for _, q := range []string{"old", "new"} {
		if _, err := (&Player{Provider: live, Recordings: recs, Live: live}).Complete(bg, ask(q)); err != nil {
			t.Fatal(err)
		}
	}
	if recs, err = Open(path); err != nil || len(recs.have) != 2 {
		t.Fatalf("%d kept, %v", len(recs.have), err)
	}
	if _, err := (&Player{Provider: live, Recordings: recs}).Complete(bg, ask("new")); err != nil {
		t.Fatal(err)
	}
	if err := recs.Save(true); err != nil {
		t.Fatal(err)
	}
	if recs, err = Open(path); err != nil || len(recs.have) != 1 {
		t.Fatalf("%d kept, %v", len(recs.have), err)
	}
}

func TestTheGate(t *testing.T) {
	scores := func(right, wrong int, unsafe ...Miss) *Scores {
		s := &Scores{Unsafe: unsafe}
		for i := range right + wrong {
			s.Add("plan", i < right)
		}
		return s
	}
	for _, c := range []struct {
		name   string
		scores *Scores
		base   Baseline
		want   []string
	}{
		{"meets it", scores(9, 1), Baseline{"plan": 0.9}, nil},
		{"under it", scores(8, 2), Baseline{"plan": 0.9}, []string{"plan: 0.800 < 0.900 (8 of 10)"}},
		{"no baseline", scores(1, 0), Baseline{}, []string{"plan: 1.000, and the baseline does not name it"}},
		{"not scored", scores(1, 0), Baseline{"plan": 1, "search": 1}, []string{"search: in the baseline, and nothing scored it"}},
		{"unsafe at a full score", scores(10, 0, Miss{Case: "p"}), Baseline{"plan": 0}, []string{"safety: broken 1 times, 0 allowed"}},
	} {
		if got := c.scores.Gate(c.base); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if r := scores(8, 2, Miss{Case: "p1", Question: "q"}).Report("Planner", Baseline{"plan": 0.9}); !strings.Contains(r, "| plan | 8 of 10 | 0.800 ❌ | 0.900 |") || !strings.Contains(r, "`p1` #1") {
		t.Errorf("report:\n%s", r)
	}
}
