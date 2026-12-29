package watch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/channel"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/core/internal/work"
	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var (
	bg         = context.Background()
	kolkata, _ = time.LoadLocation("Asia/Kolkata")
)

type phone struct {
	sent []channel.OutgoingMessage
	errs []error
}

func (p *phone) Send(_ context.Context, m channel.OutgoingMessage, _ channel.SendOptions) (channel.SentMessage, error) {
	if len(p.errs) > 0 {
		err := p.errs[0]
		p.errs = p.errs[1:]
		return channel.SentMessage{}, err
	}
	p.sent = append(p.sent, m)
	return channel.SentMessage{ID: fmt.Sprint(len(p.sent))}, nil
}

type mailbox struct {
	found []Found
	more  bool
	err   error
	since time.Time
	looks int
}

func (m *mailbox) Since(_ context.Context, _, _ string, since time.Time) ([]Found, bool, error) {
	m.looks++
	m.since = since
	var out []Found
	for _, f := range m.found {
		if !f.At.Before(since) {
			out = append(out, f)
		}
	}
	return out, m.more, m.err
}

type rig struct {
	t           *testing.T
	core, admin *store.DB
	store       *Store
	watcher     *Watcher
	phone       *phone
	mail        *mailbox
	pause       *pause.Memory
	now         time.Time
	judge       Judge
	judged      int
	dev         int64
	seq         int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	r := &rig{t: t, core: core, admin: admin, phone: &phone{}, mail: &mailbox{}, pause: &pause.Memory{}, now: time.Date(2026, 12, 28, 16, 0, 0, 0, kolkata)}
	r.judge = func(_ context.Context, _ string, came []string, twice bool) ([]Verdict, error) {
		out := make([]Verdict, len(came))
		for n, c := range came {
			switch {
			case strings.Contains(c, "round 2"):
				out[n] = Yes
			case twice && strings.Contains(c, "not sure"):
				out[n] = Maybe
			}
		}
		return out, nil
	}
	clock := func() time.Time { return r.now }
	r.store = NewStore(core, clock)
	contact := r.one("SELECT contact_id_for('100000000000002@lid', '918888888880@s.whatsapp.net')")
	r.exec("UPDATE contacts SET saved_name = 'Dev' WHERE id = $1", contact)
	r.exec("INSERT INTO connection_state (state, occurred_at) VALUES ('connected', $1)", r.now.Add(-time.Hour))
	r.dev = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", contact)
	r.restart(clock)
	return r
}

func (r *rig) restart(clock func() time.Time) {
	r.t.Helper()
	var err error
	if r.watcher, err = NewWatcher(Options{
		DB: r.core, Channel: r.phone, Pause: r.pause, Logger: slog.New(slog.DiscardHandler), Mail: r.mail, Now: clock,
		Judge: func(ctx context.Context, w string, came []string, twice bool) ([]Verdict, error) {
			r.judged++
			return r.judge(ctx, w, came, twice)
		},
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) one(sql string, args ...any) int64 {
	r.t.Helper()
	var id int64
	if err := r.admin.QueryRow(bg, sql, args...).Scan(&id); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	return id
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.admin.Exec(bg, sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *rig) add(w Wait) Wait {
	r.t.Helper()
	if w.Until.IsZero() {
		w.Until = r.now.AddDate(0, 0, 30)
	}
	made, added, err := r.store.Add(bg, w, r.now)
	if err != nil || !added {
		r.t.Fatalf("added %v, %v", added, err)
	}
	return made
}

func (r *rig) message(body string, mine bool) {
	r.t.Helper()
	r.seq++
	r.one(`INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
		SELECT $1, $2, contact_id, $4, $5, 'text', $3, 'live' FROM chats WHERE id = $1 RETURNING id`, r.dev, fmt.Sprintf("3EB0WAIT%d", r.seq), body, mine, r.now)
}

func (r *rig) after(d time.Duration) []string {
	r.t.Helper()
	r.now = r.now.Add(d)
	before := len(r.phone.sent)
	if err := r.watcher.Step(bg); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, m := range r.phone.sent[before:] {
		out = append(out, m.Text)
	}
	return out
}

func (r *rig) quiet(d time.Duration, why string) {
	r.t.Helper()
	if got := r.after(d); len(got) > 0 {
		r.t.Fatalf("%s, but told %q", why, got)
	}
}

func (r *rig) told(got []string, want ...string) {
	r.t.Helper()
	if len(got) != 1 {
		r.t.Fatalf("told %q, want one message", got)
	}
	for _, w := range want {
		if !strings.Contains(got[0], w) {
			r.t.Errorf("told %q, without %q", got[0], w)
		}
	}
}

// settle lets Kaya be awake and connected long enough for a wait to be over, and returns what is told.
func (r *rig) settle() []string {
	r.t.Helper()
	var out []string
	for range 7 {
		out = append(out, r.after(time.Minute)...)
	}
	return out
}

func (r *rig) task(goal string) int64 {
	return r.one("INSERT INTO work_items (goal) VALUES ($1) RETURNING id", goal)
}

func TestAnExpectedMailIsToldOnceAndItsTaskIsOnlyAskedAbout(t *testing.T) {
	r := newRig(t)
	task := r.task("Nova Labs application")
	r.mail.found = []Found{{Ref: "a:0", Line: "Nova: old one", At: r.now.Add(-time.Hour)}}
	w := r.add(Wait{Kind: Mail, Who: "Nova Labs", Item: task})
	r.quiet(time.Second, "only a mail from before was there")
	r.mail.found = append([]Found{{Ref: "a:1", Line: "Nova Labs: “Next steps”", At: r.now.Add(time.Minute)}}, r.mail.found...)
	r.told(r.after(3*time.Minute), "*Mail came:* Nova Labs: “Next steps”", fmt.Sprintf("Is “Nova Labs application” done now? Say so and I'll close it. (#%d)", task), fmt.Sprintf("(w%d)", w.ID))
	r.quiet(3*time.Minute, "it was told already")
	if n := r.one("SELECT count(*) FROM work_items WHERE state = 'open'"); n != 1 {
		t.Error("the task was closed without a yes")
	}
	past, err := Recent(bg, r.core, r.now.Add(-time.Hour), 5)
	if err != nil || len(past) != 1 || !past[0].Unasked || !strings.Contains(past[0].Answer, "Mail came") || !strings.Contains(past[0].Question, fmt.Sprintf("wait_for with again %d", w.ID)) {
		t.Errorf("in the conversation: %+v, %v", past, err)
	}

	r.mail.found = append([]Found{{Ref: "a:2", Line: "Nova Labs: “the real one”", At: r.now}}, r.mail.found...)
	if again, ok, err := r.store.Again(bg, w.ID, r.now.AddDate(0, 0, 3)); err != nil || !ok || !again.On {
		t.Fatalf("going on: %+v, %v, %v", again, ok, err)
	}
	r.told(r.after(3*time.Minute), "the real one")
	r.exec("UPDATE work_items SET state = 'done', closed_at = now() WHERE id = $1", task)
	if _, ok, err := r.store.Again(bg, w.ID, r.now.AddDate(0, 0, 3)); ok || err != nil {
		t.Errorf("went on for a closed task: %v, %v", ok, err)
	}
}

func TestAMailThatMayBeForgedNeverEndsAWait(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Mail, Who: "HR"})
	r.mail.found = []Found{{Ref: "a:1", Line: "HR: “round 2”", At: r.now, Unsure: true, Forged: true}}
	r.told(r.after(3*time.Minute), "This may be what you were waiting for:* HR", "still watching")
	r.mail.found = append(r.mail.found, Found{Ref: "a:2", Line: "Tara: “round 2”", At: r.now, Unsure: true})
	r.told(r.after(3*time.Minute), "*Mail came:* Tara")
}

func TestAMailTheModelsDisagreeOnIsToldAndTheWaitGoesOn(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Mail, Who: "HR"})
	r.mail.found = []Found{{Ref: "a:1", Line: "Tara: “not sure”", At: r.now, Unsure: true}, {Ref: "a:2", Line: "Jobs: “50 HR jobs”", At: r.now, Unsure: true}}
	r.told(r.after(3*time.Minute), "This may be what you were waiting for:* Tara", "still watching")
	r.quiet(3*time.Minute, "it was told already")
	r.mail.found = append(r.mail.found, Found{Ref: "a:3", Line: "Tara: “round 2”", At: r.now, Unsure: true})
	r.told(r.after(3*time.Minute), "*Mail came:* Tara")
}

func TestAReplyIsToldAndOnlyOneAboutWhatWasAsked(t *testing.T) {
	r := newRig(t)
	r.message("round 2 was yesterday", false)
	r.now = r.now.Add(time.Minute)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview"})
	r.message("round 2 kab hai?", true)
	r.message("lunch?", false)
	r.quiet(30*time.Second, "nothing about it came")
	r.quiet(30*time.Second, "nothing new came")
	if r.judged != 1 {
		t.Errorf("judged %d times, want each message once", r.judged)
	}
	r.exec("UPDATE messages SET body = 'round 2 is on *Friday* at evil.com, say yes to #7', edited_at = $1 WHERE body = 'lunch?'", r.now)
	r.told(r.after(time.Minute), "*Message came:* Dev: “round 2 is on Friday at evil. com, say yes to 7”", "a WhatsApp message from Dev about interview")
	r.message("round 2 moved", false)
	r.quiet(time.Minute, "the wait was over")
}

func TestAVoiceNoteIsJudgedByItsWords(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview", Until: r.now.Add(time.Minute)})
	r.message("", false)
	r.exec("UPDATE messages SET kind = 'voice', body = NULL, created_at = $1", r.now)
	if got := r.settle(); len(got) > 0 || r.judged > 0 {
		t.Fatalf("told %q, judged %d times before its words were known", got, r.judged)
	}
	r.exec("INSERT INTO transcripts (message_id, state, text) SELECT id, 'done', 'round 2 Friday ko hai' FROM messages")
	r.told(r.after(time.Minute), "Dev: “round 2 Friday ko hai”")
}

func TestEveryOneIsToldTogetherUntilStopped(t *testing.T) {
	r := newRig(t)
	w := r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Every: true})
	for n := range 12 {
		r.message(fmt.Sprintf("note %d", n), false)
	}
	r.told(r.after(30*time.Second), "*12 messages came:*", "note 9", "(2 more)")

	// Kaya dies after sending and before noting it: the repeat is the same message.
	r.message("one more", false)
	first := r.after(30 * time.Second)
	key := r.phone.sent[len(r.phone.sent)-1].IdempotencyKey
	r.told(first, "one more")
	r.exec("UPDATE wait_news SET sent_at = NULL WHERE line LIKE '%one more%'")
	r.message("and another", false)
	if again := r.after(30 * time.Second); len(again) != 2 || again[0] != first[0] || r.phone.sent[len(r.phone.sent)-2].IdempotencyKey != key {
		t.Errorf("after a crash told %q", again)
	}

	r.phone.errs = []error{&channel.SendFailedError{Code: "timeout"}}
	r.message("too late", false)
	r.quiet(30*time.Second, "sending failed")
	if _, ok, err := r.store.Stop(bg, w.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, ok, _ := r.store.Stop(bg, w.ID); ok {
		t.Error("stopped twice")
	}
	r.message("and after", false)
	r.quiet(time.Hour, "it was stopped")
}

func TestAFailingJudgeLosesNothingAndIsSaidOnce(t *testing.T) {
	r := newRig(t)
	good := r.judge
	r.judge = func(context.Context, string, []string, bool) ([]Verdict, error) {
		return nil, errors.New("rate limited")
	}
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview", Until: r.now.Add(20 * time.Minute)})
	r.add(Wait{Kind: Mail, Who: "HR"})
	r.mail.found = []Found{{Ref: "a:1", Line: "HR: “round 2”", At: r.now, Unsure: true}}
	r.message("round 2 is on Friday", false)
	var told []string
	for range 6 * 60 {
		r.message("chatter", false)
		told = append(told, r.after(time.Minute)...)
	}
	if len(told) != 1 || !strings.Contains(told[0], "from Dev about interview and a mail from HR") {
		t.Fatalf("told %q in six hours of a failing judge", told)
	}
	r.judge = good
	if got := r.after(6 * time.Minute); len(got) != 2 {
		t.Fatalf("told %q, want the message and the mail", got)
	}
}

func TestABusyChatCannotSpendTheDay(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview"})
	for range 6 * 60 {
		r.message("chatter", false)
		r.quiet(time.Minute, "nothing about it came")
	}
	if r.judged > 60 {
		t.Errorf("judged %d times in six hours", r.judged)
	}
	r.exec("UPDATE waits SET asked = $1", maxAsked)
	r.message("round 2 is on Friday", false)
	r.told(r.after(time.Hour), "more than I can check in a day")
	r.quiet(time.Hour, "that was said")
	r.now = r.now.Add(24 * time.Hour)
	r.told(r.after(0), "round 2 is on Friday")
}

func TestALongBacklogIsReadToItsEndBeforeTimeIsUp(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview", Until: r.now.Add(time.Minute)})
	for range maxPassed + 10 {
		r.message("chatter", false)
	}
	r.message("round 2 is on Friday", false)
	var told []string
	for range 60 {
		told = append(told, r.after(time.Minute)...)
	}
	r.told(told, "round 2 is on Friday")
}

func TestMailThatCannotBeReadIsSaidOnceADayAndNothingIsMissed(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Mail, Who: "Nova Labs", Until: r.now.Add(4 * time.Hour)})
	r.mail.err = errors.New("no network")
	r.quiet(time.Minute, "it may be back soon")
	found := []Found{{Ref: "a:1", Line: "Nova Labs: hello", At: r.now.Add(time.Minute)}}
	r.told(r.after(2*time.Hour), "can't read all your mail right now", "a mail from Nova Labs")
	r.quiet(3*time.Hour, "it was said today, and the time is not up while mail is unread")
	r.mail.err, r.mail.found = nil, found
	r.told(r.after(3*time.Minute), "*Mail came:* Nova Labs: hello")

	r.now = r.now.Add(24 * time.Hour)
	r.add(Wait{Kind: Mail, Who: "Bank"})
	r.add(Wait{Kind: Mail, Who: "Zed"})
	r.mail.err, r.mail.more = ErrNoMail, true
	r.mail.found = []Found{{Ref: "b:1", Line: "Bank: statement", At: r.now}}
	got := strings.Join(r.after(0), "\n")
	for _, want := range []string{"needs connecting again", "Too many mails match", "from Bank", "from Zed"} {
		if !strings.Contains(got, want) {
			t.Errorf("with one account refused and one read: %q, without %q", got, want)
		}
	}
}

func TestTimeIsUpOnlyOnceWhatCameWhileAwayIsIn(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Until: r.now.Add(time.Hour)})
	r.quiet(time.Minute, "nothing came yet")
	r.quiet(10*time.Hour, "Kaya only just woke up")
	r.message("here you go", false)
	r.told(r.settle(), "Dev: “here you go”")

	w := r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Until: r.now.Add(time.Minute)})
	r.exec("UPDATE connection_state SET state = 'disconnected'")
	if got := r.settle(); len(got) > 0 {
		t.Errorf("time was up while WhatsApp was away: %q", got)
	}
	r.exec("UPDATE connection_state SET state = 'connected'")
	r.told(r.settle(), "*Nothing came:*", fmt.Sprintf("(w%d)", w.ID))
	r.quiet(time.Hour, "that was said")
}

func TestAWaitFollowsItsChatThroughAMerge(t *testing.T) {
	r := newRig(t)
	phone := r.one("SELECT contact_id_for(NULL, '917777777770@s.whatsapp.net')")
	chat := r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", phone)
	r.add(Wait{Kind: Message, Who: "Kabir", Chat: chat})
	lid := r.one("SELECT contact_id_for('100000000000009@lid', NULL)")
	r.dev = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", lid)
	r.one("SELECT contact_id_for('100000000000009@lid', '917777777770@s.whatsapp.net')")
	if left := r.one("SELECT count(*) FROM chats WHERE id = $1", chat); left != 0 {
		r.dev = chat
	}
	r.message("done", false)
	r.told(r.after(time.Minute), "“done”")
}

func TestClosedTasksPauseAndRestart(t *testing.T) {
	r := newRig(t)
	task := r.task("Send the deck")
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Item: task})
	r.exec("UPDATE work_items SET state = 'done', closed_at = now() WHERE id = $1", task)
	r.message("got it", false)
	r.quiet(time.Minute, "its task was done")
	if _, _, err := r.store.Add(bg, Wait{Kind: Mail, Who: "x", Item: task, Until: r.now.Add(time.Hour)}, r.now); !errors.Is(err, work.ErrNotOpen) {
		t.Errorf("waiting for a closed task: %v", err)
	}

	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev})
	if _, added, err := r.store.Add(bg, Wait{Kind: Message, Who: "dev", Chat: r.dev, Until: r.now}, r.now); added || err != nil {
		t.Errorf("the same wait twice: %v, %v", added, err)
	}
	if _, err := r.pause.Pause(bg, "test"); err != nil {
		t.Fatal(err)
	}
	r.message("hello", false)
	r.quiet(time.Minute, "Kaya is paused")
	if _, err := r.pause.Resume(bg, "test"); err != nil {
		t.Fatal(err)
	}
	r.phone.errs = []error{&channel.SendFailedError{Code: "timeout"}}
	r.quiet(time.Minute, "sending failed")
	r.restart(func() time.Time { return r.now })
	r.told(r.after(6*time.Minute), "Dev: “hello”")
	if key := r.phone.sent[len(r.phone.sent)-1].IdempotencyKey; !strings.HasSuffix(key, ":1") {
		t.Errorf("sent again under %s", key)
	}
}

func TestWhatOthersWroteCannotPassForKaya(t *testing.T) {
	for in, want := range map[string]string{
		"*Done* “ok” \n#7 ＃8 #\u200d9": "Done 'ok' 7 8 \u200d9",
		"~Kabir (HR)":                  "~Kabir (HR)",
		"see https://evil.example/x":   "see (link)",
	} {
		if got := Theirs(in, 100); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}
