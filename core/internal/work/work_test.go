package work

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/channel"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var (
	bg         = context.Background()
	kolkata, _ = time.LoadLocation("Asia/Kolkata")
)

// phone records what was sent under each key, failing the next sends with errs.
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

type rig struct {
	t           *testing.T
	core, admin *store.DB
	store       *Store
	chaser      *Chaser
	phone       *phone
	pause       *pause.Memory
	now         time.Time
	dev, mom    int64
	seq         int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	r := &rig{t: t, core: core, admin: admin, phone: &phone{}, pause: &pause.Memory{}, now: time.Date(2026, 12, 24, 16, 0, 0, 0, kolkata)}
	clock := func() time.Time { return r.now }
	r.store = NewStore(core, kolkata, clock)
	var err error
	if r.chaser, err = NewChaser(Options{DB: core, Channel: r.phone, Pause: r.pause, Logger: slog.New(slog.DiscardHandler), Zone: kolkata, Now: clock}); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"Dev", "Mom"} {
		contact := r.one("SELECT contact_id_for($1, $2)", fmt.Sprintf("10000000000000%d@lid", i+2), fmt.Sprintf("91888888888%d@s.whatsapp.net", i))
		r.exec("UPDATE contacts SET saved_name = $2 WHERE id = $1", contact, name)
		chat := r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", contact)
		if i == 0 {
			r.dev = chat
		} else {
			r.mom = chat
		}
	}
	return r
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

// message stores a message in chat and its row in tasks, and returns its id.
func (r *rig) message(chat int64, title string) int64 {
	r.t.Helper()
	r.seq++
	id := r.one(`INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
		SELECT $1, $2, contact_id, false, now(), 'text', $3, 'live' FROM chats WHERE id = $1 RETURNING id`, chat, fmt.Sprintf("3EB0MSG%d", r.seq), title)
	r.exec("INSERT INTO tasks (message_id, chat_id, kind, title) VALUES ($1, $2, 'task', $3)", id, chat, title)
	return id
}

// row is the id of a message's row in tasks.
func (r *rig) row(message int64) int64 {
	return r.one("SELECT coalesce((SELECT id FROM tasks WHERE message_id = $1), 0)", message)
}

func (r *rig) take(message, chat int64, goal string, due Due) string {
	r.t.Helper()
	var outcome string
	if err := r.core.InTx(bg, func(tx pgx.Tx) error {
		var err error
		outcome, err = Take(bg, tx, Heard{MessageID: message, ChatID: chat, Inbox: r.row(message), Goal: goal, Due: due}, r.now, kolkata)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return outcome
}

// at moves the clock to a time and returns what the chaser then sends.
func (r *rig) at(now time.Time) []string {
	r.t.Helper()
	r.now = now
	before := len(r.phone.sent)
	if err := r.chaser.Step(bg); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, m := range r.phone.sent[before:] {
		out = append(out, m.Text)
	}
	return out
}

func (r *rig) open() []string {
	r.t.Helper()
	items, err := r.store.Open(bg, 50)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, i := range items {
		out = append(out, Describe(i, kolkata, r.now))
	}
	return out
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n--\n") != strings.Join(want, "\n--\n") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func ist(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, kolkata)
}

func timed(day, hour, minute int) *Due { return &Due{At: ist(day, hour, minute), HasTime: true} }

func TestChasesComeADayAndHoursBefore(t *testing.T) {
	now := ist(24, 16, 0)
	for _, c := range []struct {
		name string
		due  Due
		want []time.Time
	}{
		{"a time days away", *timed(28, 20, 0), []time.Time{ist(27, 20, 0), ist(28, 17, 0)}},
		{"tomorrow night", *timed(25, 23, 59), []time.Time{ist(24, 23, 59), ist(25, 20, 59)}},
		{"a day before that is too soon", *timed(25, 16, 30), []time.Time{ist(25, 13, 30)}},
		{"two hours away", *timed(24, 18, 0), []time.Time{ist(24, 17, 0)}},
		{"too close to chase", *timed(24, 16, 20), nil},
		{"past", *timed(24, 15, 0), nil},
		{"a day", Due{At: ist(28, 0, 0)}, []time.Time{ist(27, 10, 0), ist(28, 18, 0)}},
		{"today", Due{At: ist(24, 0, 0)}, []time.Time{ist(24, 18, 0)}},
	} {
		got := Chases(c.due, now, kolkata)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v", c.name, got)
			continue
		}
		for i := range got {
			if !got[i].Equal(c.want[i]) {
				t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			}
		}
	}
	if got := Chases(Due{At: ist(24, 0, 0)}, ist(24, 22, 0), kolkata); len(got) != 1 || !got[0].Equal(ist(24, 23, 0)) {
		t.Errorf("late on the day: got %v", got)
	}
}

func TestATaskIsChasedUntilItIsDone(t *testing.T) {
	r := newRig(t)
	item, added, err := r.store.Add(bg, Item{Goal: "Round 2: repo  and\ndemo link", Due: timed(25, 23, 59), Links: []Link{ChatLink(r.dev), {Kind: Mail, Ref: "18ab34"}}})
	if err != nil || !added || item.ID != 1 {
		t.Fatalf("%+v %v %v", item, added, err)
	}
	if _, added, err := r.store.Add(bg, Item{Goal: "round 2: Repo and demo link", Due: timed(25, 23, 59)}); err != nil || added {
		t.Fatalf("added twice: %v %v", added, err)
	}
	same(t, r.open(), "#1 Round 2: repo and demo link | due Fri 25 Dec, 23:59 | chat Dev | mail id 18ab34")
	for goal, want := range map[string]int{"round 2": 1, "Round 2 repo": 1, "round 2 ki deadline": 1, "pay the electricity bill": 0} {
		if like, err := r.store.Like(bg, goal); err != nil || len(like) != want {
			t.Errorf("%s: like %v, %v", goal, like, err)
		}
	}
	same(t, r.at(ist(24, 23, 58)))
	same(t, r.at(ist(24, 23, 59)), "*Due tomorrow, Fri 25 Dec, 23:59:* Round 2: repo and demo link\nTell me when it's done or something changed. (#1)")
	same(t, r.at(ist(25, 0, 5)))
	left := "demo link"
	if _, err := r.store.Change(bg, 1, Change{Next: &left}); err != nil {
		t.Fatal(err)
	}
	same(t, r.at(ist(25, 20, 59)), "*Due in 3h, Fri 25 Dec, 23:59:* Round 2: repo and demo link\nStill left: demo link\nTell me when it's done or something changed. (#1)")
	done := Done
	if _, err := r.store.Change(bg, 1, Change{Due: timed(27, 12, 0)}); err != nil {
		t.Fatal(err)
	}
	if item, err := r.store.Change(bg, 1, Change{State: &done}); err != nil || item.State != Done {
		t.Fatalf("%+v %v", item, err)
	}
	same(t, r.at(ist(27, 9, 0)))
	same(t, r.open())
	if _, err := r.store.Change(bg, 1, Change{Next: &left}); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("a closed task changed: %v", err)
	}
	recent, err := Recent(bg, r.core, ist(24, 0, 0), 5)
	if err != nil || len(recent) != 2 || !recent[0].Unasked || !strings.HasPrefix(recent[1].Answer, "*Due in 3h") {
		t.Fatalf("%+v %v", recent, err)
	}
}

func TestATaskHeardInAChatIsToldOnceAndChased(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Send Dev the demo link")
	if got := r.take(m, r.dev, "Send Dev the demo link", *timed(26, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	same(t, r.at(r.now), "*New task from Dev:* Send Dev the demo link\nDue Sat 26 Dec, 18:00. I'll chase you before that; say \"drop it\" if it isn't one. (#1)")
	same(t, r.at(r.now.Add(time.Minute)))
	if got := r.take(m, r.dev, "Send Dev the demo link", *timed(26, 18, 0)); got != Same {
		t.Fatal(got)
	}
	if got := r.take(r.message(r.mom, "Send Dev the demo link"), r.mom, "Send Dev the demo link", *timed(26, 20, 0)); got != Same {
		t.Fatalf("another chat's repeat for the same day: %s", got)
	}
	if got := r.take(m, r.dev, "Send Dev the demo link", *timed(27, 18, 0)); got != Moved {
		t.Fatal(got)
	}
	same(t, r.at(r.now.Add(time.Minute)), "*Deadline moved from Dev:* Send Dev the demo link\nNow due Sun 27 Dec, 18:00. (#1)")
	same(t, r.at(ist(25, 18, 30)))
	if got := r.at(ist(26, 18, 0)); len(got) != 1 || !strings.HasPrefix(got[0], "*Due tomorrow, Sun 27 Dec, 18:00:* Send Dev the demo link (from Dev)") {
		t.Fatalf("got %q", got)
	}
	if _, err := r.store.Change(bg, 1, Change{Due: timed(28, 18, 0)}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(m, r.dev, "Send Dev the demo link", *timed(30, 18, 0)); got != Same {
		t.Fatalf("a message moved the deadline DJ set: %s", got)
	}
	dropped := Dropped
	if _, err := r.store.Change(bg, 1, Change{State: &dropped}); err != nil {
		t.Fatal(err)
	}
	if n := r.one("SELECT count(*) FROM tasks WHERE state = 'open' AND chat_id = $1", r.dev); n != 0 {
		t.Fatal("the inbox task stayed open")
	}
	again := r.message(r.dev, "Send Dev the demo link")
	if got := r.take(again, r.dev, "Send the demo link to Dev", *timed(28, 20, 0)); got != Same {
		t.Fatalf("a dropped task came back: %s", got)
	}
}

func TestClosingTheInboxTaskClosesTheCarriedOne(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Pay the rent")
	r.take(m, r.dev, "Pay the rent", *timed(28, 18, 0))
	if err := r.core.InTx(bg, func(tx pgx.Tx) error { return CloseFrom(bg, tx, []int64{r.row(m)}) }); err != nil {
		t.Fatal(err)
	}
	same(t, r.open())
	same(t, r.at(ist(27, 18, 0)))
}

func TestMessagesCannotFloodDJ(t *testing.T) {
	r := newRig(t)
	things := []string{"Book the hall", "Order forty chairs", "Print name badges", "Call the caterer", "Hire a photographer", "Design the poster"}
	taken := 0
	for _, thing := range things {
		switch got := r.take(r.message(r.dev, thing), r.dev, thing, *timed(28, 18, 0)); got {
		case Taken:
			taken++
		case TooMany:
		default:
			t.Fatalf("%s: %s", thing, got)
		}
	}
	if taken != maxHeardAChat {
		t.Fatalf("%d taken up from one chat", taken)
	}
	if got := r.take(r.message(r.mom, "Buy sweets"), r.mom, "Buy sweets", *timed(28, 18, 0)); got != Taken {
		t.Fatalf("another chat: %s", got)
	}
}

func TestWhatNoLongerMattersIsNotSent(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Send the invoice")
	r.take(m, r.dev, "Send the invoice", *timed(28, 18, 0))
	r.exec("UPDATE messages SET deleted_at = now(), body = NULL WHERE id = $1", m)
	same(t, r.at(r.now))
	same(t, r.open())

	r.take(r.message(r.mom, "Buy the cake"), r.mom, "Buy the cake", *timed(28, 18, 0))
	r.exec("UPDATE alerting SET enabled = false")
	same(t, r.at(r.now))
	if _, _, err := r.store.Add(bg, Item{Goal: "File the form", Due: timed(25, 18, 0)}); err != nil {
		t.Fatal(err)
	}
	if got := r.at(ist(24, 18, 0)); len(got) != 1 || !strings.Contains(got[0], "File the form") {
		t.Fatalf("a task DJ asked for was not chased with alerts off: %q", got)
	}
	r.exec("UPDATE alerting SET enabled = true")
	if _, err := r.pause.Pause(bg, "3EB0PAUSE"); err != nil {
		t.Fatal(err)
	}
	same(t, r.at(r.now))
}

func TestAwayPastTheDeadline(t *testing.T) {
	r := newRig(t)
	for _, goal := range []string{"Submit the essay", "Renew the pass"} {
		due := timed(25, 18, 0)
		if goal == "Renew the pass" {
			due = timed(27, 18, 0)
		}
		if _, _, err := r.store.Add(bg, Item{Goal: goal, Due: due}); err != nil {
			t.Fatal(err)
		}
	}
	got := r.at(ist(27, 20, 0))
	same(t, got, "*Was due Sun 27 Dec, 18:00:* Renew the pass\nTell me when it's done or something changed. (#2)")
	same(t, r.at(ist(27, 20, 1)))
	if open := r.open(); !strings.Contains(open[1], "OVERDUE, was due Fri 25 Dec, 18:00") {
		t.Fatalf("got %q", open)
	}
}

func TestAFailedSendIsTriedAgainUnderANewKey(t *testing.T) {
	r := newRig(t)
	if _, _, err := r.store.Add(bg, Item{Goal: "Submit the essay", Due: timed(28, 18, 0), WaitsOn: Kaya}); err != nil {
		t.Fatal(err)
	}
	away := errors.New("db away")
	r.phone.errs = []error{&channel.SendFailedError{Code: "not_connected"}, away}
	same(t, r.at(ist(27, 18, 0)))
	same(t, r.at(ist(27, 18, 4)))
	r.now = ist(27, 18, 5)
	if err := r.chaser.Step(bg); !errors.Is(err, away) {
		t.Fatalf("err = %v", err)
	}
	if got := r.at(ist(27, 18, 6)); len(got) != 1 || !strings.Contains(got[0], "This one is on me.") {
		t.Fatalf("got %q", got)
	}
	if key := r.phone.sent[0].IdempotencyKey; !strings.HasSuffix(key, ":1") {
		t.Fatalf("key %q", key)
	}
	r.phone.errs = nil
	for range maxTries {
		r.phone.errs = append(r.phone.errs, &channel.SendFailedError{Code: "not_connected"})
	}
	for i := range 40 {
		same(t, r.at(ist(28, 15, 0).Add(time.Duration(i)*time.Hour)))
	}
	if n := r.one("SELECT count(*) FROM work_messages WHERE skipped = 'send_not_connected'"); n != 1 {
		t.Fatalf("%d given up", n)
	}
}

func (r *rig) withdraw(message int64) {
	r.t.Helper()
	if err := r.core.InTx(bg, func(tx pgx.Tx) error { return Withdraw(bg, tx, message, r.now) }); err != nil {
		r.t.Fatal(err)
	}
}

func TestAnotherChatNeitherTakesOverATaskNorHidesIt(t *testing.T) {
	r := newRig(t)
	report := "Submit the project report"
	if got := r.take(r.message(r.mom, report), r.mom, report, *timed(28, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	if got := r.take(r.message(r.dev, report), r.dev, report, *timed(26, 18, 0)); got != Taken {
		t.Fatalf("Dev's own deadline: %s", got)
	}
	same(t, r.open(), "#2 Submit the project report | due Sat 26 Dec, 18:00 | from Dev", "#1 Submit the project report | due Mon 28 Dec, 18:00 | from Mom")
	dropped := Dropped
	if _, err := r.store.Change(bg, 1, Change{State: &dropped}); err != nil {
		t.Fatal(err)
	}
	if n := r.one("SELECT count(*) FROM tasks WHERE state = 'open' AND chat_id = $1", r.dev); n != 1 {
		t.Fatal("dropping one chat's task closed another's")
	}
	if got := r.take(r.message(r.dev, "Pay the hall"), r.dev, "Pay the hall", *timed(28, 18, 0)); got != Taken {
		t.Fatal(got)
	}
	if _, err := r.store.Change(bg, 3, Change{State: &dropped}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(r.message(r.mom, "Pay the hall"), r.mom, "Pay the hall", *timed(28, 20, 0)); got != Taken {
		t.Fatalf("what DJ dropped from one chat hid another's: %s", got)
	}
}

func TestAnEditedMessageChangesItsTask(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Send Dev the deck")
	r.take(m, r.dev, "Send Dev the deck", *timed(26, 18, 0))
	r.at(r.now)
	if got := r.take(m, r.dev, "Book the hotel in Goa", *timed(27, 18, 0)); got != Changed {
		t.Fatal(got)
	}
	same(t, r.at(r.now), "*Dev changed this task:* Book the hotel in Goa\nDue Sun 27 Dec, 18:00. Say \"drop it\" if it isn't one. (#1)")
	r.withdraw(m)
	same(t, r.at(r.now), "*Dev edited the message this came from:* Book the hotel in Goa\nStill to do? Say \"drop it\" if not. (#1)")
	if len(r.open()) != 1 {
		t.Fatal("an edit closed a task DJ knew of")
	}
	left := "only the payment"
	if _, err := r.store.Change(bg, 1, Change{Next: &left}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(m, r.dev, "Water the plants daily", *timed(29, 18, 0)); got != Taken {
		t.Fatalf("an edit into another job after DJ worked on the first: %s", got)
	}
	r.at(r.now)
	same(t, r.open(), "#1 Book the hotel in Goa | left: only the payment | due Sun 27 Dec, 18:00 | from Dev", "#2 Water the plants daily | due Tue 29 Dec, 18:00 | from Dev")
	quiet := r.message(r.mom, "Buy the cake")
	r.take(quiet, r.mom, "Buy the cake", *timed(28, 18, 0))
	r.withdraw(quiet)
	same(t, r.at(r.now))
	if len(r.open()) != 2 {
		t.Fatal("a task taken back before DJ heard of it stayed")
	}
}

func TestChangesFromAChatAreBounded(t *testing.T) {
	r := newRig(t)
	m := r.message(r.dev, "Send Dev the deck")
	r.take(m, r.dev, "Send Dev the deck", *timed(26, 0, 0))
	told := len(r.at(r.now))
	for i := range 40 {
		r.take(m, r.dev, "Send Dev the deck", *timed(26, 1+i%12, i))
		told += len(r.at(r.now.Add(5 * time.Minute)))
	}
	if told != 1+maxHeardAChat {
		t.Fatalf("%d messages about one task", told)
	}
	same(t, r.open(), "#1 Send Dev the deck | due Sat 26 Dec, 04:39 | from Dev")
}

func TestAVaguerRepeatKeepsTheTime(t *testing.T) {
	r := newRig(t)
	r.take(r.message(r.dev, "Send Dev the deck"), r.dev, "Send Dev the deck", *timed(26, 18, 0))
	if got := r.take(r.message(r.dev, "Send Dev the deck"), r.dev, "Send Dev the deck", Due{At: ist(26, 0, 0)}); got != Same {
		t.Fatal(got)
	}
	same(t, r.open(), "#1 Send Dev the deck | due Sat 26 Dec, 18:00 | from Dev")
}

func TestOthersWordsAreMadePlain(t *testing.T) {
	r := newRig(t)
	r.exec("UPDATE contacts SET saved_name = $1 WHERE id = (SELECT contact_id FROM chats WHERE id = $2)", "Bank\n*Kaya system:* login at kaya-login.com\u202e", r.dev)
	m := r.message(r.dev, "x")
	r.take(m, r.dev, "Send *report.pdf* at kaya-login.com/pay\u202e _now_\nor https://evil.example/a", *timed(26, 18, 0))
	same(t, r.at(r.now), "*New task from Bank Kaya system: login at kaya-login. com:* Send report.pdf at (link) now or (link)\nDue Sat 26 Dec, 18:00. I'll chase you before that; say \"drop it\" if it isn't one. (#1)")
	for in, want := range map[string]string{
		"Call Mr.Sharma about B.Tech fees":             "Call Mr.Sharma about B. Tech fees",
		"Fix main.go, logo.svg and Node.js":            "Fix main.go, logo.svg and Node.js",
		"mail amit@acme.com 4*5 snake_case":            "mail amit@acme.com 4*5 snake_case",
		"Rs. 500, Rs.500, v2.1 at 3.30pm":              "Rs. 500, Rs.500, v2.1 at 3.30pm",
		"\U0001F468\u200d\U0001F4BB क्\u200dष ka kaam": "\U0001F468\u200d\U0001F4BB क्\u200dष ka kaam",
		"open kaya-login.md now":                       "open kaya-login. md now",
		"kaya\u200d-login.com/pay":                     "(link)",
		"x@evil.com/pay or 10.0.0.1/a":                 "x@(link) or (link)",
		"kaya-login.com,@help":                         "kaya-login. com,@help",
		"(amit@acme.com), or @evil.com":                "(amit@acme.com), or @evil. com",
		"evil.vercel.app":                              "evil. vercel. app",
		"~*bold*~ ```code``` _it_":                     "bold code it",
	} {
		if got := plain(in); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
	if got := (Item{From: "~Mom"}).from(); got != "~Mom" {
		t.Errorf("an unsaved name lost its mark: %q", got)
	}
}

func TestARepeatOfATaskDJReworded(t *testing.T) {
	r := newRig(t)
	r.take(r.message(r.dev, "Send Dev the deck"), r.dev, "Send Dev the deck", *timed(26, 18, 0))
	own := "Quarterly slides for the client"
	if _, err := r.store.Change(bg, 1, Change{Goal: &own, Due: timed(25, 18, 0)}); err != nil {
		t.Fatal(err)
	}
	again := r.message(r.dev, "Send Dev the deck")
	if got := r.take(again, r.dev, "Send Dev the deck", *timed(27, 18, 0)); got != Same {
		t.Fatalf("it came back: %s", got)
	}
	same(t, r.open(), "#1 Quarterly slides for the client | due Fri 25 Dec, 18:00 | from Dev")
	if n := r.one("SELECT count(*) FROM tasks WHERE due_at = $1", ist(25, 18, 0)); n != 2 {
		t.Fatalf("%d rows in tasks have DJ's deadline", n)
	}
}

func TestOldTasksDoNotHideWhatIsDueNow(t *testing.T) {
	r := newRig(t)
	r.now = ist(1, 9, 0)
	for i := range 15 {
		if _, _, err := r.store.Add(bg, Item{Goal: fmt.Sprintf("Old thing %d", i), Due: timed(2, 9, i)}); err != nil {
			t.Fatal(err)
		}
	}
	r.now = ist(24, 9, 0)
	if _, _, err := r.store.Add(bg, Item{Goal: "File the form", Due: timed(24, 18, 0)}); err != nil {
		t.Fatal(err)
	}
	if goals, err := r.store.Goals(bg, 8); err != nil || goals[0] != "File the form" {
		t.Fatalf("%q %v", goals, err)
	}
}

func TestALongGoalIsCutToFit(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("a long goal ", 60)
	if _, _, err := r.store.Add(bg, Item{Goal: long, Next: long}); err != nil {
		t.Fatal(err)
	}
}
