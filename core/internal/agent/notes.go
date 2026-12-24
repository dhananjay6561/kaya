package agent

import (
	"context"
	"slices"
	"sync"
)

type notesKey struct{}

type notes struct {
	mu    sync.Mutex
	lines []string
	due   []Due
}

// Due is something an answer has to mention: Mark is what shows it did, such as "#3", and Line is
// what DJ is shown when it did not.
type Due struct{ Mark, Line string }

// AddNote gives the answer a line written by the tool itself, such as the exact time a reminder
// was set for, which is shown to DJ as it is rather than in the model's words.
func AddNote(ctx context.Context, line string) {
	n, ok := ctx.Value(notesKey{}).(*notes)
	if !ok {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Contains(n.lines, line) {
		n.lines = append(n.lines, line)
	}
}

// AddDue has the answer checked for d. Text a tool read may talk the model out of mentioning it, so
// that is not left to the model.
func AddDue(ctx context.Context, d Due) {
	n, ok := ctx.Value(notesKey{}).(*notes)
	if !ok {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Contains(n.due, d) {
		n.due = append(n.due, d)
	}
}

func withNotes(ctx context.Context) (context.Context, *notes) {
	n := &notes{}
	return context.WithValue(ctx, notesKey{}, n), n
}

func (n *notes) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lines)
}

func (n *notes) owed() []Due {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.due)
}

// CollectDue is CollectNotes for what the answer has to mention.
func CollectDue(ctx context.Context) (context.Context, func() []Due) {
	ctx, n := withNotes(ctx)
	return ctx, n.owed
}

// CollectNotes returns ctx collecting notes, and a function that reads them, for running a tool
// outside the loop, as tests do.
func CollectNotes(ctx context.Context) (context.Context, func() []string) {
	ctx, n := withNotes(ctx)
	return ctx, n.all
}
