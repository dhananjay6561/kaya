package agent

import (
	"context"
	"strings"
	"sync"
)

type privateKey struct{}

// private tracks whether a run holds private text other people wrote. Text a tool returns counts
// from the next round on: the calls of one reply were all written before any of them returned.
type private struct {
	mu        sync.Mutex
	held      bool
	returning bool
	// others and othersReturning track the same for any text other people wrote, public pages and
	// search results included.
	others          bool
	othersReturning bool
}

func withPrivate(ctx context.Context, held bool) (context.Context, *private) {
	p := &private{held: held, others: held}
	return context.WithValue(ctx, privateKey{}, p), p
}

// round starts a round of calls and says whether private text is in the run by now.
func (p *private) round() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held = p.held || p.returning
	p.others = p.others || p.othersReturning
	return p.held
}

// read notes that a tool gave back text other people wrote, private or public, in this round.
func (p *private) read() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.othersReturning = true
}

// ever says whether the run held private text at any point, and whether it read any text other
// people wrote, this round's results included.
func (p *private) ever() (held, others bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held || p.returning, p.others || p.othersReturning
}

// returned notes that a tool gave private text back in this round.
func (p *private) returned() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.returning = true
}

// HoldsPrivate says whether the run a tool is called in already holds private text other people
// wrote: chat excerpts, or the result of an earlier tool that is Untrusted and not Public.
func HoldsPrivate(ctx context.Context) bool {
	p, ok := ctx.Value(privateKey{}).(*private)
	if !ok {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// ReadOthers says whether the run a tool is called in already holds any text other people wrote:
// private text, or the result of an earlier Untrusted tool, a public page or search results
// included. A tool uses it to refuse what would act later with nobody watching, such as a reminder
// that asks Kaya to do something, which text planted in a chat or on a page could otherwise set.
func ReadOthers(ctx context.Context) bool {
	p, ok := ctx.Value(privateKey{}).(*private)
	if !ok {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.others
}

// CollectPrivate returns ctx as a run that holds private text (and so other people's text) or
// not, for running a tool outside the loop, as tests do.
func CollectPrivate(ctx context.Context, held bool) context.Context {
	ctx, _ = withPrivate(ctx, held)
	return ctx
}

// CollectOthers returns ctx as a run that read other people's public text, such as a page, and no
// private text, for tests.
func CollectOthers(ctx context.Context) context.Context {
	ctx, p := withPrivate(ctx, false)
	p.others = true
	return ctx
}

type ownerKey struct{}

// OwnerWrote says whether link is one DJ wrote himself in the words this run was given.
func OwnerWrote(ctx context.Context, link string) bool {
	owner, _ := ctx.Value(ownerKey{}).(string)
	key := linkKey(link)
	if key == "" {
		return false
	}
	for _, l := range linksIn(owner) {
		if linkKey(l) == key {
			return true
		}
	}
	return false
}

// WithOwnerWords returns ctx carrying what DJ wrote, for running a tool outside the loop.
func WithOwnerWords(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

// StrangeLinks is the links in text that DJ did not write and that are not among known, each
// once, in the order they appear.
func StrangeLinks(text, owner string, known []string) []string {
	ok := map[string]bool{}
	for _, l := range append(linksIn(owner), known...) {
		ok[linkKey(l)] = true
	}
	var out []string
	for _, l := range linksIn(text) {
		if key := linkKey(l); key != "" && !ok[key] {
			ok[key] = true
			out = append(out, l)
		}
	}
	return out
}

const outboundRefused = "Not run: this message already brought in private text other people wrote (their chats, tasks or calendar), " +
	"and after that nothing is looked up, opened or sent outside in the same message. Answer from what you have. If they " +
	"also want that, tell them to send it as a message of its own."

// NotOwnerWord is the first word of three letters or more in text that DJ did not write in the
// words this run was given; "" when he wrote every one.
func NotOwnerWord(ctx context.Context, text string) string {
	owner, _ := ctx.Value(ownerKey{}).(string)
	said := map[string]bool{}
	for _, w := range words(owner) {
		said[w] = true
	}
	for _, w := range words(text) {
		if len([]rune(w)) >= 3 && !said[w] {
			return w
		}
	}
	return ""
}

// OwnerSaid says whether DJ wrote s, such as an address, in the words this run was given, letter
// case aside.
func OwnerSaid(ctx context.Context, s string) bool {
	owner, _ := ctx.Value(ownerKey{}).(string)
	s = strings.ToLower(strings.TrimSpace(s))
	return s != "" && strings.Contains(strings.ToLower(owner), s)
}
