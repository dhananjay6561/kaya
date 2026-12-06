package facts

import (
	"context"
	"time"
)

// LatelyFor is how long a note on what is going on with DJ is shown after the newest message it
// was written from: past it, the note is likely stale.
const LatelyFor = 36 * time.Hour

// Note is what is going on with DJ lately, written from his own messages, and when the newest of
// them was sent.
type Note struct {
	Text    string
	Through time.Time
}

// Line is the note as one line for the facts the model sees, saying where it comes from and how
// fresh it is; empty when there is no note.
func (n Note) Line(zone *time.Location) string {
	if n.Text == "" {
		return ""
	}
	return "Lately, from their own messages up to " + n.Through.In(zone).Format("Mon 2 Jan 15:04") + ": " + n.Text
}

// note is the note as kept, however old.
func (s *Store) note(ctx context.Context) (Note, error) {
	var n Note
	var through *time.Time
	err := s.db.QueryRow(ctx, "SELECT lately, lately_through FROM chat_learning").Scan(&n.Text, &through)
	if through != nil {
		n.Through = *through
	}
	return n, err
}

// Lately is the note on what is going on with DJ, or no note when there is none or it is older
// than LatelyFor.
func (s *Store) Lately(ctx context.Context) (Note, error) {
	n, err := s.note(ctx)
	if err != nil || n.Text == "" || time.Since(n.Through) > LatelyFor {
		return Note{}, err
	}
	return n, nil
}

// ForPrompt is the facts as the model sees them with each question: the ones DJ told, then the
// note, then the learned ones, so a note never takes the place of a fact he told and never sits
// below the many learned ones that may not fit.
func ForPrompt(all []Fact, n Note, zone *time.Location) []string {
	out := make([]string, 0, len(all)+1)
	line := n.Line(zone)
	for _, f := range all {
		if line != "" && f.Source != Told {
			out, line = append(out, line), ""
		}
		out = append(out, f.Text)
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}
