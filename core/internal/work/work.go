// Package work keeps the tasks Kaya carries until they are done, and chases DJ before their
// deadlines.
package work

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/core/internal/text"
	"github.com/dhananjay6561/kaya/kit/store"
)

// Whose move a task is.
const (
	Owner = "owner"
	Kaya  = "kaya"
)

// States of a task.
const (
	Open    = "open"
	Done    = "done"
	Dropped = "dropped"
)

// Kinds of Link.
const (
	Chat    = "chat"
	Message = "message"
	Mail    = "mail"
	File    = "file"
)

const maxLength = 300

// ErrNotOpen is a task that is not there or no longer open.
var ErrNotOpen = errors.New("no open task has that number")

// Due is a deadline: a time, or only a day, held as the midnight it starts with.
type Due struct {
	At      time.Time
	HasTime bool
}

// End is when the deadline has passed: its time, or the end of its day.
func (d Due) End(zone *time.Location) time.Time {
	if d.HasTime {
		return d.At
	}
	return d.At.In(zone).AddDate(0, 0, 1)
}

// Link is a chat, message, mail or file a task belongs to. Label is its name, when it has one.
type Link struct {
	Kind, Ref, Label string
}

// Item is a task Kaya carries.
type Item struct {
	ID      int64
	Goal    string
	Next    string
	WaitsOn string
	Due     *Due
	State   string
	// From is the chat it was taken up from; empty when DJ asked for it.
	From  string
	Links []Link
}

// Change is what to change about a task; nil fields stay as they are.
type Change struct {
	Goal, Next, WaitsOn, State *string
	Due                        *Due
	Links                      []Link
}

// Store keeps tasks.
type Store struct {
	db   *store.DB
	zone *time.Location
	now  func() time.Time
}

// NewStore returns tasks on db, planning chases in zone; a nil now means time.Now.
func NewStore(db *store.DB, zone *time.Location, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, zone: zone, now: now}
}

const itemColumns = `i.id, i.goal, i.next_step, i.waits_on, i.due_at, i.due_has_time, i.state,
	CASE WHEN i.source_chat_id IS NULL THEN '' ELSE coalesce(` + search.ChatTitleSQL + `, '') END`

const itemJoins = ` LEFT JOIN chats ch ON ch.id = i.source_chat_id LEFT JOIN contacts cc ON cc.id = ch.contact_id`

func scanItem(row pgx.CollectableRow) (Item, error) {
	var i Item
	var due *time.Time
	var timed bool
	err := row.Scan(&i.ID, &i.Goal, &i.Next, &i.WaitsOn, &due, &timed, &i.State, &i.From)
	if due != nil {
		i.Due = &Due{At: *due, HasTime: timed}
	}
	return i, err
}

func readItem(ctx context.Context, tx pgx.Tx, id int64) (Item, error) {
	rows, err := tx.Query(ctx, `SELECT `+itemColumns+` FROM work_items i`+itemJoins+` WHERE i.id = $1`, id)
	if err != nil {
		return Item{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scanItem)
}

// Open returns up to limit open tasks with their links, the soonest deadline first, then those
// with none, then those overdue for more than two days, so old ones never hide what is due now.
func (s *Store) Open(ctx context.Context, limit int) ([]Item, error) {
	var out []Item
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+itemColumns+` FROM work_items i`+itemJoins+`
			WHERE i.state = 'open' ORDER BY coalesce(i.due_at < $2::timestamptz - interval '2 days', false), i.due_at IS NULL, i.due_at, i.id DESC LIMIT $1`, limit, s.now())
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, scanItem); err != nil {
			return err
		}
		for n := range out {
			rows, err := tx.Query(ctx, `SELECT l.kind, l.ref, coalesce(CASE l.kind
					WHEN 'chat' THEN (SELECT `+search.ChatTitleSQL+` FROM chats ch LEFT JOIN contacts cc ON cc.id = ch.contact_id WHERE ch.id::text = l.ref)
					WHEN 'file' THEN (SELECT d.name FROM documents d WHERE d.id::text = l.ref) END, '')
				FROM work_links l WHERE l.item_id = $1 AND l.kind NOT IN ('message', 'inbox') ORDER BY l.created_at, l.kind, l.ref`, out[n].ID)
			if err != nil {
				return err
			}
			if out[n].Links, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Link, error) {
				var l Link
				err := row.Scan(&l.Kind, &l.Ref, &l.Label)
				return l, err
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// Night is the deadline with 11:59 in the morning moved to that night: "by 11:59" is the end of a
// day, and models write it down as the clock reads. Not for a time said to be in the morning.
func (d Due) Night() Due {
	if d.HasTime && d.At.Hour() == 11 && d.At.Minute() == 59 {
		d.At = d.At.Add(12 * time.Hour)
	}
	return d
}

// Goals is what the open tasks are, at most limit, the soonest deadline first.
func (s *Store) Goals(ctx context.Context, limit int) ([]string, error) {
	items, err := s.Open(ctx, limit)
	goals := make([]string, len(items))
	for n, i := range items {
		goals[n] = i.Goal
	}
	return goals, err
}

// CountOpen is how many tasks are open.
func (s *Store) CountOpen(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, "SELECT count(*) FROM work_items WHERE state = 'open'").Scan(&n)
	return n, err
}

// Like returns the open tasks that goal could be another name for: "round 2" for "Round 2: repo and
// demo link". It is loose on purpose: a task shown that is not the same costs one more call, and
// one missed makes a second task for the same thing.
func (s *Store) Like(ctx context.Context, goal string) ([]Item, error) {
	var out []Item
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+itemColumns+` FROM work_items i`+itemJoins+`
			WHERE i.state = 'open' AND greatest(word_similarity(lower($1), lower(i.goal)), word_similarity(lower(i.goal), lower($1))) >= 0.4
			ORDER BY similarity(lower(i.goal), lower($1)) DESC, i.id LIMIT 3`, clean(goal))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanItem)
		return err
	})
	return out, err
}

// Add takes up a task DJ asked for and plans its chases. An open one with the same goal and
// deadline is returned instead, with false.
func (s *Store) Add(ctx context.Context, i Item) (Item, bool, error) {
	var out Item
	added := false
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		added = false
		at, timed := columns(i.Due)
		var id int64
		err := tx.QueryRow(ctx, `SELECT id FROM work_items WHERE state = 'open' AND lower(goal) = lower($1)
			AND due_at IS NOT DISTINCT FROM $2 AND due_has_time = $3 LIMIT 1`, clean(i.Goal), at, timed).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			added = true
			err = tx.QueryRow(ctx, `INSERT INTO work_items (goal, next_step, waits_on, due_at, due_has_time, due_by_owner, goal_by_owner)
				VALUES ($1, $2, $3, $4, $5, $4::timestamptz IS NOT NULL, true) RETURNING id`,
				clean(i.Goal), clean(i.Next), orOwner(i.WaitsOn), at, timed).Scan(&id)
			if err == nil {
				err = s.plan(ctx, tx, id, i.Due)
			}
		}
		if err != nil {
			return err
		}
		if err := link(ctx, tx, id, i.Links); err != nil {
			return err
		}
		out, err = readItem(ctx, tx, id)
		return err
	})
	return out, added, err
}

// inboxOf is the open rows in tasks, from its own chat, that task $1 is also in.
const inboxOf = `kind = 'task' AND state = 'open' AND id IN (SELECT ref::bigint FROM work_links WHERE item_id = $1 AND kind = 'inbox')
	AND chat_id = (SELECT source_chat_id FROM work_items WHERE id = $1)`

// Change changes an open task as DJ asked. A new deadline plans its chases afresh; finishing or
// dropping a task closes the inbox task it came from too.
func (s *Store) Change(ctx context.Context, id int64, c Change) (Item, error) {
	var out Item
	err := s.db.InTx(ctx, func(tx pgx.Tx) error {
		// Its row in tasks is locked first, as tagging and /done do.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM tasks WHERE "+inboxOf+" FOR UPDATE", id); err != nil {
			return err
		}
		var found bool
		err := tx.QueryRow(ctx, "SELECT true FROM work_items WHERE id = $1 AND state = 'open' FOR UPDATE", id).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotOpen
		}
		if err != nil {
			return err
		}
		// One statement, so the record of what was done gets one line for one change.
		var state *string
		var closed *time.Time
		if c.State != nil && *c.State != Open {
			at := s.now()
			state, closed = c.State, &at
		}
		dueAt, dueHasTime := columns(c.Due)
		if _, err := tx.Exec(ctx, `UPDATE work_items SET goal = coalesce($2, goal), next_step = coalesce($3, next_step),
			goal_by_owner = goal_by_owner OR $2::text IS NOT NULL, waits_on = coalesce($4, waits_on),
			due_at = CASE WHEN $5 THEN $6 ELSE due_at END, due_has_time = CASE WHEN $5 THEN $7 ELSE due_has_time END, due_by_owner = due_by_owner OR $5,
			state = coalesce($8, state), closed_at = coalesce($9, closed_at), updated_at = now() WHERE id = $1`,
			id, cleaned(c.Goal), cleaned(c.Next), c.WaitsOn, c.Due != nil, dueAt, dueHasTime, state, closed); err != nil {
			return err
		}
		if c.Due != nil {
			if _, err := tx.Exec(ctx, "UPDATE tasks SET due_at = $2, due_has_time = $3 WHERE "+inboxOf, id, c.Due.At, c.Due.HasTime); err != nil {
				return err
			}
			if err := s.plan(ctx, tx, id, c.Due); err != nil {
				return err
			}
		}
		if state != nil {
			if _, err := tx.Exec(ctx, "UPDATE tasks SET state = 'done', done_at = now() WHERE "+inboxOf, id); err != nil {
				return err
			}
		}
		if err := link(ctx, tx, id, c.Links); err != nil {
			return err
		}
		out, err = readItem(ctx, tx, id)
		return err
	})
	return out, err
}

// Flag is what is known of an open task when it is to be closed or reworded.
type Flag struct {
	Goal string
	// Own says the goal is in DJ's own words, not in those of a message the task was taken from.
	Own bool
	// Told says DJ was told, in the last day, that someone else says the task is done.
	Told bool
}

// Claimed is the Flag of an open task; the zero one when there is none.
func (s *Store) Claimed(ctx context.Context, id int64) (Flag, error) {
	var f Flag
	// A task keeps the chat it came from when its message is edited into something else, so that,
	// and not the message, says whose wording the goal is.
	err := s.db.QueryRow(ctx, `SELECT i.goal, i.source_chat_id IS NULL OR i.goal_by_owner,
			EXISTS (SELECT 1 FROM work_messages w WHERE w.item_id = i.id AND w.kind = 'claimed' AND w.sent_at > $2::timestamptz - make_interval(secs => $3))
			OR EXISTS (SELECT 1 FROM work_claims c WHERE c.item_id = i.id AND c.told_at > $2::timestamptz - make_interval(secs => $3))
		FROM work_items i WHERE i.id = $1 AND i.state = 'open'`, id, s.now(), flagEvery.Seconds()).Scan(&f.Goal, &f.Own, &f.Told)
	if errors.Is(err, pgx.ErrNoRows) {
		return Flag{}, nil
	}
	return f, err
}

// CloseFrom marks done the open tasks these rows in tasks are about, when DJ closed them there.
func CloseFrom(ctx context.Context, tx pgx.Tx, inbox []int64) error {
	_, err := tx.Exec(ctx, `UPDATE work_items SET state = 'done', closed_at = now(), updated_at = now() WHERE state = 'open'
		AND id IN (SELECT item_id FROM work_links WHERE kind = 'inbox' AND ref = ANY($1::bigint[]::text[]))`, inbox)
	return err
}

func link(ctx context.Context, tx pgx.Tx, id int64, links []Link) error {
	for _, l := range links {
		if _, err := tx.Exec(ctx, "INSERT INTO work_links (item_id, kind, ref) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", id, l.Kind, l.Ref); err != nil {
			return err
		}
	}
	return nil
}

// plan replaces the chases of a task not sent yet with those for its deadline.
func (s *Store) plan(ctx context.Context, tx pgx.Tx, id int64, due *Due) error {
	return replan(ctx, tx, id, due, s.now(), s.zone)
}

func replan(ctx context.Context, tx pgx.Tx, id int64, due *Due, now time.Time, zone *time.Location) error {
	if _, err := tx.Exec(ctx, "DELETE FROM work_messages WHERE item_id = $1 AND kind = 'chase' AND sent_at IS NULL", id); err != nil {
		return err
	}
	if due == nil {
		return nil
	}
	for _, at := range Chases(*due, now, zone) {
		if _, err := tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at) VALUES ($1, 'chase', $2)", id, at); err != nil {
			return err
		}
	}
	return nil
}

const (
	dayBefore   = 24 * time.Hour
	hoursBefore = 3 * time.Hour
	// tooSoon is how soon after a deadline is set a chase is pointless; shortest is the least time
	// left worth a chase at all.
	tooSoon  = time.Hour
	shortest = 30 * time.Minute
)

// Chases is when to chase a deadline set now: a day and three hours before a time; for only a day,
// at 10:00 the day before and 18:00 on it. A deadline too close for either is chased once, halfway.
func Chases(due Due, now time.Time, zone *time.Location) []time.Time {
	points := []time.Time{due.At.Add(-dayBefore), due.At.Add(-hoursBefore)}
	if !due.HasTime {
		y, m, d := due.At.In(zone).Date()
		points = []time.Time{time.Date(y, m, d-1, 10, 0, 0, 0, zone), time.Date(y, m, d, 18, 0, 0, 0, zone)}
	}
	var out []time.Time
	for _, p := range points {
		if p.After(now.Add(tooSoon)) {
			out = append(out, p)
		}
	}
	if left := due.End(zone).Sub(now); len(out) == 0 && left >= shortest {
		out = append(out, now.Add(left/2).Truncate(time.Second))
	}
	return out
}

func columns(d *Due) (*time.Time, bool) {
	if d == nil {
		return nil, false
	}
	return &d.At, d.HasTime
}

func orOwner(who string) string {
	if who == "" {
		return Owner
	}
	return who
}

func clean(s string) string { return text.Clip(strings.Join(strings.Fields(s), " "), maxLength-1) }

func cleaned(s *string) *string {
	if s == nil {
		return nil
	}
	c := clean(*s)
	return &c
}

// When writes a deadline: "Fri 25 Dec, 23:59", or "Fri 25 Dec" for a day.
func When(d Due, zone *time.Location, now time.Time) string {
	layout := "Mon 2 Jan"
	at := d.At.In(zone)
	if at.Year() != now.In(zone).Year() {
		layout += " 2006"
	}
	if d.HasTime {
		layout += ", 15:04"
	}
	return at.Format(layout)
}

// Describe is a task on one line: its number and goal, what is left and whose move it is, the
// deadline, where it came from and what it is linked to.
func Describe(i Item, zone *time.Location, now time.Time) string {
	parts := []string{fmt.Sprintf("#%d %s", i.ID, i.Goal)}
	if i.Next != "" {
		parts = append(parts, "left: "+i.Next)
	}
	if i.WaitsOn == Kaya {
		parts = append(parts, "your move, not theirs")
	}
	switch {
	case i.Due == nil:
		parts = append(parts, "no deadline")
	case !i.Due.End(zone).After(now):
		parts = append(parts, "OVERDUE, was due "+When(*i.Due, zone, now))
	default:
		parts = append(parts, "due "+When(*i.Due, zone, now))
	}
	if i.From != "" {
		parts = append(parts, "from "+text.Clip(i.From, 60))
	}
	for _, l := range i.Links {
		switch {
		case l.Kind == Chat && l.Label != i.From:
			parts = append(parts, "chat "+text.Clip(l.Label, 60))
		case l.Kind == Mail:
			parts = append(parts, "mail id "+l.Ref)
		case l.Kind == File:
			parts = append(parts, strings.TrimSpace("file id "+l.Ref+" "+text.Clip(l.Label, 60)))
		}
	}
	return strings.Join(parts, " | ")
}

// ChatLink links a chat by its id.
func ChatLink(id int64) Link { return Link{Kind: Chat, Ref: strconv.FormatInt(id, 10)} }
