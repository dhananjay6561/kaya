package memory

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/text"
	"github.com/dhananjay6561/kaya/kit/store"
)

// DefaultExchanges is how many past exchanges ReadConversation reads when asked for none.
const DefaultExchanges = 50

// AnswerSQL is the whole of exchange e's answer whose first message is a: then the rest of the
// messages it went out as, in the order sent, a blank line apart, leaving out any deleted.
const AnswerSQL = `concat_ws(E'\n\n', a.body, (
  SELECT string_agg(p.body, E'\n\n' ORDER BY u.n)
  FROM unnest(e.answer_part_wa_ids) WITH ORDINALITY u(wa_id, n)
  JOIN messages p ON p.chat_id = a.chat_id AND p.wa_id = u.wa_id AND p.from_me AND p.deleted_at IS NULL))`

// AnswerIDsSQL lists the message ids of the rest of exchange e's answer whose first message is a.
const AnswerIDsSQL = `ARRAY(SELECT p.id FROM messages p
  WHERE p.chat_id = a.chat_id AND p.wa_id = ANY(e.answer_part_wa_ids) AND p.from_me)`

const conversationSQL = `
SELECT q.id, coalesce(nullif(btrim(q.body), ''), (SELECT t.text FROM transcripts t WHERE t.message_id = q.id AND t.state = 'done')) AS question,
       ` + AnswerSQL + ` AS answer, q.sent_at, e.from_others
FROM (SELECT * FROM exchanges ORDER BY id DESC LIMIT $1 * 2) e
JOIN messages q ON q.id = e.question_message_id
JOIN messages a ON a.chat_id = q.chat_id AND a.wa_id = e.answer_wa_id AND a.from_me
WHERE q.deleted_at IS NULL AND a.deleted_at IS NULL
  AND (q.body IS NOT NULL OR EXISTS (SELECT 1 FROM transcripts t WHERE t.message_id = q.id AND t.state = 'done')) AND a.body IS NOT NULL
  AND (q.edited_at IS NULL OR q.edited_at <= e.created_at)
ORDER BY e.id DESC
LIMIT $1`

// ReadConversation returns the latest exchanges between DJ and Kaya, oldest first, however long
// ago they were. An exchange whose question or answer was deleted, or whose question was edited
// after it was answered, is skipped.
func ReadConversation(ctx context.Context, db *store.DB, maxExchanges int) ([]Exchange, error) {
	if maxExchanges <= 0 {
		maxExchanges = DefaultExchanges
	}
	var out []Exchange
	err := db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, conversationSQL, maxExchanges)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Exchange, error) {
			var e Exchange
			var at time.Time
			err := row.Scan(&e.ID, &e.Question, &e.Answer, &at, &e.FromOthers)
			e.Question = text.Trim(e.Question)
			e.At = at
			return e, err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// Interleave merges exchanges from several sources into one conversation, oldest first.
func Interleave(lists ...[]Exchange) []Exchange {
	out := slices.Concat(lists...)
	slices.SortStableFunc(out, func(a, b Exchange) int { return a.At.Compare(b.At) })
	return out
}
