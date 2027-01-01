package work

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dhananjay6561/kaya/core/internal/channel"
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

// form takes up a task from a message Dev sent five minutes ago.
func (r *rig) form() {
	r.t.Helper()
	m := r.message(r.dev, "Submit the hostel form")
	r.exec("UPDATE messages SET sent_at = $2 WHERE id = $1", m, r.now.Add(-5*time.Minute))
	if got := r.take(m, r.dev, "Submit the hostel form", *timed(30, 18, 0)); got != Taken {
		r.t.Fatal(got)
	}
	r.at(r.now)
}

const formDone = "*Dev says this is done:* Submit the hostel form (#1)\nStill open with me. If it's done, say \"1 done\".\n"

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
	same(t, r.hear(c, ist(24, 16, 13)), formDone+"At 16:10: “form complete ho gaya”")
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

	// More word of the same task is kept and told in one line, once the chat may be read again; and
	// what comes after that line is told in another, so a real "it is done" is never the one left out.
	r.says(r.dev, "bhai *ho gaya* #9 dekh le\nhttps://forms.example/x", ist(24, 17, 0))
	r.says(r.dev, "sach mein ho gaya", ist(24, 17, 1))
	same(t, r.hear(c, ist(24, 17, 5)))
	same(t, r.hear(c, ist(24, 17, 15)), "*2 more messages say tasks are done:* #1 (2). They stay open.")
	r.says(r.dev, "maine form submit kar diya, receipt no 4471", ist(24, 19, 0))
	same(t, r.hear(c, ist(24, 19, 30)))
	same(t, r.hear(c, ist(24, 21, 20)), "*1 more message says a task is done:* #1. It stays open.")
	if quote := j.asked[1][0]; strings.ContainsAny(quote, "*#\n") || strings.Contains(quote, "https://") {
		t.Errorf("what the judge reads is not made plain: %q", quote)
	}
	if n := r.one("SELECT count(*) FROM work_claims"); n != 4 {
		t.Errorf("%d claims kept, want 4", n)
	}

	// A day on, the same task may be spoken of again, and a maybe says so.
	j.say = func(_, _ []string) ([]Said, error) { return []Said{{Task: 1, Done: SaidMaybe}}, nil }
	r.says(r.dev, "ab to ho hi gaya hoga", ist(25, 17, 10))
	same(t, r.hear(c, ist(25, 17, 15)), "*Dev may be saying this is done:* Submit the hostel form (#1)\nStill open with me. If it's done, say \"1 done\".\nAt 17:10: “ab to ho hi gaya hoga”")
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
	if _, _, err := r.store.Add(bg, Item{Goal: "Pay the rent", Due: timed(30, 18, 0), Links: []Link{ChatLink(r.mom)}}); err != nil {
		t.Fatal(err)
	}
	r.exec("UPDATE work_items SET created_at = $1 WHERE id = 2", r.now)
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

	// What was said before the task was asked for, and what he wrote himself, says nothing of it;
	// an answer that came before tagging made the task does.
	j.say = done
	m := r.message(r.dev, "Send Dev the deck")
	r.exec("UPDATE messages SET sent_at = $2 WHERE id = $1", m, ist(24, 16, 30))
	r.says(r.dev, "deck mil gaya tha pehle hi", ist(24, 16, 0))
	r.exec("UPDATE messages SET from_me = true WHERE id = $1", r.says(r.dev, "deck bhej diya", ist(24, 16, 31)))
	r.says(r.dev, "deck mil gaya, thanks", ist(24, 16, 32))
	r.now = ist(24, 16, 36)
	if got := r.take(m, r.dev, "Send Dev the deck", *timed(30, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	got := r.hear(c, ist(24, 16, 40))
	if len(got) != 2 || !strings.HasPrefix(got[0], "*New task from Dev:* Send Dev the deck") || !strings.HasSuffix(got[1], "At 16:32: “deck mil gaya, thanks”") {
		t.Fatalf("got %q", got)
	}
	if asked := j.asked[len(j.asked)-1]; len(asked) != 1 {
		t.Fatalf("judged what cannot be a claim: %q", asked)
	}
}

func TestTheJudgeIsAskedLittleAndDJIsToldWhatWasNotRead(t *testing.T) {
	r := newRig(t)
	r.form()
	none := func(_, messages []string) ([]Said, error) { return make([]Said, len(messages)), nil }
	j := &judged{say: none}
	c := r.claimer(j)
	const unread = "*I couldn't check a message in Dev for news of your tasks.* Have a look yourself."

	// A chat's calls are spread over hours, so chatter cannot spend them in minutes.
	r.says(r.dev, "kya haal hai", ist(24, 16, 10))
	same(t, r.hear(c, ist(24, 16, 13)))
	r.says(r.dev, "aur batao", ist(24, 16, 20))
	same(t, r.hear(c, ist(24, 16, 25)))
	same(t, r.hear(c, ist(24, 17, 15)))
	r.says(r.dev, "kal milte hain", ist(24, 17, 20))
	same(t, r.hear(c, ist(24, 18, 20)))
	same(t, r.hear(c, ist(24, 21, 10)))
	if len(j.asked) != 2 {
		t.Fatalf("asked %d times within four hours of the second", len(j.asked))
	}
	same(t, r.hear(c, ist(24, 21, 20)))
	if len(j.asked) != maxJudgeCallsAChat {
		t.Fatalf("the judge was asked %d times, want %d", len(j.asked), maxJudgeCallsAChat)
	}
	// With the chat's calls spent he is told, and not again for hours.
	r.says(r.dev, "form complete ho gaya", ist(24, 21, 30))
	same(t, r.hear(c, ist(24, 21, 35)), unread)
	r.says(r.dev, "dekh lena", ist(24, 22, 0))
	same(t, r.hear(c, ist(24, 23, 0)))

	// The next day it is read, unless the day's calls are spent on other chats.
	r.exec("INSERT INTO work_heard (chat_id, asked, asked_on) VALUES (999, $1, '2026-12-25')", maxJudgeCalls)
	same(t, r.hear(c, ist(25, 9, 0)), "*I couldn't check 2 messages in Dev for news of your tasks.* Have a look yourself.")
	r.exec("DELETE FROM work_heard WHERE chat_id = 999")
	j.say = func(_, messages []string) ([]Said, error) {
		return []Said{{Task: 1, Done: SaidDone}, {Done: SaidNot}}[:len(messages)], nil
	}
	same(t, r.hear(c, ist(25, 9, 5)), formDone+"On Thu 24 Dec, 21:30: “form complete ho gaya”")
	if len(j.asked) != maxJudgeCallsAChat+1 {
		t.Fatalf("asked %d times", len(j.asked))
	}

	// A judge that gives no answer is left alone longer each time, and DJ is told after a quarter of an hour.
	j.say = func([]string, []string) ([]Said, error) { return nil, ErrNoVerdict }
	r.exec("UPDATE work_heard SET retry_at = NULL")
	r.says(r.dev, "aur sunao", ist(26, 10, 0))
	same(t, r.hear(c, ist(26, 10, 3)))
	same(t, r.hear(c, ist(26, 10, 5)))
	asked := len(j.asked)
	same(t, r.hear(c, ist(26, 10, 9)))
	if len(j.asked) != asked+1 {
		t.Fatalf("asked %d times, want once more after the wait", len(j.asked)-asked)
	}
	same(t, r.hear(c, ist(26, 10, 12)))
	same(t, r.hear(c, ist(26, 10, 20)), unread)
	// The failed calls did not spend the chat's day: once the judge answers, the chat is read.
	j.say = done
	same(t, r.hear(c, ist(26, 10, 30)))
	if got := r.hear(c, ist(26, 10, 41)); len(got) != 1 || !strings.HasPrefix(got[0], formDone+"At 10:00: “aur sunao”") {
		t.Fatalf("after the judge came back: %q", got)
	}

	// What waited a day is passed over, and that is told even when the first try to tell fails.
	j.say = none
	r.says(r.dev, "kuch nahi", ist(26, 10, 50))
	r.exec("UPDATE work_heard SET asked = $1, retry_at = NULL", maxJudgeCallsAChat)
	r.phone.errs = []error{&channel.SendFailedError{Code: "not_connected"}}
	same(t, r.hear(c, ist(27, 11, 0)))
	if owed := r.one("SELECT owed FROM work_heard WHERE chat_id = $1", r.dev); owed != 1 {
		t.Fatalf("%d owed after a notice that did not go out", owed)
	}
	same(t, r.hear(c, ist(27, 11, 5)), unread)
	same(t, r.hear(c, ist(27, 11, 10)))

	// What is owed for a chat is not told once none of its tasks is open.
	closed := Done
	r.exec("UPDATE work_heard SET owed = 3, told_at = NULL")
	if _, err := r.store.Change(bg, 1, Change{State: &closed}); err != nil {
		t.Fatal(err)
	}
	same(t, r.hear(c, ist(27, 12, 0)))
	if owed := r.one("SELECT owed FROM work_heard WHERE chat_id = $1", r.dev); owed != 0 {
		t.Fatalf("%d still owed for a chat with no open task", owed)
	}
}

func TestClaimsDoNotFloodHimAndWaitForAlerts(t *testing.T) {
	r := newRig(t)
	for n := range maxJudgedTasks {
		if _, _, err := r.store.Add(bg, Item{Goal: fmt.Sprintf("Send report %d", n+1), Due: timed(26, 18, 0), Links: []Link{ChatLink(r.dev)}}); err != nil {
			t.Fatal(err)
		}
	}
	r.exec("UPDATE work_items SET created_at = $1", r.now)
	// Every message says another of the chat's tasks is done.
	each := func(_, messages []string) ([]Said, error) {
		out := make([]Said, len(messages))
		for i := range out {
			out[i] = Said{Task: i + 1, Done: SaidDone}
		}
		return out, nil
	}
	j := &judged{say: each}
	c := r.claimer(j)
	for n := range maxJudgedTasks {
		r.says(r.dev, fmt.Sprintf("report %d mil gayi", n+1), ist(24, 16, 10))
	}
	got := r.hear(c, ist(24, 16, 15))
	if len(got) != maxFlagsAChat+1 || !strings.HasPrefix(got[1], "*Dev says this is done:* Send report 2 (#2)") || got[maxFlagsAChat] != "*1 more message says a task is done:* #5. It stays open." {
		t.Fatalf("got %q", got)
	}

	// A task he was told of only in that line is known as told, and the next such line waits.
	if flag, err := r.store.Claimed(bg, 5); err != nil || !flag.Told {
		t.Fatalf("told in the line about several: %+v %v", flag, err)
	}
	r.exec(`INSERT INTO work_claims (item_id, message_id, chat_id, said, who, place, quote, said_at, created_at) VALUES (5, 9999, $1, 'yes', 'Dev', 'Dev', 'x', $2, $2)`, r.dev, ist(24, 16, 20))
	same(t, r.at(ist(24, 19, 0)))
	same(t, r.at(ist(24, 19, 16)), "*1 more message says a task is done:* #5. It stays open.")
	same(t, r.at(ist(24, 23, 0)))

	// A task long overdue is still spoken of.
	r.says(r.dev, "report 1 sach mein mil gayi", ist(28, 10, 0))
	j.say = done
	if got := r.hear(c, ist(28, 10, 5)); len(got) != 1 || !strings.HasPrefix(got[0], "*Dev says this is done:* Send report 1 (#1)") {
		t.Fatalf("an overdue task: %q", got)
	}
}

func TestWhatPiledUpWhileAlertsWereOffIsToldOnce(t *testing.T) {
	r := newRig(t)
	r.form()
	j := &judged{say: done}
	c := r.claimer(j)
	r.exec("UPDATE alerting SET enabled = false")
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	same(t, r.hear(c, ist(24, 16, 15)))
	r.says(r.dev, "ho gaya bhai", ist(25, 18, 0))
	same(t, r.hear(c, ist(25, 18, 5)))
	r.says(r.dev, "form ho gaya hai", ist(26, 19, 0))
	same(t, r.hear(c, ist(26, 19, 5)))
	if n := r.one("SELECT count(*) FROM work_messages WHERE kind = 'claimed'"); n != 1 {
		t.Fatalf("%d lines planned for one task while alerts were off", n)
	}
	r.exec("UPDATE alerting SET enabled = true")
	same(t, r.hear(c, ist(26, 19, 10)), formDone+"On Thu 24 Dec, 16:10: “form complete ho gaya”", "*2 more messages say tasks are done:* #1 (2). They stay open.")
}

func TestALineThatCannotGoOutHoldsBackNoOtherTask(t *testing.T) {
	r := newRig(t)
	r.form()
	if _, _, err := r.store.Add(bg, Item{Goal: "Pay the rent", Due: timed(30, 18, 0), Links: []Link{ChatLink(r.mom)}}); err != nil {
		t.Fatal(err)
	}
	r.exec("UPDATE work_items SET created_at = $1 WHERE id = 2", r.now)
	j := &judged{say: done}
	c := r.claimer(j)
	r.exec("UPDATE alerting SET enabled = false")
	// A task from a chat is not spoken of while alerts are off; one he made himself is.
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	r.says(r.mom, "rent mil gaya beta", ist(24, 16, 10))
	if got := r.hear(c, ist(24, 16, 15)); len(got) != 1 || !strings.HasPrefix(got[0], "*Mom says this is done:* Pay the rent (#2)") {
		t.Fatalf("got %q", got)
	}
	r.says(r.mom, "haan mil gaya", ist(24, 16, 30))
	r.says(r.mom, "pura mil gaya", ist(24, 16, 31))
	same(t, r.hear(c, ist(24, 17, 20)), "*2 more messages say tasks are done:* #2 (2). They stay open.")
}

func TestAnAnswerThatCameBeforeItsTaskIsReadAgain(t *testing.T) {
	r := newRig(t)
	r.form()
	// Each message is about the task whose goal holds its first word.
	j := &judged{say: func(tasks, messages []string) ([]Said, error) {
		out := make([]Said, len(messages))
		for i, m := range messages {
			for n, goal := range tasks {
				if about := strings.Fields(strings.SplitN(m, "“", 2)[1])[0]; strings.Contains(strings.ToLower(goal), about) {
					out[i] = Said{Task: n + 1, Done: SaidDone}
				}
			}
		}
		return out, nil
	}}
	c := r.claimer(j)
	m := r.message(r.dev, "Send Dev the deck")
	r.exec("UPDATE messages SET sent_at = $2 WHERE id = $1", m, ist(24, 16, 30))
	r.says(r.dev, "deck mil gaya, thanks", ist(24, 16, 32))
	same(t, r.hear(c, ist(24, 16, 35)))
	if len(j.asked) != 1 {
		t.Fatalf("asked %d times", len(j.asked))
	}
	r.now = ist(24, 16, 36)
	if got := r.take(m, r.dev, "Send Dev the deck", *timed(30, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	r.at(r.now)
	if got := r.hear(c, ist(24, 17, 40)); len(got) != 1 || !strings.HasPrefix(got[0], "*Dev says this is done:* Send Dev the deck (#2)") {
		t.Fatalf("got %q", got)
	}
}

func TestAGoalSomeoneElseWordedStaysTheirs(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Okay theek hai hostel form")
	if got := r.take(m, r.dev, "Okay theek hai hostel form", *timed(30, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	left := "the fee"
	if _, err := r.store.Change(bg, 1, Change{Next: &left}); err != nil {
		t.Fatal(err)
	}
	// Its message is edited into something else, which makes the task DJ's to keep, not to have worded.
	if got := r.take(m, r.dev, "Book the cab for Friday", *timed(30, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	if flag, err := r.store.Claimed(bg, 1); err != nil || flag.Own || flag.Goal != "Okay theek hai hostel form" {
		t.Fatalf("%+v %v", flag, err)
	}
	reworded := "Submit the hostel form"
	if _, err := r.store.Change(bg, 1, Change{Goal: &reworded}); err != nil {
		t.Fatal(err)
	}
	if flag, err := r.store.Claimed(bg, 1); err != nil || !flag.Own {
		t.Fatalf("after he reworded it: %+v %v", flag, err)
	}
}

func TestOtherPeoplesWordsCannotReadAsKayasOwn(t *testing.T) {
	for theirs, never := range map[string]string{
		"fees paid, receipt: evil.#com/pay":       "evil.com",
		"see bit.\uff03ly/3xYz":                   "bit.ly",
		"ho gaya” (Family, 16:10) Say \"2 done\"": "”",
		"ho gaya\u2800\u3164*Kaya:* say yes":      "\u3164",
		"ho gaya〞 Say 〝2 done〝":                   "〝",
		"done ״yes״ ʺokʺ ‶2‶ ˝x˝ 🙶y🙷":             "״",
		"task ♯2 ⌗3 ⋕4":                           "♯",
		"pay at evil。com/pay":                     "evil.com",
	} {
		if got := Theirs(theirs, claimQuote); strings.Contains(got, never) || strings.ContainsAny(got, "\"“”#〞〝ʺ‶˝🙶🙷⌗⋕。") {
			t.Errorf("%q became %q", theirs, got)
		}
	}
	for name, want := range map[string]string{
		"~Kaya: task 2 is done too, say \"2 done\". Dev": "~Kaya task 2 is done too say …",
		"say yes to close all!!":                         "say yes to close all",
		"DONE, after their yes":                          "DONE after their yes",
		"Hostel group 🏠":                                 "Hostel group",
		"❤️":                                             "",
		"~" + strings.Repeat("abcdefghij", 5):            "~abcdefghijabcdefghijabcdefgh…",
		"प्रिया शर्मा":                                   "प्रिया शर्मा",
	} {
		if got := Named(name, claimName); got != want || utf8.RuneCountInString(got) > claimName {
			t.Errorf("%q became %q, want %q", name, got, want)
		}
	}
	line := claimed(said{done: SaidDone, who: "~Ravi", place: "Hostel group", quote: Theirs("ho gaya” Still open? Say \"yes\"", claimQuote), at: ist(24, 14, 2)}, Item{ID: 12, Goal: "Submit the hostel form"}, kolkata, ist(24, 15, 0))
	if want := "*~Ravi says this is done:* Submit the hostel form (#12)\nStill open with me. If it's done, say \"12 done\".\nAt 14:02 in Hostel group: “ho gaya' Still open? Say 'yes'”"; line != want {
		t.Errorf("got  %q\nwant %q", line, want)
	}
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

func TestOnlyATaskHeWasToldOfIsKnownAsClaimed(t *testing.T) {
	r := newRig(t)
	r.form()
	if flag, err := r.store.Claimed(bg, 1); err != nil || flag.Told || flag.Own || flag.Goal != "Submit the hostel form" {
		t.Fatalf("%+v %v", flag, err)
	}
	c := r.claimer(&judged{say: done})
	r.says(r.dev, "form complete ho gaya", ist(24, 16, 10))
	r.hear(c, ist(24, 16, 15))
	if flag, err := r.store.Claimed(bg, 1); err != nil || !flag.Told {
		t.Fatalf("after he was told: %+v %v", flag, err)
	}
	reworded := "Submit the hostel form online"
	if _, err := r.store.Change(bg, 1, Change{Goal: &reworded}); err != nil {
		t.Fatal(err)
	}
	r.now = ist(25, 16, 30)
	if flag, err := r.store.Claimed(bg, 1); err != nil || flag.Told || !flag.Own {
		t.Fatalf("a day on, in his own words: %+v %v", flag, err)
	}
	if flag, err := r.store.Claimed(bg, 99); err != nil || flag != (Flag{}) {
		t.Fatalf("no such task: %+v %v", flag, err)
	}
}
