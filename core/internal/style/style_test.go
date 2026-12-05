package style

import (
	"strings"
	"testing"
)

func repeat(n int, messages ...string) []string {
	var out []string
	for len(out) < n {
		out = append(out, messages...)
	}
	return out[:n]
}

func TestMeasureReadsHowTheyType(t *testing.T) {
	p := Measure(repeat(100,
		"haan kal aata hu",
		"Ok bhai",
		"kya scene hai aaj 🥺",
		"Nhi yaar. Kal pakka",
	), []string{"kal backend interview hai, kaise prepare karu?"})
	if p.Messages != 100 || p.Lowercase != 0.5 || p.Emoji != 0.25 || p.Words != 4 {
		t.Fatalf("got %+v", p)
	}
	if p.NoEndMark != 0.75 || p.FullStop != 0 {
		t.Fatalf("end marks: none %v, full stop %v", p.NoEndMark, p.FullStop)
	}
	if p.CapitalStarts != 0.6 {
		t.Fatalf("capital starts %v, want 3 of 5", p.CapitalStarts)
	}
	if len(p.TopEmoji) != 1 || p.TopEmoji[0] != "🥺" || p.Marks['—'] != 0 || p.Bold != 0 {
		t.Fatalf("got %+v", p)
	}
}

func TestNoteGivesTheNumbersAndMaskedSamples(t *testing.T) {
	p := Measure(repeat(60, "haan kal aata hu"), []string{"call 9876543210 kal", "kaise ho"})
	note := p.Note(true, func(s string) string { return strings.ReplaceAll(s, "9876543210", "[PHONE_1]") })
	for _, want := range []string{"last 60 messages", "100% have no capital letter", "«call [PHONE_1] kal»", "«kaise ho»", "Text back in their style"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note %q lacks %q", note, want)
		}
	}
	if strings.Contains(p.Note(false, nil), "«") {
		t.Fatal("samples were sent without being asked for")
	}
	if Measure(repeat(10, "hi"), nil).Note(true, nil) != "" {
		t.Fatal("a profile of ten messages should say nothing")
	}
}

func TestTidyTakesOutOnlyWhatTheyNeverType(t *testing.T) {
	plain := Measure(repeat(80, "haan kal aata hu"), nil)
	got := plain.Tidy("Set a tiny cue—like shoes by the door – and a *5-minute* run, 18:30–19:30, it’s “easy”… https://www.postgresql.org/docs/current/sql‑select.html")
	want := "Set a tiny cue, like shoes by the door, and a 5-minute run, 18:30-19:30, it's \"easy\"... https://www.postgresql.org/docs/current/sql-select.html"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	fancy := Measure(repeat(80, "well — it’s *fine*…"), nil)
	if s := "a — b’s *c*…"; fancy.Tidy(s) != s {
		t.Fatalf("marks they use were changed: %q", fancy.Tidy(s))
	}
	if s := "a — b"; Measure(repeat(10, "hi"), nil).Tidy(s) != s {
		t.Fatal("a profile of ten messages changed an answer")
	}
}
