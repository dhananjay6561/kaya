package style

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/kit/store"
)

const (
	// measured is how many of the owner's latest messages a profile is measured from.
	measured = 500
	// sampled is how many of their questions to Kaya go along as samples.
	sampled = 4
	// refresh is how long a profile is used before it is measured again.
	refresh = 6 * time.Hour
)

// ownerSQL is the owner's own typing: text they wrote themselves (never forwarded) in other chats,
// leaving out what Kaya sent for them, and the questions they asked Kaya in their own chat, slash
// commands aside. Kaya's sends are known by their request for a week and by the confirmed action
// that carried their text for good; her answers, notices and alerts in the owner's chat never count.
const ownerSQL = `
SELECT m.body FROM messages m
WHERE m.from_me AND m.kind = 'text' AND NOT m.forwarded AND m.deleted_at IS NULL
  AND btrim(coalesce(m.body, '')) <> '' AND m.body !~ '^\s*/'
  AND m.sent_at > now() - interval '90 days'
  AND NOT EXISTS (SELECT 1 FROM send_requests r WHERE r.wa_id = m.wa_id)
  AND NOT EXISTS (SELECT 1 FROM pending_actions pa
                  WHERE pa.kind = 'send_message' AND pa.state = 'done' AND pa.payload ->> 'text' = m.body)
  AND (m.chat_id <> $1 OR EXISTS (SELECT 1 FROM exchanges e WHERE e.question_message_id = m.id))
ORDER BY m.sent_at DESC
LIMIT $2`

// samplesSQL is their latest questions to Kaya that read well as samples: short, no slash
// command, link or number that could be private.
const samplesSQL = `
SELECT q.body FROM exchanges e JOIN messages q ON q.id = e.question_message_id
WHERE q.deleted_at IS NULL AND char_length(btrim(q.body)) BETWEEN 12 AND 140
  AND q.body !~ '^\s*/' AND q.body !~* 'https?://' AND q.body !~ '[0-9]'
ORDER BY e.id DESC
LIMIT $1`

// selfChatSQL is the owner's own chat, where they talk to Kaya.
const selfChatSQL = `
SELECT ch.id FROM connection_state cs
JOIN contacts c ON cs.own_jid IN (c.pn, c.lid)
JOIN chats ch ON ch.kind = 'direct' AND ch.contact_id = c.id
ORDER BY cs.occurred_at DESC LIMIT 1`

// Read measures the owner's profile from the database. Until their own chat is known (before
// pairing, or after a logout) it is empty, since Kaya's messages there could not be told apart.
func Read(ctx context.Context, db *store.DB) (Profile, error) {
	var messages, samples []string
	err := db.InTx(ctx, func(tx pgx.Tx) error {
		var self int64
		if err := tx.QueryRow(ctx, selfChatSQL).Scan(&self); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		var err error
		if messages, err = column(ctx, tx, ownerSQL, self, measured); err != nil {
			return err
		}
		samples, err = column(ctx, tx, samplesSQL, sampled)
		return err
	})
	if err != nil {
		return Profile{}, err
	}
	for i, j := 0, len(samples)-1; i < j; i, j = i+1, j-1 {
		samples[i], samples[j] = samples[j], samples[i]
	}
	return Measure(messages, samples), nil
}

func column(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Learner keeps the owner's profile, measuring it again every few hours; when measuring fails it
// keeps the last profile it had.
type Learner struct {
	db  *store.DB
	now func() time.Time

	mu       sync.Mutex
	profile  Profile
	measured time.Time
}

// NewLearner returns a Learner that reads db.
func NewLearner(db *store.DB) *Learner { return &Learner{db: db, now: time.Now} }

// Profile returns the owner's profile, measured within the last few hours.
func (l *Learner) Profile(ctx context.Context) (Profile, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.measured.IsZero() && l.now().Sub(l.measured) < refresh {
		return l.profile, nil
	}
	p, err := Read(ctx, l.db)
	if err != nil {
		return l.profile, err
	}
	l.profile, l.measured = p, l.now()
	return p, nil
}
