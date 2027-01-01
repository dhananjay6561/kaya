package work

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// judged answers the judge's calls and keeps what it was asked.
type judged struct {
	asked [][]string
	say   func(tasks, messages []string) ([]Said, error)
}

func (r *rig) claimer(j *judged) *Claimer {
	r.t.Helper()
	c, err := NewClaimer(ClaimerOptions{
		DB: r.core, Channel: r.phone, Pause: r.pause, Logger: slog.New(slog.DiscardHandler), Zone: kolkata, Now: func() time.Time { return r.now },
		Judge: func(_ context.Context, tasks, messages []string) ([]Said, error) {
			j.asked = append(j.asked, messages)
			return j.say(tasks, messages)
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// says stores a message someone wrote in chat at a time.
func (r *rig) says(chat int64, words string, at time.Time) int64 {
	r.t.Helper()
	r.seq++
	return r.one(`INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source, created_at)
		SELECT $1, $2, contact_id, false, $4, 'text', $3, 'live', $4 FROM chats WHERE id = $1 RETURNING id`, chat, fmt.Sprintf("3EB0SAID%d", r.seq), words, at)
}

// hear moves the clock, lets the claimer and then the chaser work, and returns what was sent.
func (r *rig) hear(c *Claimer, now time.Time) []string {
	r.t.Helper()
	r.now = now
	before := len(r.phone.sent)
	if err := c.Step(bg); err != nil {
		r.t.Fatal(err)
	}
	if err := r.chaser.Step(bg); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, m := range r.phone.sent[before:] {
		out = append(out, m.Text)
	}
	return out
}

// done says every message says the first task is done.
func done(_, messages []string) ([]Said, error) {
	out := make([]Said, len(messages))
	for i := range out {
		out[i] = Said{Task: 1, Done: SaidDone}
	}
	return out, nil
}

func (r *rig) form() {
	r.t.Helper()
	if got := r.take(r.message(r.dev, "Submit the hostel form"), r.dev, "Submit the hostel form", *timed(30, 18, 0)); got != Taken {
		r.t.Fatal(got)
	}
	r.at(r.now)
}

func TestSomeoneSayingATaskIsDoneIsToldAndTheTaskStaysOpen(t *testing.T) {
	r := newRig(t)
	r.form()
	j := &judged{say: done}
	c := r.claimer(j)
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	same(t, r.hear(c, ist(24, 16, 11)))
	if len(j.asked) != 0 {
		t.Fatalf("judged a message a minute old: %q", j.asked)
	}
	same(t, r.hear(c, ist(24, 16, 13)), "*Dev says this is done:* Submit the hostel form (#1)\n“form complete ho gaya” (16:10)\nStill open with me. If it's done, say \"1 done\".")
	if len(j.asked) != 1 || len(j.asked[0]) != 1 || j.asked[0][0] != "Dev: “form complete ho gaya”" {
		t.Fatalf("the judge was asked %q", j.asked)
	}
	same(t, r.open(), "#1 Submit the hostel form | due Wed 30 Dec, 18:00 | from Dev")
	var told string
	if err := r.admin.QueryRow(bg, "SELECT what FROM ledger WHERE kind = 'claim_told'").Scan(&told); err != nil || told != "Submit the hostel form (Dev, Dev)" {
		t.Errorf("the record holds %q, %v", told, err)
	}

	// Kaya starts again: nothing is judged or told twice.
	c = r.claimer(j)
	same(t, r.hear(c, ist(24, 16, 20)))
	if len(j.asked) != 1 {
		t.Fatalf("judged again after a restart: %q", j.asked)
	}

	// More word of the same task on the same day is kept, and told once, in one line.
	r.says(r.dev, "bhai *ho gaya* #9 dekh le\nhttps://forms.example/x", ist(24, 17, 0))
	r.says(r.dev, "sach mein ho gaya", ist(24, 17, 1))
	same(t, r.hear(c, ist(24, 17, 5)), "*2 more messages today say tasks are done:* #1 (2). They stay open.")
	same(t, r.hear(c, ist(24, 17, 30)))
	if quote := j.asked[1][0]; strings.ContainsAny(quote, "*#\n") || strings.Contains(quote, "https://") {
		t.Errorf("what the judge reads is not made plain: %q", quote)
	}
	if n := r.one("SELECT count(*) FROM work_claims"); n != 3 {
		t.Errorf("%d claims kept, want 3", n)
	}

	// A day on, the same task may be spoken of again, and a maybe says so.
	j.say = func(_, messages []string) ([]Said, error) { return []Said{{Task: 1, Done: SaidMaybe}}, nil }
	r.says(r.dev, "ab to ho hi gaya hoga", ist(25, 17, 10))
	same(t, r.hear(c, ist(25, 17, 15)), "*Dev may be saying this is done:* Submit the hostel form (#1)\n“ab to ho hi gaya hoga” (17:10)\nStill open with me. If it's done, say \"1 done\".")
}

func TestAClosedTaskAndHisOwnWordGetNoFlag(t *testing.T) {
	r := newRig(t)
	r.form()
	j := &judged{say: done}
	c := r.claimer(j)
	closed := Done

	// Someone says it is done, which is not judged before DJ says so himself.
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	if _, err := r.store.Change(bg, 1, Change{State: &closed}); err != nil {
		t.Fatal(err)
	}
	same(t, r.hear(c, ist(24, 16, 15)))
	if len(j.asked) != 0 || r.one("SELECT count(*) FROM work_claims") != 0 {
		t.Fatalf("a closed task was judged: %q", j.asked)
	}

	// His word comes while the judge is still reading.
	if got := r.take(r.message(r.mom, "Pay the rent"), r.mom, "Pay the rent", *timed(26, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	r.at(r.now)
	r.says(r.mom, "rent de diya na?", ist(24, 16, 20))
	j.say = func(tasks, messages []string) ([]Said, error) {
		if _, err := r.store.Change(bg, 2, Change{State: &closed}); err != nil {
			t.Fatal(err)
		}
		return done(tasks, messages)
	}
	same(t, r.hear(c, ist(24, 16, 25)))
	if len(j.asked) != 1 || r.one("SELECT count(*) FROM work_claims")+r.one("SELECT count(*) FROM work_messages WHERE kind = 'claimed'") != 0 {
		t.Fatalf("a task he closed himself was flagged: %q", j.asked)
	}

	// What was said before the task was made, and what he wrote himself, says nothing of it.
	if got := r.take(r.message(r.dev, "Send Dev the deck"), r.dev, "Send Dev the deck", *timed(27, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	r.at(r.now)
	r.says(r.dev, "deck mil gaya", ist(24, 16, 0))
	r.exec("UPDATE messages SET from_me = true WHERE id = $1", r.says(r.dev, "deck bhej diya", ist(24, 16, 40)))
	same(t, r.hear(c, ist(24, 16, 50)))
	if len(j.asked) != 1 {
		t.Fatalf("judged what cannot be a claim: %q", j.asked)
	}
}

func TestTheJudgeIsAskedLittleAndDJIsToldWhatWasNotRead(t *testing.T) {
	r := newRig(t)
	r.form()
	none := func(_, messages []string) ([]Said, error) { return make([]Said, len(messages)), nil }
	j := &judged{say: none}
	c := r.claimer(j)
	at := ist(24, 16, 10)
	for range maxJudgeCallsAChat {
		r.says(r.dev, "kya haal hai", at)
		same(t, r.hear(c, at.Add(3*time.Minute)))
		at = at.Add(10 * time.Minute)
	}
	r.says(r.dev, "form complete ho gaya", at)
	same(t, r.hear(c, at.Add(3*time.Minute)), "*I couldn't check a message in Dev for news of your tasks today.* Have a look yourself.")
	same(t, r.hear(c, at.Add(20*time.Minute)))
	if len(j.asked) != maxJudgeCallsAChat {
		t.Fatalf("the judge was asked %d times for one chat", len(j.asked))
	}

	// The next day it is read, unless the day's calls are spent on other chats.
	r.exec("INSERT INTO work_heard (chat_id, asked, asked_on) VALUES (999, $1, '2026-12-25')", maxJudgeCalls)
	same(t, r.hear(c, ist(25, 9, 0)), "*I couldn't check a message in Dev for news of your tasks today.* Have a look yourself.")
	r.exec("DELETE FROM work_heard WHERE chat_id = 999")
	j.say = done
	if got := r.hear(c, ist(25, 9, 5)); len(got) != 1 || !strings.HasPrefix(got[0], "*Dev says this is done:*") || !strings.Contains(got[0], "(Thu 24 Dec, 16:40)") {
		t.Fatalf("got %q", got)
	}

	// A judge that gives no answer is left alone for a while, and DJ is told after a quarter of an hour.
	j.say = func([]string, []string) ([]Said, error) { return nil, ErrNoVerdict }
	r.says(r.dev, "aur sunao", ist(26, 10, 0))
	same(t, r.hear(c, ist(26, 10, 3)))
	same(t, r.hear(c, ist(26, 10, 5)))
	asked := len(j.asked)
	same(t, r.hear(c, ist(26, 10, 9)))
	if len(j.asked) != asked+1 {
		t.Fatalf("asked %d times, want once more after the wait", len(j.asked)-asked)
	}
	same(t, r.hear(c, ist(26, 10, 19)), "*I couldn't check a message in Dev for news of your tasks today.* Have a look yourself.")

	// What waited a day is passed over.
	j.say = none
	r.exec("UPDATE work_heard SET asked = 0, told_on = NULL, retry_at = NULL, failing_since = NULL")
	same(t, r.hear(c, ist(27, 11, 0)), "*I couldn't check a message in Dev for news of your tasks today.* Have a look yourself.")
	same(t, r.hear(c, ist(27, 11, 5)))
}

func TestTheJudgesAnswerMustCoverEveryMessage(t *testing.T) {
	for answer, want := range map[string]string{
		`{"said":[{"n":1,"task":1,"done":"yes"},{"n":2,"task":0,"done":"no"}]}`:    "[{1 yes} {0 no}]",
		`{"said":[{"n":1,"task":3,"done":"yes"},{"n":2,"task":1,"done":"maybe"}]}`: "[{0 no} {1 maybe}]",
		`{"said":[{"n":1,"task":1,"done":"yes"}]}`:                                 "",
		`{"said":[{"n":1,"task":1,"done":"yes"},{"n":9,"task":1,"done":"yes"}]}`:   "",
		`not an answer`: "",
	} {
		got, err := heardSaid(answer, 2, 2)
		if (want == "") != errors.Is(err, ErrNoVerdict) || want != "" && fmt.Sprint(got) != want {
			t.Errorf("%s: %v, %v, want %s", answer, got, err, want)
		}
	}
}

func TestOnlyANamedTaskIsKnownAsClaimed(t *testing.T) {
	r := newRig(t)
	r.form()
	if goal, claimed, err := r.store.Claimed(bg, 1); err != nil || claimed || goal != "Submit the hostel form" {
		t.Fatalf("%q %v %v", goal, claimed, err)
	}
	c := r.claimer(&judged{say: done})
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	r.hear(c, ist(24, 16, 15))
	if _, claimed, err := r.store.Claimed(bg, 1); err != nil || !claimed {
		t.Fatalf("after he was told: %v %v", claimed, err)
	}
	r.now = ist(25, 16, 30)
	if _, claimed, err := r.store.Claimed(bg, 1); err != nil || claimed {
		t.Fatalf("a day on: %v %v", claimed, err)
	}
	if goal, claimed, err := r.store.Claimed(bg, 99); err != nil || claimed || goal != "" {
		t.Fatalf("no such task: %q %v %v", goal, claimed, err)
	}
}
