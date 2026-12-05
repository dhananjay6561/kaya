package style

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var bg = context.Background()

type rig struct {
	t                 *testing.T
	admin             *store.DB
	core              *store.DB
	me, self, friends int64
	seq               int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	r := &rig{t: t, core: core, admin: admin}
	r.me = r.one("SELECT contact_id_for(NULL, '919999999999@s.whatsapp.net')")
	r.self = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", r.me)
	r.friends = r.one("INSERT INTO chats (kind, jid) VALUES ('group', '120363000000000001@g.us') RETURNING id")
	r.exec("INSERT INTO connection_state (state, own_jid, occurred_at) VALUES ('connected', '919999999999@s.whatsapp.net', now())")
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

// say stores a message in chat and returns its id and WhatsApp id.
func (r *rig) say(chat int64, fromMe bool, body string) (int64, string) {
	r.t.Helper()
	r.seq++
	waID := fmt.Sprintf("3EB0STYLE%04d", r.seq)
	id := r.one(`INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
		VALUES ($1, $2, $3, $4, $5, 'text', $6, 'live') RETURNING id`,
		chat, waID, r.me, fromMe, time.Now().Add(time.Duration(r.seq)*time.Second-time.Hour), body)
	return id, waID
}

// sentByKaya marks a message as one Kaya asked the gateway to send.
func (r *rig) sentByKaya(waID string) {
	r.t.Helper()
	r.exec(`WITH x AS (SELECT gen_random_uuid() AS id, date_trunc('second', now() + interval '1 hour') AS at)
		INSERT INTO send_requests (id, payload, expires_at, state, wa_id, finished_at)
		SELECT id, jsonb_build_object('id', id::text, 'expires_at', to_char(at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')),
		       at, 'sent', $1, now() FROM x`, waID)
}

func TestReadMeasuresOnlyWhatTheOwnerTyped(t *testing.T) {
	r := newRig(t)
	for range 60 {
		r.say(r.friends, true, "haan kal aata hu")
	}
	r.say(r.friends, false, "Someone Else Writes Like This.")
	_, drafted := r.say(r.friends, true, "Kaya Drafted This For Them.")
	r.sentByKaya(drafted)
	question, _ := r.say(r.self, true, "kal backend interview hai, kaise prepare karu?")
	_, answer := r.say(r.self, true, "Here Is A Long Answer — With Dashes.")
	r.sentByKaya(answer)
	r.exec("INSERT INTO exchanges (question_message_id, answer_wa_id) VALUES ($1, $2)", question, answer)
	r.say(r.self, true, "A Note They Never Asked Kaya About.")
	forwarded, _ := r.say(r.friends, true, "Forwarded News — With A Dash.")
	r.exec("UPDATE messages SET forwarded = true WHERE id = $1", forwarded)
	r.say(r.friends, true, "Sent By Kaya Long Ago — Its Request Is Gone.")
	r.exec(`INSERT INTO pending_actions (kind, target_jid, summary, payload, state, expires_at, shown_at, shown_wa_id, decided_at, decided_by)
		VALUES ('send_message', '120363000000000001@g.us', 'Send', '{"text": "Sent By Kaya Long Ago — Its Request Is Gone."}', 'done',
		        now() + interval '10 minutes', now(), '3EB0SHOWN', now(), 1)`)
	command, _ := r.say(r.self, true, "/status")
	r.exec("INSERT INTO exchanges (question_message_id, answer_wa_id) VALUES ($1, '3EB0SLASHANSWER')", command)

	p, err := Read(bg, r.core)
	if err != nil {
		t.Fatal(err)
	}
	if p.Messages != 61 || p.Marks['—'] != 0 {
		t.Fatalf("measured %d messages, dashes %d; want their 60 plus their question to Kaya", p.Messages, p.Marks['—'])
	}
	if !slices.Equal(p.Samples, []string{"kal backend interview hai, kaise prepare karu?"}) {
		t.Fatalf("samples %q", p.Samples)
	}
}

func TestLearnerMeasuresAgainOnlyAfterAWhile(t *testing.T) {
	r := newRig(t)
	for range 60 {
		r.say(r.friends, true, "haan")
	}
	now := time.Now()
	l := NewLearner(r.core)
	l.now = func() time.Time { return now }
	first, err := l.Profile(bg)
	if err != nil || first.Messages != 60 {
		t.Fatalf("got %d, %v", first.Messages, err)
	}
	r.say(r.friends, true, "aur ek")
	if again, _ := l.Profile(bg); again.Messages != 60 {
		t.Fatalf("measured again too soon: %d", again.Messages)
	}
	now = now.Add(refresh)
	if later, _ := l.Profile(bg); later.Messages != 61 {
		t.Fatalf("did not measure again after %s: %d", refresh, later.Messages)
	}
}

func TestReadIsEmptyUntilTheOwnersChatIsKnown(t *testing.T) {
	r := newRig(t)
	for range 60 {
		r.say(r.self, true, "Kaya Wrote This — Long Ago.")
	}
	r.exec("DELETE FROM connection_state")
	p, err := Read(bg, r.core)
	if err != nil || p.Messages != 0 {
		t.Fatalf("got %d messages, %v", p.Messages, err)
	}
}
