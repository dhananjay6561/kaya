package work

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// maxHeardADay and maxHeardAChat bound the tasks taken up from messages in any 24 hours, in all
	// and from one chat, so nobody can flood DJ through Kaya.
	maxHeardADay  = 10
	maxHeardAChat = 4
)

// Heard is something a message in one of DJ's chats gives him to do by a deadline.
type Heard struct {
	// MessageID is the message_id of its row in tasks, and ChatID the chat of the message heard now.
	MessageID, ChatID int64
	Goal              string
	Due               Due
}

// Outcomes of Take.
const (
	Taken   = "taken"
	Moved   = "moved"
	Same    = "same"
	TooMany = "too_many"
)

// alike finds a task that a goal heard with a deadline repeats: one much like it that is open or
// was closed in the last two weeks, for the same day or, while open, with no deadline.
const alike = `SELECT EXISTS (SELECT 1 FROM work_items
	WHERE (state = 'open' OR closed_at > $4::timestamptz - interval '14 days')
	  AND similarity(lower(goal), lower($1)) >= 0.6
	  AND ((due_at AT TIME ZONE $3)::date = ($2::timestamptz AT TIME ZONE $3)::date OR (due_at IS NULL AND state = 'open')))`

// Take takes up what a message gave DJ to do and plans telling him so, inside the transaction that
// stores the message's tags. A task already made from it moves to its new deadline, unless DJ set
// the deadline himself or the word comes from another chat; one he already has, or finished or
// dropped, is not taken up again.
func Take(ctx context.Context, tx pgx.Tx, h Heard, now time.Time, zone *time.Location) (string, error) {
	if !h.Due.End(zone).After(now) {
		return Same, nil
	}
	var id, chat int64
	var state string
	var fixed bool
	var at *time.Time
	var timed bool
	err := tx.QueryRow(ctx, `SELECT id, source_chat_id, state, due_by_owner, due_at, due_has_time FROM work_items
		WHERE source_message_id = $1 FOR UPDATE`, h.MessageID).Scan(&id, &chat, &state, &fixed, &at, &timed)
	switch {
	case err == nil:
		if state != Open || fixed || chat != h.ChatID || at != nil && at.Equal(h.Due.At) && timed == h.Due.HasTime {
			return Same, nil
		}
		if _, err := tx.Exec(ctx, "UPDATE work_items SET due_at = $2, due_has_time = $3, updated_at = now() WHERE id = $1", id, h.Due.At, h.Due.HasTime); err != nil {
			return "", err
		}
		if err := replan(ctx, tx, id, &h.Due, now, zone); err != nil {
			return "", err
		}
		// One he has not been told about yet is told with its new deadline.
		_, err := tx.Exec(ctx, `INSERT INTO work_messages (item_id, kind, send_at) SELECT $1, 'moved', $2
			WHERE NOT EXISTS (SELECT 1 FROM work_messages WHERE item_id = $1 AND kind IN ('taken', 'moved') AND sent_at IS NULL AND skipped IS NULL)`, id, now)
		return Moved, err
	case !errors.Is(err, pgx.ErrNoRows):
		return "", err
	}
	var had bool
	if err := tx.QueryRow(ctx, alike, clean(h.Goal), h.Due.At, zone.String(), now).Scan(&had); err != nil || had {
		return Same, err
	}
	var today, fromChat int
	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE source_chat_id = $2) FROM work_items
		WHERE source_message_id IS NOT NULL AND created_at > $1::timestamptz - interval '24 hours'`, now, h.ChatID).Scan(&today, &fromChat); err != nil {
		return "", err
	}
	if today >= maxHeardADay || fromChat >= maxHeardAChat {
		return TooMany, nil
	}
	if err := tx.QueryRow(ctx, `INSERT INTO work_items (goal, due_at, due_has_time, source_message_id, source_chat_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, clean(h.Goal), h.Due.At, h.Due.HasTime, h.MessageID, h.ChatID, now).Scan(&id); err != nil {
		return "", err
	}
	if err := link(ctx, tx, id, []Link{ChatLink(h.ChatID), {Kind: Message, Ref: strconv.FormatInt(h.MessageID, 10)}}); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at) VALUES ($1, 'taken', $2)", id, now); err != nil {
		return "", err
	}
	return Taken, replan(ctx, tx, id, &h.Due, now, zone)
}
