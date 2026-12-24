package work

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/text"
)

const (
	// maxHeardADay and maxHeardAChat bound, in any 24 hours, the tasks taken up from messages and
	// apart from them the news of changes to such tasks, in all and from one chat, so nobody can
	// flood DJ through Kaya.
	maxHeardADay  = 10
	maxHeardAChat = 4
)

// Heard is something a message in one of DJ's chats gives him to do by a deadline.
type Heard struct {
	// MessageID is the message heard now, and ChatID its chat.
	MessageID, ChatID int64
	// Inbox is the message its row in tasks is on, when that is an earlier one of the same chat;
	// 0 when there is none.
	Inbox int64
	Goal  string
	Due   Due
}

// Outcomes of Take. Changed is a task whose message was edited into something else.
const (
	Taken   = "taken"
	Moved   = "moved"
	Changed = "changed"
	Same    = "same"
	TooMany = "too_many"
)

// withdrawn is news that the message a task came from no longer gives it.
const withdrawn = "withdrawn"

// had finds a task that makes one heard now nothing new: much like it and for the same day, either
// open and due no later, or closed in the last two weeks. What DJ dropped counts only for the chat
// it came from, so nobody can have someone else's task passed over.
const had = `SELECT EXISTS (SELECT 1 FROM work_items
	WHERE similarity(lower(goal), lower($1)) >= 0.6 AND (due_at AT TIME ZONE $3)::date = ($2::timestamptz AT TIME ZONE $3)::date
	  AND (state = 'open' AND due_at + CASE WHEN due_has_time THEN interval '0' ELSE interval '1 day' END <= $4::timestamptz
	    OR closed_at > $5::timestamptz - interval '14 days' AND (state = 'done' OR source_chat_id IS NULL OR source_chat_id = $6)))`

// heardItem is a task taken up from a message, as far as another message may change it.
type heardItem struct {
	id                  int64
	state, next         string
	dueFixed, goalFixed bool
	alike               bool
	due                 Due
}

const heardColumns = `id, state, next_step, due_by_owner, goal_by_owner, due_at, due_has_time,
	similarity(lower(goal), lower($2)) >= 0.7 OR greatest(word_similarity(lower(goal), lower($2)), word_similarity(lower($2), lower(goal))) >= 0.9`

func readHeard(row pgx.Row) (*heardItem, error) {
	var i heardItem
	err := row.Scan(&i.id, &i.state, &i.next, &i.dueFixed, &i.goalFixed, &i.due.At, &i.due.HasTime, &i.alike)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &i, err
}

// Take takes up what a message gave DJ to do and plans telling him so, inside the transaction that
// stores the message's tags. A message that was edited changes the task it gave, and one that
// repeats a task from the same chat may move its deadline; what DJ set himself stays. One he has
// already, or finished or dropped, is not taken up again.
func Take(ctx context.Context, tx pgx.Tx, h Heard, now time.Time, zone *time.Location) (string, error) {
	h.Goal = clean(plain(h.Goal, func(string) string { return "(link)" }))
	if h.Goal == "" || !h.Due.End(zone).After(now) {
		return Same, nil
	}
	item, err := readHeard(tx.QueryRow(ctx, "SELECT "+heardColumns+" FROM work_items WHERE source_message_id = $1 FOR UPDATE", h.MessageID, h.Goal))
	if err != nil {
		return "", err
	}
	if item != nil {
		return change(ctx, tx, item, h, now, zone)
	}
	item, err = readHeard(tx.QueryRow(ctx, "SELECT * FROM (SELECT "+heardColumns+` AS alike FROM work_items
		WHERE source_chat_id = $1 AND state = 'open' ORDER BY similarity(lower(goal), lower($2)) DESC, id FOR UPDATE) i WHERE alike LIMIT 1`, h.ChatID, h.Goal))
	if err != nil {
		return "", err
	}
	if item != nil {
		outcome, err := change(ctx, tx, item, h, now, zone)
		if err == nil && outcome != TooMany {
			err = link(ctx, tx, item.id, h.messages())
		}
		return outcome, err
	}
	var known bool
	if err := tx.QueryRow(ctx, had, h.Goal, h.Due.At, zone.String(), h.Due.End(zone), now, h.ChatID).Scan(&known); err != nil || known {
		return Same, err
	}
	full, err := capped(ctx, tx, `SELECT count(*), count(*) FILTER (WHERE source_chat_id = $2) FROM work_items
		WHERE source_message_id IS NOT NULL AND created_at > $1::timestamptz - interval '24 hours'`, now, h.ChatID)
	if err != nil {
		return "", err
	}
	if full {
		return TooMany, nil
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO work_items (goal, due_at, due_has_time, source_message_id, source_chat_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, h.Goal, h.Due.At, h.Due.HasTime, h.MessageID, h.ChatID, now).Scan(&id); err != nil {
		return "", err
	}
	if err := link(ctx, tx, id, append(h.messages(), ChatLink(h.ChatID))); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at) VALUES ($1, 'taken', $2)", id, now); err != nil {
		return "", err
	}
	return Taken, replan(ctx, tx, id, &h.Due, now, zone)
}

func (h Heard) messages() []Link {
	out := []Link{{Kind: Message, Ref: strconv.FormatInt(h.MessageID, 10)}}
	if h.Inbox != 0 && h.Inbox != h.MessageID {
		out = append(out, Link{Kind: Message, Ref: strconv.FormatInt(h.Inbox, 10)})
	}
	return out
}

// change gives a task the deadline heard now, and the goal too when its own message was edited into
// something else. A day alone never replaces a time on that day, since it says less.
func change(ctx context.Context, tx pgx.Tx, i *heardItem, h Heard, now time.Time, zone *time.Location) (string, error) {
	renamed := !i.alike && !i.goalFixed
	vaguer := !h.Due.HasTime && i.due.HasTime && i.due.At.In(zone).Format(time.DateOnly) == h.Due.At.In(zone).Format(time.DateOnly)
	moved := !i.dueFixed && (!i.due.At.Equal(h.Due.At) || i.due.HasTime != h.Due.HasTime) && (renamed || !vaguer)
	if i.state != Open || renamed && (i.dueFixed || i.next != "") || !renamed && !moved {
		return Same, nil
	}
	outcome := Moved
	if renamed {
		outcome = Changed
	}
	if ok, err := tell(ctx, tx, i.id, h.ChatID, outcome, now); err != nil || !ok {
		return TooMany, err
	}
	if renamed {
		if _, err := tx.Exec(ctx, "UPDATE work_items SET goal = $2, updated_at = now() WHERE id = $1", i.id, h.Goal); err != nil {
			return "", err
		}
	}
	if !moved {
		return outcome, nil
	}
	if _, err := tx.Exec(ctx, "UPDATE work_items SET due_at = $2, due_has_time = $3, updated_at = now() WHERE id = $1", i.id, h.Due.At, h.Due.HasTime); err != nil {
		return "", err
	}
	return outcome, replan(ctx, tx, i.id, &h.Due, now, zone)
}

// Withdraw is for a message that was edited and gives nothing to do any more. A task DJ has not
// heard of yet is dropped; of one he has, he is told, and it stays until he says so.
func Withdraw(ctx context.Context, tx pgx.Tx, message int64, now time.Time) error {
	var id, chat int64
	var told bool
	err := tx.QueryRow(ctx, `SELECT id, source_chat_id, EXISTS (SELECT 1 FROM work_messages w WHERE w.item_id = i.id AND w.sent_at IS NOT NULL)
		FROM work_items i WHERE source_message_id = $1 AND state = 'open' AND NOT due_by_owner AND NOT goal_by_owner FOR UPDATE`, message).Scan(&id, &chat, &told)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	case told:
		_, err := tell(ctx, tx, id, chat, withdrawn, now)
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE work_items SET state = 'dropped', closed_at = $2, updated_at = now() WHERE id = $1", id, now)
	return err
}

// tell plans news of a change to a task, and says whether there is room for it today. A task he has
// news of coming anyway is told as it then stands.
func tell(ctx context.Context, tx pgx.Tx, id, chat int64, kind string, now time.Time) (bool, error) {
	var waiting bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_messages WHERE item_id = $1 AND kind <> 'chase' AND kind <> 'withdrawn'
		AND sent_at IS NULL AND skipped IS NULL)`, id).Scan(&waiting); err != nil || waiting {
		return waiting, err
	}
	full, err := capped(ctx, tx, `SELECT count(*), count(*) FILTER (WHERE i.source_chat_id = $2)
		FROM work_messages w JOIN work_items i ON i.id = w.item_id
		WHERE w.kind IN ('moved', 'changed', 'withdrawn') AND w.send_at > $1::timestamptz - interval '24 hours'`, now, chat)
	if err != nil || full {
		return false, err
	}
	_, err = tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at) VALUES ($1, $2, $3)", id, kind, now)
	return true, err
}

func capped(ctx context.Context, tx pgx.Tx, count string, now time.Time, chat int64) (bool, error) {
	var all, fromChat int
	err := tx.QueryRow(ctx, count, now, chat).Scan(&all, &fromChat)
	return all >= maxHeardADay || fromChat >= maxHeardAChat, err
}

// fileName is a file's name, which the link check takes for a host.
var fileName = regexp.MustCompile(`(?i)^[^/?#:@]+\.(pdf|docx?|xlsx?|pptx?|csv|txt|md|jpe?g|png|heic|mp[34])$`)

// plain makes words someone else wrote safe to stand in a message from Kaya: one line, nothing
// invisible, no WhatsApp formatting, and each link given by link.
func plain(s string, link func(string) string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case text.IsSpace(r) || unicode.IsSpace(r):
			return ' '
		case unicode.Is(unicode.Cf, r) || unicode.IsControl(r) || strings.ContainsRune("*~`", r):
			return -1
		}
		return r
	}, s)
	for _, l := range agent.LinksIn(s) {
		if !fileName.MatchString(l) {
			s = strings.ReplaceAll(s, l, link(l))
		}
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "_", " ")), " ")
}

// from is the name of the chat a task came from as Kaya writes it, "" when DJ asked for the task.
// A chat can be named like a site, so its dots go rather than the name.
func (i Item) from() string {
	return text.Clip(plain(i.From, func(l string) string {
		return strings.NewReplacer("https://", "", "http://", "", ".", " ", "/", " ").Replace(strings.ToLower(l))
	}), 60)
}
