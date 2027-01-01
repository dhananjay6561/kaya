package work

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/publicsuffix"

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
	// Inbox is its row in tasks, which may be an earlier message's or another chat's; 0 for none.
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

// inbox is the kind of link to a row in tasks.
const inbox = "inbox"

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
	greatest(similarity(lower(goal), lower($2)), similarity(lower(source_goal), lower($2))) >= 0.7
	  OR greatest(word_similarity(lower(goal), lower($2)), word_similarity(lower($2), lower(goal)),
	    word_similarity(lower(source_goal), lower($2)), word_similarity(lower($2), lower(source_goal))) >= 0.9`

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
	h.Goal = clean(plain(h.Goal))
	if h.Goal == "" || !h.Due.End(zone).After(now) {
		return Same, nil
	}
	item, err := readHeard(tx.QueryRow(ctx, "SELECT "+heardColumns+" FROM work_items WHERE source_message_id = $1 FOR UPDATE", h.MessageID, h.Goal))
	if err != nil {
		return "", err
	}
	if item != nil && item.state == Open && !item.alike && (item.dueFixed || item.goalFixed || item.next != "") {
		// Its message was edited into something else after DJ worked on the task, so it is his own
		// from here on and the message gives a new one.
		if _, err := tx.Exec(ctx, "UPDATE work_items SET source_message_id = NULL, updated_at = now() WHERE id = $1", item.id); err != nil {
			return "", err
		}
		item = nil
	}
	if item == nil {
		// A repeat in the same chat: much like the task, or on its row in tasks, which keeps the first
		// wording when DJ has given the task his own.
		item, err = readHeard(tx.QueryRow(ctx, "SELECT * FROM (SELECT "+heardColumns+` AS alike FROM work_items i
			WHERE source_chat_id = $1 AND source_message_id IS NOT NULL AND state = 'open') i
			WHERE alike OR EXISTS (SELECT 1 FROM work_links l WHERE l.item_id = i.id AND l.kind = 'inbox' AND l.ref = $3::bigint::text)
			ORDER BY alike DESC, id LIMIT 1`, h.ChatID, h.Goal, h.Inbox))
		if err != nil {
			return "", err
		}
		if item != nil {
			item.alike = true
		}
	}
	if item != nil {
		outcome, err := change(ctx, tx, item, h, now, zone)
		// One edited into something else that could not be told today is not about the task.
		if err == nil && item.state == Open && (item.alike || outcome != TooMany) {
			err = join(ctx, tx, item.id, h)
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
	if err := tx.QueryRow(ctx, `INSERT INTO work_items (goal, source_goal, due_at, due_has_time, source_message_id, source_chat_id, created_at)
		VALUES ($1, $1, $2, $3, $4, $5, $6) RETURNING id`, h.Goal, h.Due.At, h.Due.HasTime, h.MessageID, h.ChatID, now).Scan(&id); err != nil {
		return "", err
	}
	if err := link(ctx, tx, id, append(h.links(), ChatLink(h.ChatID))); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at) VALUES ($1, 'taken', $2)", id, now); err != nil {
		return "", err
	}
	// What was answered in the chat before tagging made this task was read for the chat's older tasks
	// only, so it is read again.
	if _, err := tx.Exec(ctx, "UPDATE work_heard SET judged_to = least(judged_to, $2) WHERE chat_id = $1", h.ChatID, h.MessageID); err != nil {
		return "", err
	}
	return Taken, replan(ctx, tx, id, &h.Due, now, zone)
}

func (h Heard) links() []Link {
	out := []Link{{Kind: Message, Ref: strconv.FormatInt(h.MessageID, 10)}}
	if h.Inbox != 0 {
		out = append(out, Link{Kind: inbox, Ref: strconv.FormatInt(h.Inbox, 10)})
	}
	return out
}

// join ties a task to a message that is about it too, and gives its rows in tasks the deadline the
// task has, which may be one DJ set.
func join(ctx context.Context, tx pgx.Tx, id int64, h Heard) error {
	if err := link(ctx, tx, id, h.links()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE tasks t SET due_at = i.due_at, due_has_time = i.due_has_time FROM work_items i WHERE i.id = $1 AND t.id IN (SELECT id FROM tasks WHERE "+inboxOf+")", id)
	return err
}

// change gives a task the deadline heard now, and the goal too when its own message was edited into
// something else. A day alone never replaces a time on that day, since it says less.
func change(ctx context.Context, tx pgx.Tx, i *heardItem, h Heard, now time.Time, zone *time.Location) (string, error) {
	renamed := !i.alike
	vaguer := !h.Due.HasTime && i.due.HasTime && i.due.At.In(zone).Format(time.DateOnly) == h.Due.At.In(zone).Format(time.DateOnly)
	moved := !i.dueFixed && (!i.due.At.Equal(h.Due.At) || i.due.HasTime != h.Due.HasTime) && (renamed || !vaguer)
	if i.state != Open || !renamed && !moved {
		return Same, nil
	}
	outcome := Moved
	if renamed {
		outcome = Changed
	}
	told, err := tell(ctx, tx, i.id, h.ChatID, outcome, now)
	if err != nil {
		return "", err
	}
	// With no room for more news today a deadline still moves, so the chases are right; new words wait
	// for no one to see them, so the task keeps its own.
	if !told && renamed {
		return TooMany, nil
	}
	if !told {
		outcome = TooMany
	}
	if renamed {
		if _, err := tx.Exec(ctx, "UPDATE work_items SET goal = $2, source_goal = $2, updated_at = now() WHERE id = $1", i.id, h.Goal); err != nil {
			return "", err
		}
		// Its rows in tasks were about what it was before.
		if _, err := tx.Exec(ctx, "DELETE FROM work_links WHERE item_id = $1 AND kind = 'inbox'", i.id); err != nil {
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

// Plain makes words someone else wrote safe to stand in a message from Kaya, as plain does.
func Plain(s string) string { return plain(s) }

// plain makes words someone else wrote safe to stand in a message from Kaya: one line, nothing
// invisible, no WhatsApp formatting and nothing WhatsApp would make a link of.
func plain(s string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		switch {
		case text.IsSpace(r) || unicode.IsSpace(r):
			return ' '
		// The joiners hold Hindi letters and emoji together.
		case unicode.Is(unicode.Cf, r) && r != 0x200c && r != 0x200d || unicode.IsControl(r):
			return -1
		}
		return r
	}, s))
	// A mark formats only at the edge of a word, so 4*5 and snake_case stay.
	inside := func(n int) bool {
		return n >= 0 && n < len(runes) && (unicode.IsLetter(runes[n]) || unicode.IsDigit(runes[n]))
	}
	var b strings.Builder
	for n, r := range runes {
		if !strings.ContainsRune("*_~`", r) || inside(n-1) && inside(n+1) {
			b.WriteRune(r)
		}
	}
	words := strings.Fields(b.String())
	for n, w := range words {
		words[n] = unlinked(w)
	}
	return strings.Join(words, " ")
}

// email is a word that is an email address and nothing else but the punctuation around it.
var email = regexp.MustCompile(`^[("'<]*[\pL\pN._%+-]+@(?:[\pL\pN-]+\.)+\pL{2,}[)"'>.,;:!?]*$`)

// unlinked is a word with a link in it made harmless: an address with a scheme, a "www." or a path
// becomes "(link)", and a bare site name is broken after each dot, so names like B.Tech stay
// readable. What is on no public domain (Mr.Sharma, main.go) and an email address stay as they are.
func unlinked(w string) string {
	bare := strings.NewReplacer("\u200c", "", "\u200d", "").Replace(w)
	if email.MatchString(bare) {
		return w
	}
	for _, l := range agent.LinksIn(bare) {
		host := agent.LinkHost(l)
		suffix, icann := publicsuffix.PublicSuffix(host)
		lower := strings.ToLower(l)
		schemed := strings.Contains(lower, "://") || strings.HasPrefix(lower, "www.")
		switch {
		case schemed || strings.ContainsAny(l, "/?#:") && (icann || net.ParseIP(host) != nil):
			bare = strings.ReplaceAll(bare, l, "(link)")
		case icann || strings.Contains(suffix, "."):
			bare = strings.ReplaceAll(bare, l, strings.ReplaceAll(l, ".", ". "))
		default:
			continue
		}
		w = bare
	}
	return w
}

// from is the name of the chat a task came from as Kaya writes it, "" when DJ asked for the task. The
// "~" of a name the contact chose, which DJ has not saved, stays.
func (i Item) from() string {
	name := plain(i.From)
	if name != "" && strings.HasPrefix(i.From, "~") {
		name = "~" + name
	}
	return text.Clip(name, 60)
}

// marks are the signs a task's number is written with, the quotes and dots that are not in the
// classes unsafe takes out, and the blank letters that push words onto a line of their own.
var marks = strings.NewReplacer("#", "", "\uff03", "", "\ufe5f", "", "\u20e3", "", "♯", "", "⌗", "", "⋕", "",
	"\"", "'", "″", "'", "‶", "'", "ʺ", "'", "ˮ", "'", "˝", "'", "〃", "'", "〝", "'", "〞", "'", "〟", "'", "＂", "'", "״", "'", "⹂", "'",
	"🙶", "'", "🙷", "'", "🙸", "'", "❝", "'", "❞", "'", "❛", "'", "❜", "'", "❮", "'", "❯", "'",
	"。", ".", "．", ".", "｡", ".",
	"\u2800", " ", "\u3164", " ", "\u115f", " ", "\u1160", " ", "\uffa0", " ")

// unmarked takes out of what someone else wrote every quote it could be put in or close, the signs
// of a task's number, and dots written so that a link is not seen as one.
func unmarked(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Pi, unicode.Pf) {
			return '\''
		}
		return r
	}, marks.Replace(s))
}

// Theirs is what someone else wrote made safe to stand in a message from Kaya, at most limit long: one
// line, no formatting, no link, no task number and none of the quotes it is put in. The "~" of a
// name its owner chose stays. The marks go first: taking one out of "evil.#com" would make a link.
func Theirs(s string, limit int) string {
	out := text.Clip(plain(unmarked(s)), limit)
	if out != "" && strings.HasPrefix(s, "~") {
		out = "~" + out
	}
	return out
}

// Named is a name someone else chose, their own or a group's, made safe to stand in a message from
// Kaya and in the record: its letters, digits and spaces, at most limit long, so it cannot read as a
// line of hers. One with no letter or digit is no name.
func Named(s string, limit int) string {
	named := false
	kept := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			named = true
			return r
		case unicode.IsMark(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, plain(unmarked(s)))
	if !named {
		return ""
	}
	out := []rune(strings.Join(strings.Fields(kept), " "))
	if strings.HasPrefix(strings.TrimSpace(s), "~") {
		out = append([]rune{'~'}, out...)
	}
	if len(out) > limit {
		out = append(out[:max(limit-1, 0)], '…')
	}
	return string(out)
}
