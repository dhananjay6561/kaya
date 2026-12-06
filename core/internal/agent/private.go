package agent

import (
	"context"
	"sync"
)

type privateKey struct{}

// private tracks whether a run holds private text other people wrote. Text a tool returns counts
// from the next round on: the calls of one reply were all written before any of them returned.
type private struct {
	mu        sync.Mutex
	held      bool
	returning bool
}

func withPrivate(ctx context.Context, held bool) (context.Context, *private) {
	p := &private{held: held}
	return context.WithValue(ctx, privateKey{}, p), p
}

// round starts a round of calls and says whether private text is in the run by now.
func (p *private) round() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held = p.held || p.returning
	return p.held
}

// returned notes that a tool gave private text back in this round.
func (p *private) returned() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.returning = true
}

// HoldsPrivate says whether the run a tool is called in already holds private text other people
// wrote: chat excerpts, or the result of an earlier tool that is Untrusted and not Public. A tool
// uses it to refuse what would act later with nobody watching, such as a reminder that asks Kaya
// to do something, which planted text could otherwise set.
func HoldsPrivate(ctx context.Context) bool {
	p, ok := ctx.Value(privateKey{}).(*private)
	if !ok {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// CollectPrivate returns ctx as a run that holds private text or not, for running a tool outside
// the loop, as tests do.
func CollectPrivate(ctx context.Context, held bool) context.Context {
	ctx, _ = withPrivate(ctx, held)
	return ctx
}

const outboundRefused = "Not run: this message already brought in private text other people wrote (their chats, tasks or calendar), " +
	"and after that nothing is looked up, opened or sent outside in the same message. Answer from what you have. If they " +
	"also want that, tell them to send it as a message of its own."
