// Package ledger reads the record of what Kaya did. The database writes it, with each change, so
// what is not in it was not done.
package ledger

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/kit/store"
)

// How something Kaya was to do ended.
const (
	Done       = "done"
	Failed     = "failed"
	Unsure     = "unsure"
	Declined   = "declined"
	Unanswered = "unanswered"
)

// Entry is one thing Kaya did, or was to do.
type Entry struct {
	At            time.Time
	Kind, What    string
	Due           *time.Time
	Outcome       string
	Result        string
	WithHisAnswer bool
}

// Query picks entries: those that hold any of Words as whole words, those with more of them first,
// between From and To. Zero values leave a part out.
type Query struct {
	Words    []string
	From, To time.Time
	Limit    int
}

// Store reads the ledger.
type Store struct{ db *store.DB }

// NewStore returns the ledger in db.
func NewStore(db *store.DB) *Store { return &Store{db: db} }

const matching = `FROM (SELECT *, (SELECT count(*) FROM unnest($1::text[]) w
		WHERE (what || ' ' || replace(kind, '_', ' ')) ~* ('\m' || w || '\M')) AS hits FROM ledger) l
	WHERE ($1::text[] = '{}' OR hits > 0) AND ($2::timestamptz IS NULL OR at >= $2) AND ($3::timestamptz IS NULL OR at < $3)`

// Find returns the entries q picks, newest first among those that fit alike, and how many there are
// in all.
func (s *Store) Find(ctx context.Context, q Query) ([]Entry, int, error) {
	words := []string{}
	for _, w := range q.Words {
		if w = strings.TrimSpace(w); w != "" {
			words = append(words, regexp.QuoteMeta(w))
		}
	}
	q.Words, q.Limit = words, max(q.Limit, 0)
	var all int
	if err := s.db.QueryRow(ctx, "SELECT count(*) "+matching, q.Words, orNil(q.From), orNil(q.To)).Scan(&all); err != nil {
		return nil, 0, err
	}
	var out []Entry
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT at, kind, what, due_at, outcome, result, action_id IS NOT NULL `+matching+`
			ORDER BY hits DESC, at DESC, id DESC LIMIT NULLIF($4, 0)`, q.Words, orNil(q.From), orNil(q.To), q.Limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
		return err
	})
	return out, all, err
}

// Since is when the record starts, the zero time while it is empty.
func (s *Store) Since(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := s.db.QueryRow(ctx, "SELECT at FROM ledger ORDER BY at LIMIT 1").Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return at, err
}

func orNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
