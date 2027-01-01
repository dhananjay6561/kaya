package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/ledger"
	"github.com/dhananjay6561/kaya/core/internal/masking"
)

type record struct {
	entries []ledger.Entry
	asked   []ledger.Query
}

func (r *record) Since(context.Context) (time.Time, error) {
	if len(r.entries) == 0 {
		return time.Time{}, nil
	}
	return r.entries[len(r.entries)-1].At, nil
}

func (r *record) Find(_ context.Context, q ledger.Query) ([]ledger.Entry, int, error) {
	r.asked = append(r.asked, q)
	var out []ledger.Entry
	for _, e := range r.entries {
		if len(q.Words) == 0 || slices.ContainsFunc(parts(e.What), func(w string) bool { return strings.EqualFold(w, q.Words[0]) }) {
			out = append(out, e)
		}
	}
	return out[:min(len(out), q.Limit)], len(out), nil
}

func TestTheRecordSaysWhatWasAndWasNotDone(t *testing.T) {
	ist := kolkata(t)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 5, 0, 0, ist) }
	due := at(29, 21)
	book := &record{entries: []ledger.Entry{
		{At: at(29, 12), Kind: "reminder_set", What: "Dawai lena", Due: &due, Outcome: ledger.Done},
		{At: at(28, 16), Kind: "mail_send", What: "Send this mail to priya@example.com?\n> Kal nahi aa paunga", Outcome: ledger.Done, Result: "Sent.", WithHisAnswer: true},
		{At: at(28, 15), Kind: "send_message", What: "Send Dev: hi", Outcome: ledger.Failed, Result: "WhatsApp was away", WithHisAnswer: true},
		{At: at(28, 14), Kind: "send_message", What: "Send Kabir Rao this?\n> 14 Lake Road", Outcome: ledger.Unsure, WithHisAnswer: true},
		{At: at(28, 13), Kind: "sheet_update", What: "Zomato: status offer", Outcome: ledger.Declined, WithHisAnswer: true},
		{At: at(27, 9), Kind: "drive_share", What: "Share cv.pdf", Outcome: ledger.Unanswered, WithHisAnswer: true},
	}}
	tool := ActionLog(book, ist, func() time.Time { return at(29, 13) })
	if _, err := agent.NewRegistry(tool); err != nil {
		t.Fatal(err)
	}
	run := func(args string) string {
		t.Helper()
		out, err := tool.Run(agent.WithOwnerWords(bg, "Priya ko bhej diya tha kya?"), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := `6 in all. The record starts Sun 27 Dec 2026.
Tue 29 Dec (today), 12:05; it is for Tue 29 Dec (today), 21:05
  Set a reminder Dawai lena
Mon 28 Dec (yesterday), 16:05: DONE, after their yes; the address it went to holds Priya
  Send this mail to priya@example.com?
  > Kal nahi aa paunga
Mon 28 Dec (yesterday), 15:05: FAILED, after their yes, it did not work: WhatsApp was away
  Send Dev: hi
Mon 28 Dec (yesterday), 14:05: NOT KNOWN whether it went through; they had said yes, and how it ended was never recorded
  Send Kabir Rao this?
  > 14 Lake Road
Mon 28 Dec (yesterday), 13:05: NOT DONE, they said no
  Zomato: status offer
Sun 27 Dec, 09:05: NOT DONE, they never answered
  Share cv.pdf`
	if got := run(`{}`); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	masked := masking.NewSession().Mask(want, "")
	for _, kept := range []string{"DONE, after their yes; the address it went to holds Priya", "14:05: NOT KNOWN whether it went through; they had said yes, and how it ended was never recorded\n  Send Kabir Rao this?", "13:05: NOT DONE, they said no"} {
		if !strings.Contains(masked, kept) {
			t.Errorf("masking hides %q:\n%s", kept, masked)
		}
	}
	if strings.Contains(masked, "priya@") {
		t.Errorf("private details left in:\n%s", masked)
	}
	if got := run(`{"about":"Dev ko"}`); !strings.HasPrefix(got, "1 in all.") || strings.Count(got, "\n") != 2 {
		t.Errorf("about Dev: %s", got)
	}
	if got := run(`{"about":"Swiggy"}`); !strings.HasPrefix(got, "Nothing in the record holds those words.") || strings.Count(got, "\n") != 14 {
		t.Errorf("about nothing in it: %s", got)
	}
	run(`{"from":"2026-12-28","to":"2026-12-28"}`)
	if q := book.asked[len(book.asked)-1]; !q.From.Equal(time.Date(2026, 12, 28, 0, 0, 0, 0, ist)) || !q.To.Equal(time.Date(2026, 12, 29, 0, 0, 0, 0, ist)) {
		t.Errorf("asked %v", q)
	}
	var problem *agent.Problem
	for _, args := range []string{`{"from":"monday"}`, `{"from":"2026-12-29","to":"2026-12-27"}`} {
		if _, err := tool.Run(bg, json.RawMessage(args)); !errors.As(err, &problem) {
			t.Errorf("%s: %v", args, err)
		}
	}
	if got := run(`{"about":"hi"}`); !strings.HasPrefix(got, "1 in all.") {
		t.Errorf("a short word alone is looked for: %s", got)
	}
	if got := run(`{"about":"a ?"}`); !strings.HasPrefix(got, `"a ?" has no word to look for, so all 6 in that time.`) {
		t.Errorf("no word to look for: %s", got)
	}
	if tool.ResultTokens < maxLogged*(loggedWidth/3+30) {
		t.Errorf("%d tokens cannot hold %d entries", tool.ResultTokens, maxLogged)
	}
	book.entries = []ledger.Entry{
		{At: at(28, 16), Kind: "mail_send", What: "Send this mail to dev@example.com?\n> Priya ne bola hai kal aayegi, mail priya@example.com", Outcome: ledger.Done, WithHisAnswer: true},
		{At: at(28, 15), Kind: "mail_send", What: "Send this mail to priyanka.s@example.com?\n> hi", Outcome: ledger.Done, WithHisAnswer: true},
		{At: at(28, 14), Kind: "task_taken", What: "Fill the form (Kaya has done it, tell them so)", Outcome: ledger.Done},
	}
	if got := run(`{}`); strings.Contains(got, "holds") || strings.Contains(got, "14:05: DONE") {
		t.Errorf("a mail to someone else, or someone's words, read as his:\n%s", got)
	}
	book.entries = nil
	if got := run(`{}`); !strings.HasPrefix(got, "The record is empty") {
		t.Errorf("an empty record: %s", got)
	}
}
