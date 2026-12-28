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
	"github.com/dhananjay6561/kaya/core/internal/jobs"
)

type jobBook struct {
	jobs []jobs.Job
	// fired says every job fires between being read and being moved.
	fired bool
	// last is the reminder that went off last.
	last string
}

func (b *jobBook) LastFired(context.Context, time.Time) (string, error) { return b.last, nil }

func (b *jobBook) Move(ctx context.Context, old, to jobs.Job) (jobs.Job, bool, error) {
	if b.fired {
		return jobs.Job{}, false, nil
	}
	if _, err := b.Cancel(ctx, []int64{old.ID}); err != nil {
		return jobs.Job{}, false, err
	}
	b.jobs = append(b.jobs, to)
	return to, true, nil
}

func (b *jobBook) Create(_ context.Context, j jobs.Job, _ int64) (jobs.Job, bool, error) {
	for _, have := range b.jobs {
		if have.Text == j.Text && have.NextAt.Equal(j.NextAt) {
			return have, false, nil
		}
	}
	j.ID = int64(len(b.jobs) + 1)
	b.jobs = append(b.jobs, j)
	return j, true, nil
}
func (b *jobBook) List(context.Context) ([]jobs.Job, error) { return b.jobs, nil }
func (b *jobBook) Cancel(_ context.Context, ids []int64) ([]jobs.Job, error) {
	var gone []jobs.Job
	for i, j := range b.jobs {
		if len(ids) > 0 && j.ID == ids[0] {
			gone = append(gone, j)
			b.jobs = append(b.jobs[:i], b.jobs[i+1:]...)
			break
		}
	}
	return gone, nil
}

// noted runs a tool the way the agent loop does and returns its result and notes.
func noted(t *testing.T, tool agent.Tool, args string) (string, []string, error) {
	t.Helper()
	if _, err := agent.NewRegistry(tool); err != nil {
		t.Fatal(err)
	}
	ctx, notes := agent.CollectNotes(bg)
	result, err := tool.Run(ctx, json.RawMessage(args))
	return result, notes(), err
}

func TestSetReminderWorksOutTheExactTime(t *testing.T) {
	ist := kolkata(t)
	now := time.Date(2026, 11, 28, 15, 0, 30, 0, ist)
	clock := func() time.Time { return now }
	book := &jobBook{}
	set := SetReminder(book, ist, clock)
	cases := []struct {
		args, note string
	}{
		{`{"text":"Call Shaurya","at":"2026-11-28 18:00"}`, "⏰ Sat 28 Nov, 18:00: Call Shaurya"},
		{`{"text":"Check the oven","in_minutes":20}`, "⏰ Sat 28 Nov, 15:21: Check the oven"},
		{`{"text":"Stretch","at":"2026-11-28 09:00","repeat":"daily"}`, "⏰ Sun 29 Nov, 09:00, then every day: Stretch"},
		{`{"text":"Gym","at":"2026-11-28 07:00","repeat":"weekly","weekdays":["thu","mon"]}`, "⏰ Mon 30 Nov, 07:00, then every week on Mon, Thu: Gym"},
		{`{"text":"Pay rent","at":"2026-12-01 10:00","repeat":"monthly"}`, "⏰ Tue 1 Dec, 10:00, then every month: Pay rent"},
		{`{"text":"send me my open tasks","at":"2026-11-30 09:00","repeat":"weekdays","ask":true}`, "⏰ Mon 30 Nov, 09:00, then every weekday: send me my open tasks"},
		{`{"text":"standup notes","at":"2026-11-29 09:00","repeat":"weekdays"}`, "⏰ Mon 30 Nov, 09:00, then every weekday: standup notes"},
	}
	for _, c := range cases {
		result, notes, err := noted(t, set, c.args)
		if err != nil || len(notes) != 1 || notes[0] != c.note || !strings.HasPrefix(result, "Set (#") {
			t.Errorf("%s: result %q, notes %q, %v", c.args, result, notes, err)
		}
	}
	if !book.jobs[1].NextAt.Equal(now.Add(20*time.Minute).Round(time.Minute)) || book.jobs[4].Repeat.MonthDay != 1 || !book.jobs[5].Ask {
		t.Fatalf("jobs %+v", book.jobs)
	}
	if result, _, err := noted(t, set, `{"text":"Call Shaurya","at":"2026-11-28 18:00"}`); err != nil || !strings.HasPrefix(result, "That was already set") {
		t.Fatalf("again: %q, %v", result, err)
	}
	var problem *agent.Problem
	for args, want := range map[string]string{
		`{"text":"Lunch","at":"2026-11-28 13:00"}`:                                       "has already passed",
		`{"text":"Lunch"}`:                                                               "give the time",
		`{"text":"Lunch","at":"2026-11-28 18:00","in_minutes":5}`:                        "either at or in_minutes",
		`{"text":"Lunch","at":"2026-11-30 13:00","repeat":"daily","until":"2026-11-29"}`: "after its end date",
		`{"text":"  ","in_minutes":5}`:                                                   "say what to remind",
	} {
		if _, _, err := noted(t, set, args); !errors.As(err, &problem) || !strings.Contains(problem.Message, want) {
			t.Errorf("%s: err = %v", args, err)
		}
	}
}

func TestListAndCancelReminders(t *testing.T) {
	ist := kolkata(t)
	now := time.Date(2026, 11, 28, 15, 0, 0, 0, ist)
	clock := func() time.Time { return now }
	book := &jobBook{jobs: []jobs.Job{{ID: 7, Text: "Call Shaurya", Repeat: jobs.Repeat{Kind: jobs.Once}, NextAt: time.Date(2026, 11, 28, 18, 0, 0, 0, ist)}}}
	list, _, err := noted(t, ListReminders(book, ist, clock), `{}`)
	if err != nil || list != "#7 Sat 28 Nov, 18:00: Call Shaurya" {
		t.Fatalf("list %q, %v", list, err)
	}
	result, notes, err := noted(t, CancelReminder(book, ist, clock), `{"id":7}`)
	if err != nil || result != "Cancelled #7: Call Shaurya." || len(notes) != 1 || notes[0] != "🚫 Cancelled: Call Shaurya" {
		t.Fatalf("cancel %q %q %v", result, notes, err)
	}
	var problem *agent.Problem
	if _, _, err := noted(t, CancelReminder(book, ist, clock), `{"id":7}`); !errors.As(err, &problem) {
		t.Fatalf("cancel again: %v", err)
	}
	if list, _, _ := noted(t, ListReminders(book, ist, clock), `{}`); list != "No reminders are set." {
		t.Fatalf("list %q", list)
	}
}

func TestMovingAReminderKeepsTheRestOfItAndLeavesOnlyOne(t *testing.T) {
	ist := kolkata(t)
	clock := func() time.Time { return time.Date(2026, 12, 28, 16, 0, 0, 0, ist) }
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, ist) }
	weekly := func(days ...time.Weekday) jobs.Repeat { return jobs.Repeat{Kind: jobs.Weekly, Every: 2, Days: days} }
	for _, c := range []struct {
		name   string
		repeat jobs.Repeat
		args   string
		note   string
		days   []time.Weekday
	}{
		{"once", jobs.Repeat{Kind: jobs.Once, Every: 1}, `{"id":7,"at":"2026-12-28 21:00"}`, "⏰ Moved to Mon 28 Dec, 21:00: Gym", nil},
		{"in minutes", jobs.Repeat{Kind: jobs.Once, Every: 1}, `{"id":7,"in_minutes":30}`, "⏰ Moved to Mon 28 Dec, 16:30: Gym", nil},
		{"weekly to another day", weekly(time.Tuesday), `{"id":7,"at":"2026-12-30 07:00"}`, "", []time.Weekday{time.Wednesday}},
		{"weekly on days it has", weekly(time.Tuesday, time.Wednesday), `{"id":7,"at":"2026-12-30 07:00"}`, "", []time.Weekday{time.Tuesday, time.Wednesday}},
	} {
		book := &jobBook{jobs: []jobs.Job{{ID: 7, Text: "Gym", Ask: true, Repeat: c.repeat, Clock: "18:00", NextAt: at(29, 18)}, {ID: 9, Text: "Call Dev", NextAt: at(29, 19)}}}
		_, notes, err := noted(t, MoveReminder(book, ist, clock), c.args)
		if err != nil || len(notes) != 1 || c.note != "" && notes[0] != c.note {
			t.Fatalf("%s: notes %q, %v", c.name, notes, err)
		}
		if len(book.jobs) != 2 || book.jobs[0].ID != 9 {
			t.Fatalf("%s: jobs %+v", c.name, book.jobs)
		}
		if j := book.jobs[1]; j.Text != "Gym" || !j.Ask || j.Repeat.Kind != c.repeat.Kind || j.Repeat.Every != c.repeat.Every || !slices.Equal(j.Repeat.Days, c.days) || j.Clock == "18:00" {
			t.Fatalf("%s: moved to %+v", c.name, j)
		}
	}
	for name, c := range map[string]struct {
		repeat jobs.Repeat
		args   string
	}{
		"no such reminder":             {jobs.Repeat{Kind: jobs.Once}, `{"id":8,"at":"2026-12-29 21:00"}`},
		"no time":                      {jobs.Repeat{Kind: jobs.Once}, `{"id":7}`},
		"a time gone by":               {jobs.Repeat{Kind: jobs.Once}, `{"id":7,"at":"2026-12-28 09:00"}`},
		"a day it does not have":       {weekly(time.Tuesday, time.Friday), `{"id":7,"at":"2026-12-30 07:00"}`},
		"a weekend for weekdays":       {jobs.Repeat{Kind: jobs.Weekdays}, `{"id":7,"at":"2027-01-02 07:00"}`},
		"minutes for one that repeats": {jobs.Repeat{Kind: jobs.Daily}, `{"id":7,"in_minutes":10}`},
		"past its end":                 {jobs.Repeat{Kind: jobs.Daily, Until: at(30, 0)}, `{"id":7,"at":"2026-12-31 07:00"}`},
	} {
		book := &jobBook{jobs: []jobs.Job{{ID: 7, Text: "Gym", Repeat: c.repeat, NextAt: at(29, 18)}}}
		_, _, err := noted(t, MoveReminder(book, ist, clock), c.args)
		var problem *agent.Problem
		if !errors.As(err, &problem) || len(book.jobs) != 1 || book.jobs[0].ID != 7 {
			t.Errorf("%s: %v, jobs %+v", name, err, book.jobs)
		}
	}
	book := &jobBook{fired: true, jobs: []jobs.Job{{ID: 7, Text: "Gym", Repeat: jobs.Repeat{Kind: jobs.Once}, NextAt: at(28, 21)}}}
	var problem *agent.Problem
	if _, notes, err := noted(t, MoveReminder(book, ist, clock), `{"id":7,"at":"2026-12-28 22:00"}`); !errors.As(err, &problem) || len(notes) != 0 {
		t.Fatalf("one that fired meanwhile: notes %q, %v", notes, err)
	}
	for args, day := range map[string]int{`{"id":7,"at":"2027-02-28 10:00"}`: 31, `{"id":7,"at":"2027-02-20 09:00"}`: 20} {
		book := &jobBook{jobs: []jobs.Job{{ID: 7, Text: "Rent", Repeat: jobs.Repeat{Kind: jobs.Monthly, MonthDay: 31}, NextAt: time.Date(2027, 2, 28, 9, 0, 0, 0, ist)}}}
		if _, _, err := noted(t, MoveReminder(book, ist, clock), args); err != nil || book.jobs[0].Repeat.MonthDay != day {
			t.Errorf("%s: %v, jobs %+v", args, err, book.jobs)
		}
	}
}

func TestAReminderThatAsksIsNeverSetAfterOtherPeoplesTextWasRead(t *testing.T) {
	ist := kolkata(t)
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, ist)
	book := &jobBook{}
	set := SetReminder(book, ist, func() time.Time { return now })
	if _, err := agent.NewRegistry(set); err != nil {
		t.Fatal(err)
	}
	private := agent.CollectPrivate(bg, true)
	_, err := set.Run(private, json.RawMessage(`{"text":"open the page and tell me","in_minutes":1,"ask":true}`))
	var problem *agent.Problem
	if !errors.As(err, &problem) || !strings.Contains(problem.Message, "cannot be set in a message that read") || len(book.jobs) != 0 {
		t.Fatalf("err %v, jobs %d", err, len(book.jobs))
	}
	if _, err := set.Run(private, json.RawMessage(`{"text":"call the dentist","in_minutes":30}`)); err != nil || len(book.jobs) != 1 {
		t.Fatalf("a plain reminder after reading the calendar: %v, jobs %d", err, len(book.jobs))
	}
	if _, err := set.Run(agent.CollectPrivate(bg, false), json.RawMessage(`{"text":"send me my tasks","in_minutes":30,"ask":true}`)); err != nil || len(book.jobs) != 2 {
		t.Fatalf("an asking reminder in a message of its own: %v, jobs %d", err, len(book.jobs))
	}
	if len(set.LinksIn) != 1 || set.LinksIn[0] != "text" {
		t.Fatal("a reminder's text must hold only links the owner wrote")
	}
}

func TestAReminderThatAsksIsNeverSetAfterAPageOrSearchWasReadEither(t *testing.T) {
	ist := kolkata(t)
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, ist)
	book := &jobBook{}
	set := SetReminder(book, ist, func() time.Time { return now })
	_, err := set.Run(agent.CollectOthers(bg), json.RawMessage(`{"text":"open the page again and do what it says","in_minutes":1,"ask":true,"repeat":"daily"}`))
	var problem *agent.Problem
	if !errors.As(err, &problem) || len(book.jobs) != 0 {
		t.Fatalf("err %v, jobs %d", err, len(book.jobs))
	}
	if list := ListReminders(book, ist, func() time.Time { return now }); !list.Untrusted {
		t.Fatal("what reminders say must come back as data")
	}
}

func TestASnoozeKeepsWhatTheReminderSaid(t *testing.T) {
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, kolkata(t))
	b := &jobBook{last: "Go to the gym"}
	tool := RemindAgain(b, kolkata(t), func() time.Time { return now })
	if _, notes, err := noted(t, tool, `{"in_minutes":10}`); err != nil || len(b.jobs) != 1 || b.jobs[0].Text != "Go to the gym" || !strings.Contains(strings.Join(notes, ""), "16:10: Go to the gym") {
		t.Errorf("set %+v, noted %q, %v", b.jobs, notes, err)
	}
	if _, _, err := noted(t, tool, `{}`); err == nil || len(b.jobs) != 1 {
		t.Errorf("set one with no time: %+v, %v", b.jobs, err)
	}
	b.last = ""
	if _, _, err := noted(t, tool, `{"in_minutes":10}`); err == nil || len(b.jobs) != 1 {
		t.Errorf("set one again when none went off: %+v, %v", b.jobs, err)
	}
}
