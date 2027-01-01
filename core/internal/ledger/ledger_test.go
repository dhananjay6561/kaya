package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/jobs"
	"github.com/dhananjay6561/kaya/core/internal/ledger"
	"github.com/dhananjay6561/kaya/core/internal/watch"
	"github.com/dhananjay6561/kaya/core/internal/work"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var bg = context.Background()

func read(t *testing.T, s *ledger.Store, q ledger.Query) []string {
	t.Helper()
	q.Limit = 50
	found, all, err := s.Find(bg, q)
	if err != nil || all != len(found) {
		t.Fatalf("%d of %d, %v", len(found), all, err)
	}
	out := make([]string, len(found))
	for i, e := range found {
		out[len(found)-1-i] = e.Kind + ": " + e.What + " " + e.Outcome
	}
	return out
}

func TestWhatIsChangedIsRecordedWithTheChange(t *testing.T) {
	core, _ := testdb.MigratedPair(t, "kaya_core")
	book := ledger.NewStore(core)
	since, err := book.Since(bg)
	if err != nil || !since.IsZero() {
		t.Fatalf("an empty record starts %v, %v", since, err)
	}
	now := time.Now()
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}

	reminders := jobs.NewStore(core)
	at := func(d time.Duration) jobs.Job {
		return jobs.Job{Text: "Gym", Repeat: jobs.Repeat{Kind: jobs.Daily, Every: 1}, Clock: now.Add(d).In(ist).Format("15:04"), NextAt: now.Add(d)}
	}
	gym, _, err := reminders.Create(bg, at(time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, made, err := reminders.Create(bg, at(time.Hour), 0); err != nil || made {
		t.Fatalf("the same reminder was made twice, %v", err)
	}
	moved, _, err := reminders.Move(bg, gym, at(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.Exec(bg, "INSERT INTO job_runs (job_id, due_at, text) VALUES ($1, now(), 'x')", moved.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := core.Exec(bg, "UPDATE job_runs SET sent_at = now() WHERE job_id = $1", moved.ID); err != nil {
			t.Fatal(err)
		}
	}

	tasks := work.NewStore(core, ist, time.Now)
	demo, _, err := tasks.Add(bg, work.Item{Goal: "Send the demo"})
	if err != nil {
		t.Fatal(err)
	}
	left, done := "the link", work.Done
	if _, err := tasks.Change(bg, demo.ID, work.Change{Next: &left}); err != nil {
		t.Fatal(err)
	}
	waits := watch.NewStore(core, time.Now)
	hr, _, err := waits.Add(bg, watch.Wait{Kind: watch.Mail, Who: "HR", About: "interview", Until: now.Add(time.Hour), Item: demo.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := core.Exec(bg, `INSERT INTO wait_news (wait_id, kind, ref, send_at) VALUES ($1, 'came', 'x', now()), ($1, 'other', 'y', now()) ON CONFLICT DO NOTHING`, hr.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := core.Exec(bg, "UPDATE wait_news SET sent_at = now()"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := core.Exec(bg, "INSERT INTO alerts (message_id, chat_id, note) VALUES (1, 1, 'Dev needs the deck')"); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Exec(bg, "UPDATE alerts SET sent_at = now(), batch = 'x'"); err != nil {
		t.Fatal(err)
	}
	if _, stopped, err := waits.Stop(bg, hr.ID); err != nil || !stopped {
		t.Fatal(stopped, err)
	}
	if _, err := tasks.Change(bg, demo.ID, work.Change{State: &done}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"reminder_set: Gym (daily) done", "reminder_cancelled: Gym (daily) done", "reminder_set: Gym (daily) done", "reminder_sent: Gym done",
		"task_added: Send the demo done", "task_changed: Send the demo (left: the link) done",
		"watch_set: a mail from HR about interview done", "watch_told: a mail from HR about interview done", "alert_sent: Dev needs the deck done", "watch_stopped: a mail from HR about interview done", "task_done: Send the demo done",
	}
	if got := read(t, book, ledger.Query{}); !slices.Equal(got, want) {
		t.Errorf("recorded\n%q, want\n%q", got, want)
	}
	if got := read(t, book, ledger.Query{Words: []string{"DEMO", "nothing"}}); len(got) != 3 {
		t.Errorf("by a word: %q", got)
	}
	if got := read(t, book, ledger.Query{Words: []string{"dem", "he", ""}}); len(got) != 0 {
		t.Errorf("by a part of a word: %q", got)
	}
	if got := read(t, book, ledger.Query{From: now.Add(time.Hour)}); len(got) != 0 {
		t.Errorf("later than now: %q", got)
	}
	if found, all, err := book.Find(bg, ledger.Query{}); err != nil || len(found) != all || all != len(want) {
		t.Errorf("with no limit: %d of %d, %v", len(found), all, err)
	}

	if _, err := core.Exec(bg, "CREATE TEMP TABLE forged (id bigint, note text, due_at timestamptz, sent_at timestamptz)"); err != nil {
		t.Log("core cannot make a table of its own:", err)
	}
	var denied *pgconn.PgError
	for _, sql := range []string{
		"INSERT INTO ledger (kind, what, ref) VALUES ('mail_send', 'never sent', 1)", "UPDATE ledger SET outcome = 'done'", "DELETE FROM ledger",
		"SELECT ledger_alert()", "CREATE TRIGGER forged AFTER INSERT ON pg_temp.forged FOR EACH ROW EXECUTE FUNCTION ledger_alert()",
	} {
		if _, err := core.Exec(bg, sql); !errors.As(err, &denied) || denied.Code != "42501" {
			t.Errorf("core could run %q: %v", sql, err)
		}
	}
}

func TestAnActionIsRecordedAsItStands(t *testing.T) {
	core, admin := testdb.MigratedPair(t, "kaya_core")
	if _, err := admin.Exec(bg, `INSERT INTO contacts (pn) VALUES ('910000000000@s.whatsapp.net');
		INSERT INTO chats (kind, contact_id) SELECT 'direct', id FROM contacts`); err != nil {
		t.Fatal(err)
	}
	book, store := ledger.NewStore(core), actions.NewStore(core, time.Now, 10*time.Minute)
	propose := func(what string) actions.Action {
		a, err := store.Propose(bg, actions.Proposal{Kind: "send_message", TargetJID: "910000000000@s.whatsapp.net", Summary: what, Payload: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	n := 0
	decide := func(what string, yes bool) actions.Action {
		a := propose(what)
		n++
		if shown, err := store.Shown(bg, a.ID, fmt.Sprint("ASKED", n), time.Now().Add(-time.Minute)); err != nil || !shown {
			t.Fatal(shown, err)
		}
		var id int64
		if err := admin.QueryRow(bg, `INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
			SELECT c.id, $1, c.contact_id, true, now(), 'text', 'haan', 'live' FROM chats c RETURNING id`, fmt.Sprint("SAID", n)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if ok, err := store.Decide(bg, a, id, yes); err != nil || !ok {
			t.Fatal(ok, err)
		}
		return a
	}
	propose("Never shown")
	if err := store.Finish(bg, decide("Send Priya: late", true), true, "Sent."); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(bg, decide("Send Dev: hi", true), false, "WhatsApp was away"); err != nil {
		t.Fatal(err)
	}
	decide("Send Kabir: ok", true)
	decide("Send Tara: no", false)
	asked := time.Now().Add(-50 * time.Hour)
	for _, what := range []string{"Send Rahul: old", "Send Rahul: new"} {
		if _, err := store.Shown(bg, propose(what).ID, what, asked); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	found, _, err := book.Find(bg, ledger.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range found {
		if !e.WithHisAnswer || got[e.What] != "" || e.Outcome == ledger.Unanswered && e.At.Sub(asked).Abs() > time.Second {
			t.Errorf("%+v", e)
		}
		got[e.What] = e.Outcome + " " + e.Result
	}
	if _, err := admin.Exec(bg, "UPDATE pending_actions SET state = 'done', result = 'Sent.' WHERE state IN ('declined', 'failed')"); err != nil {
		t.Fatal(err)
	}
	after, _, err := book.Find(bg, ledger.Query{Limit: 50})
	if err != nil || fmt.Sprint(after) != fmt.Sprint(found) {
		t.Errorf("an ending was written over: %v, %v", after, err)
	}
	want := map[string]string{
		"Send Priya: late": "done Sent.", "Send Dev: hi": "failed WhatsApp was away", "Send Kabir: ok": "unsure ",
		"Send Tara: no": "declined ", "Send Rahul: old": "unanswered ",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("recorded %v, want %v", got, want)
	}
}

func TestOneChangeIsOneLine(t *testing.T) {
	core, _ := testdb.MigratedPair(t, "kaya_core")
	book := ledger.NewStore(core)
	now := time.Now()
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := jobs.NewStore(core).Create(bg, jobs.Job{
		Text: "Gym", Repeat: jobs.Repeat{Kind: jobs.Daily, Every: 3}, Clock: now.Add(time.Hour).In(ist).Format("15:04"), NextAt: now.Add(time.Hour),
	}, 0); err != nil {
		t.Fatal(err)
	}
	tasks := work.NewStore(core, ist, time.Now)
	deck, _, err := tasks.Add(bg, work.Item{Goal: "Send the deck"})
	if err != nil {
		t.Fatal(err)
	}
	left, goal, done := "the last slide", "Send Dev the deck", work.Done
	if _, err := tasks.Change(bg, deck.ID, work.Change{Next: &left, Due: &work.Due{At: now.Add(48 * time.Hour), HasTime: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Change(bg, deck.ID, work.Change{Goal: &goal, State: &done}); err != nil {
		t.Fatal(err)
	}
	waits := watch.NewStore(core, time.Now)
	hr, _, err := waits.Add(bg, watch.Wait{Kind: watch.Mail, Who: "HR", Until: now.Add(time.Hour)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.Exec(bg, "INSERT INTO wait_news (wait_id, kind, ref, send_at) VALUES ($1, 'came', 'x', now())", hr.ID); err != nil {
		t.Fatal(err)
	}
	for _, why := range []string{"send_refused", "stopped"} {
		if _, err := core.Exec(bg, "UPDATE wait_news SET skipped = $1, tries = tries + 1", why); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"reminder_set: Gym (every 3 days) done", "task_added: Send the deck done", "task_changed: Send the deck (left: the last slide) done", "task_done: Send Dev the deck done",
		"watch_set: a mail from HR done", "watch_untold: a mail from HR done",
	}
	if got := read(t, book, ledger.Query{}); !slices.Equal(got, want) {
		t.Errorf("recorded\n%q, want\n%q", got, want)
	}
	found, _, err := book.Find(bg, ledger.Query{Words: []string{"slide"}, Limit: 1})
	if err != nil || len(found) != 1 || found[0].Due == nil || found[0].Due.Sub(now.Add(48*time.Hour)).Abs() > time.Second {
		t.Errorf("the change has the old deadline: %+v, %v", found, err)
	}
}
