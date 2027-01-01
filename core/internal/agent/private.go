package agent

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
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

// NotePrivate records that the tool being called read private text other people wrote, for a
// tool that proposes and so returns no result of its own to be counted: answering a mail reads
// it. From the next round on the run is private.
func NotePrivate(ctx context.Context) {
	if p, ok := ctx.Value(privateKey{}).(*private); ok {
		p.read()
		p.returned()
	}
}

// Noted says whether the run ctx belongs to has held private text, and any text other people
// wrote, so far, what tools read in the round under way included.
func Noted(ctx context.Context) (held, others bool) {
	if p, ok := ctx.Value(privateKey{}).(*private); ok {
		return p.ever()
	}
	return false, false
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
	owner := OwnerWords(ctx)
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

// OwnerWords is what DJ wrote in the words this run was given, not masked.
func OwnerWords(ctx context.Context) string {
	owner, _ := ctx.Value(ownerKey{}).(string)
	return owner
}

type latestKey struct{}

// WithLatest returns ctx carrying the message DJ sent now, and nothing of what he wrote before it.
func WithLatest(ctx context.Context, message string) context.Context {
	return context.WithValue(ctx, latestKey{}, message)
}

// Latest is the message DJ sent now; "" when the run answers none.
func Latest(ctx context.Context) string {
	latest, _ := ctx.Value(latestKey{}).(string)
	return latest
}

type askedKey struct{}

// WithAskedAt returns ctx carrying when DJ sent the message being answered.
func WithAskedAt(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, askedKey{}, at)
}

// AskedAt is when DJ sent the message being answered, zero when that is not known.
func AskedAt(ctx context.Context) time.Time {
	at, _ := ctx.Value(askedKey{}).(time.Time)
	return at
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

const outboundRefused = "Not run: this message already brought in private text other people wrote (their chats, tasks, calendar or mail), " +
	"and after that nothing is looked up, opened or sent outside in the same message. Answer from what you have. If they " +
	"also want that, tell them to send it as a message of its own."

// NotOwnerWord is the first word of three letters or more in text that DJ did not write in the
// words this run was given; "" when he wrote every one.
func NotOwnerWord(ctx context.Context, text string) string {
	owner := OwnerWords(ctx)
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

// addressRe finds what could be an email address in free text.
var addressRe = regexp.MustCompile(`[^\s<>,;:"'()\[\]]+@[^\s<>,;:"'()\[\]]+`)

// OwnerWroteAddress says whether DJ wrote exactly this email address in the words this run was
// given, letter case aside. A longer address that only holds it, or a shorter one inside it, does
// not count.
func OwnerWroteAddress(ctx context.Context, address string) bool {
	owner := OwnerWords(ctx)
	address = strings.ToLower(strings.TrimSpace(address))
	if address == "" {
		return false
	}
	for _, found := range addressRe.FindAllString(owner, -1) {
		if strings.ToLower(strings.TrimRight(found, ".!?")) == address {
			return true
		}
	}
	return false
}

// OwnerWroteToken says whether DJ wrote this run of characters, such as a number or a code, as a whole
// word in the words this run was given, letter case aside.
func OwnerWroteToken(ctx context.Context, token string) bool {
	owner, _ := ctx.Value(ownerKey{}).(string)
	token = strings.ToLower(strings.Trim(token, ".,;:!?()[]\"'"))
	if token == "" {
		return false
	}
	for _, w := range strings.Fields(strings.ToLower(owner)) {
		if strings.Trim(w, ".,;:!?()[]\"'") == token {
			return true
		}
	}
	return false
}

var numberRe = regexp.MustCompile(`\pN+`)

// OwnerWroteNumber says whether DJ wrote exactly this run of digits in the words this run was
// given, whatever stood around it: "2500" is his in "Rs.2500/-", and "250" or "25000" are not.
func OwnerWroteNumber(ctx context.Context, number string) bool {
	owner, _ := ctx.Value(ownerKey{}).(string)
	return number != "" && slices.Contains(numberRe.FindAllString(owner, -1), number)
}

// LinksIn is the links written in text, as the link checks see them: with or without a scheme,
// bare host names and numeric addresses included.
func LinksIn(text string) []string { return linksIn(text) }

// LinkHost is the host of a link, lower case, without "www."; "" for what is no link.
func LinkHost(link string) string {
	key := linkKey(link)
	// A browser reads a backslash as a slash, so the host ends there too.
	if i := strings.IndexAny(key, "/?#\\"); i >= 0 {
		key = key[:i]
	}
	if i := strings.LastIndex(key, "@"); i >= 0 {
		key = key[i+1:]
	}
	if i := strings.Index(key, ":"); i >= 0 {
		key = key[:i]
	}
	return key
}
