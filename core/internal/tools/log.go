package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/ledger"
	"github.com/dhananjay6561/kaya/core/internal/text"
)

// Ledger reads the record of what Kaya did.
type Ledger interface {
	Find(ctx context.Context, q ledger.Query) ([]ledger.Entry, int, error)
	Since(ctx context.Context) (time.Time, error)
}

const (
	maxLogged   = 20
	loggedWidth = 220
)

// logged says in words what was done to a reminder, a task or a watch; an action DJ was asked about
// says it itself.
var logged = map[string]string{
	"reminder_set": "Set a reminder", "reminder_cancelled": "Cancelled a reminder", "reminder_sent": "Sent them the reminder",
	"task_added": "Took up a task they gave", "task_taken": "Took up a task from one of their chats", "task_changed": "Changed a task",
	"task_done": "Closed a task as done", "task_dropped": "Dropped a task", "task_chased": "Reminded them of a task",
	"watch_set": "Started watching for", "watch_told": "Told them it came, or may have:", "alert_sent": "Gave them a heads-up:", "watch_stopped": "Stopped watching for", "watch_expired": "Time ran out watching for",
}

// ActionLog answers what Kaya did and did not do, from the record alone.
func ActionLog(book Ledger, zone *time.Location, now func() time.Time) agent.Tool {
	return agent.Tool{
		Name:   "action_log",
		Groups: []agent.Group{logGroup},
		Description: "The record of everything you did for the owner, newest first: messages and mails sent, sheets and events changed, files, reminders, tasks, watches, " +
			"and what they said no to or never answered. Use it whenever they ask whether you did something or what you have done. " +
			"When what they ask about is not among the newest, call it again with about, from or to.",
		Parameters: json.RawMessage(`{"type": "object", "properties": {
			"about": {"type": "string", "description": "A few words it would hold, such as the person, company or thing. Leave it out to see all."},
			"from": {"type": "string", "description": "First day, YYYY-MM-DD, only if they named a time."},
			"to": {"type": "string", "description": "Last day, YYYY-MM-DD, only if they named a time."}
		}, "additionalProperties": false}`),
		Guide: "Answer only from this record; it is written as things happen, so it is right even where an earlier answer of yours says otherwise. " +
			"Say something was done only if a line says done. If no line is about it, you did not do it: say so plainly, and offer to do it now if it still makes sense. " +
			"For \"not known\", say you are not sure it went through and that they should check. Give the day and time in a few words, and name people, not their addresses. Asked about one day, tell only what stands under that day. What other people did is not in here.",
		Untrusted: true,
		MaxCalls:  3,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct{ About, From, To string }
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			q := ledger.Query{Words: words(args.About), Limit: maxLogged}
			for _, d := range []struct {
				said string
				at   *time.Time
				add  int
			}{{args.From, &q.From, 0}, {args.To, &q.To, 1}} {
				if strings.TrimSpace(d.said) == "" {
					continue
				}
				day, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(d.said), zone)
				if err != nil {
					return "", agent.Problemf("%q is not a date; give YYYY-MM-DD", d.said)
				}
				*d.at = day.AddDate(0, 0, d.add)
			}
			since, err := book.Since(ctx)
			if err != nil {
				return "", err
			}
			if since.IsZero() {
				return "The record is empty: you have done nothing for them yet.", nil
			}
			found, all, err := book.Find(ctx, q)
			if err != nil {
				return "", err
			}
			head := fmt.Sprintf("%d in all", all)
			if all == 0 && len(q.Words) > 0 {
				q.Words = nil
				if found, all, err = book.Find(ctx, q); err != nil {
					return "", err
				}
				head = fmt.Sprintf("Nothing in the record holds those words. Of all %d in that time, in case it is worded otherwise", all)
			}
			if len(found) < all {
				head += fmt.Sprintf(", %d shown", len(found))
			}
			lines := []string{fmt.Sprintf("%s. The record starts %s.", head, since.In(zone).Format("Mon 2 Jan 2006"))}
			for _, e := range found {
				lines = append(lines, entryLines(e, words(agent.OwnerWords(ctx)), zone, now()))
			}
			return strings.Join(lines, "\n"), nil
		},
	}
}

// entryLines is when and how it ended, then what it was. They stand on lines of their own, and the
// words of DJ's message the entry holds are named, because what it was is masked before the model
// reads it: an address takes in what is next to it, and "priya@…" no longer says Priya.
func entryLines(e ledger.Entry, his []string, zone *time.Location, now time.Time) string {
	head := dayAndTime(e.At, zone, now) + ": " + ended(e)
	if e.Due != nil {
		head += "; it is for " + dayAndTime(*e.Due, zone, now)
	}
	in := words(e.What)
	held := slices.DeleteFunc(his, func(w string) bool {
		return !slices.ContainsFunc(in, func(v string) bool { return strings.EqualFold(v, w) })
	})
	if len(held) > 0 {
		head += "; about " + strings.Join(held, ", ")
	}
	did := ""
	if d, ok := logged[e.Kind]; ok {
		did = d + " "
	}
	return head + "\n  " + did + strings.ReplaceAll(text.Clip(strings.TrimSpace(e.What), loggedWidth), "\n", "\n  ")
}

func ended(e ledger.Entry) string {
	switch e.Outcome {
	case ledger.Done:
		if e.WithHisAnswer {
			return "done, after their yes"
		}
		return "done"
	case ledger.Failed:
		return "they said yes, and it did not work: " + text.Clip(strings.Join(strings.Fields(e.Result), " "), loggedWidth)
	case ledger.Unsure:
		return "they said yes, and it is not known whether it went through"
	case ledger.Declined:
		return "not done, they said no"
	default:
		return "not done, they never said yes"
	}
}

func dayAndTime(t time.Time, zone *time.Location, now time.Time) string {
	t, now = t.In(zone), now.In(zone)
	day := t.Format("Mon 2 Jan")
	if t.Year() != now.Year() {
		day = t.Format("Mon 2 Jan 2006")
	}
	switch t.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		day += " (today)"
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		day += " (yesterday)"
	}
	return day + t.Format(", 15:04")
}

// words are what to look for: each word of about long enough to tell one entry from another.
func words(about string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(about, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) }) {
		if utf8.RuneCountInString(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}
