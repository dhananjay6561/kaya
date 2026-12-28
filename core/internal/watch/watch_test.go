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
	return out, false, m.err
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
	r.judge = func(_ context.Context, _ string, came []string) ([]bool, error) {
		out := make([]bool, len(came))
		for n, c := range came {
			out[n] = strings.Contains(c, "round 2")
		}
		return out, nil
	}
	clock := func() time.Time { return r.now }
	r.store = NewStore(core, clock)
	contact := r.one("SELECT contact_id_for('100000000000002@lid', '918888888880@s.whatsapp.net')")
	r.exec("UPDATE contacts SET saved_name = 'Dev' WHERE id = $1", contact)
	r.dev = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", contact)
	r.restart(clock)
	return r
}

func (r *rig) restart(clock func() time.Time) {
	r.t.Helper()
	var err error
	if r.watcher, err = NewWatcher(Options{
		DB: r.core, Channel: r.phone, Pause: r.pause, Logger: slog.New(slog.DiscardHandler), Mail: r.mail, Now: clock,
		Judge: func(ctx context.Context, w string, came []string) ([]bool, error) {
			r.judged++
			return r.judge(ctx, w, came)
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
	made, added, err := r.store.Add(bg, w)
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

func (r *rig) task(goal string) int64 {
	return r.one("INSERT INTO work_items (goal) VALUES ($1) RETURNING id", goal)
}

func TestAnExpectedMailIsToldOnceAndItsTaskIsOnlyAskedAbout(t *testing.T) {
	r := newRig(t)
	task := r.task("Nova Labs application")
	r.mail.found = []Found{{Ref: "a:0", Line: "Nova: old one", At: r.now.Add(-time.Hour)}}
	r.add(Wait{Kind: Mail, Who: "Nova Labs", Item: task})
	r.quiet(time.Second, "only a mail from before was there")
	r.mail.found = append([]Found{{Ref: "a:1", Line: "Nova Labs <hr@nova.example>\nNext steps #7", At: r.now.Add(time.Minute)}}, r.mail.found...)
	r.told(r.after(3*time.Minute), "*Mail came:* Nova Labs", "Next steps 7", fmt.Sprintf("Is \"Nova Labs application\" done now? Say so and I'll close it. (#%d)", task))
	r.quiet(3*time.Minute, "it was told already")
	if n := r.one("SELECT count(*) FROM work_items WHERE state = 'open'"); n != 1 {
		t.Error("the task was closed without a yes")
	}
	past, err := Recent(bg, r.core, r.now.Add(-time.Hour), 5)
	if err != nil || len(past) != 1 || !past[0].Unasked || !strings.Contains(past[0].Answer, "Mail came") {
		t.Errorf("in the conversation: %+v, %v", past, err)
	}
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
	r.message("round 2 is on *Friday*", false)
	r.told(r.after(30*time.Second), "*Message came:* Dev: round 2 is on Friday", "a WhatsApp message from Dev about interview")
	r.message("round 2 moved", false)
	r.quiet(30*time.Second, "the wait was over")
}

func TestEveryOneIsToldTogetherUntilStopped(t *testing.T) {
	r := newRig(t)
	w := r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Every: true})
	for n := range 12 {
		r.message(fmt.Sprintf("note %d", n), false)
	}
	r.told(r.after(30*time.Second), "*12 messages came:*", "note 9", "(2 more)")
	r.message("one more", false)
	r.told(r.after(30*time.Second), "one more")
	if _, ok, err := r.store.Stop(bg, w.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, ok, _ := r.store.Stop(bg, w.ID); ok {
		t.Error("stopped twice")
	}
	r.message("and another", false)
	r.quiet(30*time.Second, "it was stopped")
}

func TestWhatCannotBeJudgedIsNeitherLostNorAFlood(t *testing.T) {
	r := newRig(t)
	good := r.judge
	r.judge = func(context.Context, string, []string) ([]bool, error) { return nil, errors.New("rate limited") }
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "interview", Until: r.now.Add(20 * time.Minute)})
	r.add(Wait{Kind: Mail, Who: "HR"})
	r.mail.found = []Found{{Ref: "a:1", Line: "HR: round 2", At: r.now, Unsure: true}}
	r.message("round 2 is on Friday", false)
	r.quiet(30*time.Second, "the judge had just failed")
	r.quiet(30*time.Second, "the judge had just failed")
	if r.judged != 1 {
		t.Errorf("a failing judge was asked %d times in a minute", r.judged)
	}
	r.judge = good
	if got := r.after(6 * time.Minute); len(got) != 2 {
		t.Fatalf("told %q, want the message and the mail", got)
	}

	r.judge = func(context.Context, string, []string) ([]bool, error) { return nil, errors.New("rate limited") }
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, About: "salary", Until: r.now.Add(time.Minute)})
	r.message("yes", false)
	r.quiet(5*time.Minute, "its time is up but a message is not judged")
	got := r.after(11 * time.Minute)
	if len(got) != 2 || !strings.Contains(got[0], "This may be what you were waiting for:* Dev: yes") || strings.Contains(got[0], "still watching") || !strings.Contains(got[1], "I've stopped watching") {
		t.Errorf("told %q", got)
	}
}

func TestMailThatCannotBeReadIsSaidOnceADayAndNothingIsMissed(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Mail, Who: "Nova Labs", Until: r.now.Add(4 * time.Hour)})
	r.mail.err = errors.New("no network")
	r.quiet(time.Minute, "it may be back soon")
	r.mail.found = []Found{{Ref: "a:1", Line: "Nova Labs: hello", At: r.now.Add(time.Minute)}}
	found := r.mail.found
	r.mail.found = nil
	r.told(r.after(2*time.Hour), "can't read your mail right now", "a mail from Nova Labs")
	r.quiet(3*time.Hour, "it was said today, and the time is not up while mail is unread")
	r.mail.err, r.mail.found = nil, found
	r.told(r.after(3*time.Minute), "*Mail came:* Nova Labs: hello")

	r.add(Wait{Kind: Mail, Who: "Bank"})
	r.mail.err = ErrNoMail
	r.mail.found = []Found{{Ref: "b:1", Line: "Bank: statement", At: r.now.Add(time.Minute)}}
	r.now = r.now.Add(24 * time.Hour)
	got := r.after(0)
	if len(got) != 2 || !strings.Contains(got[0], "needs connecting again") || !strings.Contains(got[1], "Bank: statement") {
		t.Errorf("with one account refused and one read: %q", got)
	}
}

func TestTimeUpClosedTasksPauseAndRestart(t *testing.T) {
	r := newRig(t)
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Until: r.now.Add(time.Hour)})
	r.told(r.after(2*time.Hour), "*Nothing came:*", "a WhatsApp message from Dev")
	r.quiet(time.Hour, "that was said")

	task := r.task("Send the deck")
	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev, Item: task})
	r.exec("UPDATE work_items SET state = 'done', closed_at = now() WHERE id = $1", task)
	r.message("got it", false)
	r.quiet(time.Minute, "its task was done")
	if _, _, err := r.store.Add(bg, Wait{Kind: Mail, Who: "x", Item: task, Until: r.now.Add(time.Hour)}); !errors.Is(err, work.ErrNotOpen) {
		t.Errorf("waiting for a closed task: %v", err)
	}

	r.add(Wait{Kind: Message, Who: "Dev", Chat: r.dev})
	if _, added, err := r.store.Add(bg, Wait{Kind: Message, Who: "dev", Chat: r.dev, Until: r.now}); added || err != nil {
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
	r.told(r.after(6*time.Minute), "Dev: hello")
	if a, b := r.phone.sent[len(r.phone.sent)-1].IdempotencyKey, ":1"; !strings.HasSuffix(a, b) {
		t.Errorf("sent again under %s", a)
	}
}
