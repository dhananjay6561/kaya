// Package watch waits for the mails and WhatsApp messages DJ asked to be told of, and tells him
// when they come.
package watch

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/text"
	"github.com/dhananjay6561/kaya/core/internal/work"
	"github.com/dhananjay6561/kaya/kit/store"
)

// What a Wait is for.
const (
	Mail    = "mail"
	Message = "message"
)

// Wait is something DJ asked to be told of when it comes.
type Wait struct {
	ID int64
	// Item is the task it is for, 0 for none, and Goal what that task is while it is open.
	Item int64
	Goal string
	Kind string
	// Who it is to come from, in DJ's words, and for a message the chat.
	Who  string
	Chat int64
	// About is what it is to be about; "" for anything from them.
	About string
	// Every is true to tell of each one, false for the first only.
	Every bool
	// Until is when Kaya stops watching.
	Until   time.Time
	Checked time.Time
	// On is false once Kaya no longer watches, and Maybe true when DJ was told of something that may
	// have been it.
	On, Maybe bool
}

// Store keeps waits.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// NewStore returns waits on db; a nil now means time.Now.
func NewStore(db *store.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

const waitQuery = `SELECT w.id, coalesce(w.item_id, 0), coalesce(i.goal, ''), w.kind, w.who, coalesce(w.chat_id, 0), w.about, w.every, w.until, w.checked_at,
	w.state = 'waiting', EXISTS (SELECT 1 FROM wait_news n WHERE n.wait_id = w.id AND n.kind = 'maybe')
	FROM waits w LEFT JOIN work_items i ON i.id = w.item_id AND i.state = 'open' `

func scanWait(row pgx.CollectableRow) (Wait, error) {
	var w Wait
	err := row.Scan(&w.ID, &w.Item, &w.Goal, &w.Kind, &w.Who, &w.Chat, &w.About, &w.Every, &w.Until, &w.Checked, &w.On, &w.Maybe)
	return w, err
}

func (s *Store) query(ctx context.Context, where string, args ...any) ([]Wait, error) {
	var out []Wait
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, waitQuery+where, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanWait)
		return err
	})
	return out, err
}

// Add starts waiting. One just like it that is still waiting is returned instead, with false.
// What came since asked, when DJ wrote, counts.
func (s *Store) Add(ctx context.Context, w Wait, asked time.Time) (Wait, bool, error) {
	w.Who, w.About = clean(w.Who, 100), clean(w.About, 200)
	same, err := s.query(ctx, `WHERE w.state = 'waiting' AND w.kind = $1 AND lower(w.who) = lower($2) AND coalesce(w.chat_id, 0) = $3
		AND lower(w.about) = lower($4) AND w.every = $5 AND coalesce(w.item_id, 0) = $6`, w.Kind, w.Who, w.Chat, w.About, w.Every, w.Item)
	if err != nil {
		return Wait{}, false, err
	}
	if len(same) > 0 {
		return same[0], false, nil
	}
	var id int64
	err = s.db.QueryRow(ctx, `INSERT INTO waits (item_id, kind, who, chat_id, address, about, every, until, checked_at, created_at)
		SELECT nullif($1::bigint, 0), $2, $3, nullif($4::bigint, 0),
			(SELECT coalesce(c.lid, c.pn) FROM chats ch JOIN contacts c ON c.id = ch.contact_id WHERE ch.id = $4), $5, $6, $7, $8, $8
		WHERE $1 = 0 OR EXISTS (SELECT 1 FROM work_items WHERE id = $1 AND state = 'open') RETURNING id`,
		w.Item, w.Kind, w.Who, w.Chat, w.About, w.Every, w.Until, asked).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Wait{}, false, work.ErrNotOpen
	}
	if err != nil {
		return Wait{}, false, err
	}
	made, err := s.query(ctx, "WHERE w.id = $1", id)
	if err != nil || len(made) == 0 {
		return Wait{}, false, err
	}
	return made[0], true, nil
}

// Waiting is everything Kaya watches for, oldest first.
func (s *Store) Waiting(ctx context.Context) ([]Wait, error) {
	return s.query(ctx, "WHERE w.state = 'waiting' ORDER BY w.id")
}

// Stop stops waiting; false when no wait with that number is on.
func (s *Store) Stop(ctx context.Context, id int64) (Wait, bool, error) {
	found, err := s.query(ctx, "WHERE w.id = $1 AND w.state = 'waiting'", id)
	if err != nil || len(found) == 0 {
		return Wait{}, false, err
	}
	var n int64
	err = s.db.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE waits SET state = 'stopped', ended_at = $2 WHERE id = $1 AND state = 'waiting'", id, s.now())
		if n = tag.RowsAffected(); err != nil || n == 0 {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE wait_news SET skipped = 'stopped' WHERE wait_id = $1 AND sent_at IS NULL AND skipped IS NULL", id)
		return err
	})
	return found[0], err == nil && n > 0, err
}

// Again goes on with a wait that is over, until the time given, from where it ended; false when there
// is none with that number, or its task is closed.
func (s *Store) Again(ctx context.Context, id int64, until time.Time) (Wait, bool, error) {
	if _, err := s.db.Exec(ctx, `UPDATE waits w SET state = 'waiting', until = $2, checked_at = least(checked_at, ended_at), ended_at = NULL
		WHERE id = $1 AND state <> 'waiting' AND (item_id IS NULL OR EXISTS (SELECT 1 FROM work_items i WHERE i.id = w.item_id AND i.state = 'open'))`, id, until); err != nil {
		return Wait{}, false, err
	}
	found, err := s.query(ctx, "WHERE w.id = $1 AND w.state = 'waiting'", id)
	if err != nil || len(found) == 0 {
		return Wait{}, false, err
	}
	return found[0], true, nil
}

// What is what the wait is for in words: "a mail from HR about interview".
func (w Wait) What() string {
	out := "a mail"
	if w.Kind == Message {
		out = "a WhatsApp message"
	}
	if w.Every {
		out = "every" + out[1:]
	}
	if w.Who != "" {
		out += " from " + Theirs(w.Who, 100)
	}
	if w.About != "" {
		out += " about " + Theirs(w.About, 200)
	}
	return out
}

func clean(s string, limit int) string {
	return text.Clip(strings.Join(strings.Fields(s), " "), limit-1)
}

// marks are the signs a task's number is written with and the quotes what others wrote stands in.
var marks = strings.NewReplacer("#", "", "\uff03", "", "\ufe5f", "", "\u20e3", "", "“", "'", "”", "'", "„", "'", "‟", "'")

// Theirs is what someone else wrote made safe to stand in a message from Kaya, at most limit long: one
// line, no formatting, no link, no task number and none of the quotes it is put in. The "~" of a
// name its owner chose stays.
func Theirs(s string, limit int) string {
	out := text.Clip(marks.Replace(work.Plain(s)), limit)
	if out != "" && strings.HasPrefix(s, "~") {
		out = "~" + out
	}
	return out
}
