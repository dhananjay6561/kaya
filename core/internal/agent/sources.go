package agent

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

type sourcesKey struct{}

type sources struct {
	mu       sync.Mutex
	links    []string
	evidence []Shown
}

// Shown is public text a tool showed the model, such as a search result's title and snippet, and
// the link it came from.
type Shown struct{ Link, Text string }

// Cite numbers a link for this run, so a tool can label a result [n] and the answer can cite it
// by that number: the same link always gets the same number, and results of two calls never share
// one. Outside a run it returns 0.
func Cite(ctx context.Context, link string) int {
	s, ok := ctx.Value(sourcesKey{}).(*sources)
	if !ok {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.links, link); i >= 0 {
		return i + 1
	}
	s.links = append(s.links, link)
	return len(s.links)
}

// Witness keeps public text a tool showed the model, such as a search result's title and
// snippet, with the link it came from, so the answer can be checked against it: a name or a
// price the model gives that no tool showed it was made up. Outside a run it does nothing.
func Witness(ctx context.Context, link, text string) {
	s, ok := ctx.Value(sourcesKey{}).(*sources)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evidence = append(s.evidence, Shown{Link: link, Text: text})
}

func withSources(ctx context.Context) (context.Context, *sources) {
	s := &sources{}
	return context.WithValue(ctx, sourcesKey{}, s), s
}

func (s *sources) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.links)
}

func (s *sources) witnessed() []Shown {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.evidence)
}

// CollectSources returns ctx numbering cited links, and a function that reads them, for running
// a tool outside the loop, as tests do.
func CollectSources(ctx context.Context) (context.Context, func() []string) {
	ctx, s := withSources(ctx)
	return ctx, s.all
}

// unknownLink is the first Links argument that is neither a link DJ wrote nor one a tool
// returned in this run, or the first link inside a LinksIn argument that is neither; "" when
// every one is known.
func unknownLink(ctx context.Context, tool Tool, args any, owner string) string {
	fields, _ := args.(map[string]any)
	known := map[string]bool{}
	if s, ok := ctx.Value(sourcesKey{}).(*sources); ok {
		for _, k := range s.all() {
			known[linkKey(k)] = true
		}
	}
	for _, l := range linksIn(owner) {
		known[linkKey(l)] = true
	}
	delete(known, "")
	for _, name := range tool.Links {
		value, _ := fields[name].(string)
		if !known[linkKey(value)] {
			return value
		}
	}
	for _, name := range tool.LinksIn {
		value, _ := fields[name].(string)
		for _, l := range linksIn(value) {
			if !known[linkKey(l)] {
				return l
			}
		}
	}
	return ""
}

// linkRe finds what could be a link in free text: an address with a scheme or "www.", or a host
// name with a dot and a top-level name of letters, with whatever path follows.
var linkRe = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s<>"']+|(?:[\pL\pN-]+\.)+\pL{2,}(?:[/?#:][^\s<>"']*)?|\b\d{1,3}(?:\.\d{1,3}){3}(?:[/?#:][^\s<>"']*)?`)

// linksIn is the links written in text, with the punctuation a sentence puts after one cut off.
func linksIn(text string) []string {
	// Marks that show as nothing are dropped first, so one cannot split a link in two for this
	// check and be stripped later to leave it whole.
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)
	found := linkRe.FindAllString(text, -1)
	for i, l := range found {
		found[i] = strings.TrimRight(l, ".,;:!?)]}")
	}
	return found
}

// linkKey is a link written the way two copies of it compare: no scheme, no "www." in front of
// the host, the host in lower case, no fragment and no trailing slash. The path and the query are
// kept exactly as written, case included, so no changed letter or added word can carry anything
// out in a link that still passes for a known one. It is "" for what is no link.
func linkKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, " \t\n") {
		return ""
	}
	lower := strings.ToLower(s)
	for _, scheme := range []string{"https://", "http://"} {
		if strings.HasPrefix(lower, scheme) {
			s = s[len(scheme):]
			break
		}
	}
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	host, rest := s, ""
	if i := strings.IndexAny(s, "/?"); i >= 0 {
		host, rest = s[:i], s[i:]
	}
	host = strings.TrimPrefix(strings.ToLower(host), "www.")
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	return host + strings.TrimRight(rest, "/")
}
