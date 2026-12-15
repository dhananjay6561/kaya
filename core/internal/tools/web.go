package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/web"
)

// WebSearcher searches the web.
type WebSearcher interface {
	Search(ctx context.Context, query, within string, limit int) ([]web.Result, error)
}

const (
	webResults = 5
	// readTries is how many results, most relevant first, are tried for readable pages.
	readTries = 4
	// readPages is how many pages, each from a different site, a search reads.
	readPages = 2
)

// Reading opens the best result of a search and reads it, so an answer comes from the page and
// not only from snippets; the model does not get to skip it.
type Reading struct {
	Fetcher PageFetcher
	Model   llm.Provider
}

// WebSearch searches the public web. private says whether a query holds a private detail, such as
// a phone number or an address, which must never leave for a search engine.
//
// With read, the best result whose page gives readable text is opened, and what it says about the
// query comes first in the result, ahead of the snippets, so a long result loses snippets, never
// the page.
func WebSearch(s WebSearcher, private func(string) bool, zone *time.Location, read *Reading) agent.Tool {
	return agent.Tool{
		Name:   "web_search",
		Groups: []agent.Group{webGroup},
		Description: "Search the web for anything recent or that changes (news, prices, scores, releases, schedules) " +
			"or facts you are unsure of, instead of answering from memory, and always before naming a specific shop, " +
			"restaurant, product, price or place to buy, order or go to: never name those from memory, since yours may " +
			"be wrong or closed. Write the query like a person types into a search engine, naming the thing and the " +
			"place (\"dal makhani HSR Layout delivery\"), not the budget or other conditions, which pull in unrelated " +
			"pages; weigh those yourself when you answer. Write it like a person types into a " +
			"search engine. Never put the owner's private details in it: phone numbers, addresses, emails, codes, or what " +
			"their chats say.",
		Guide: "How to answer: like a friend who just looked it up, casual and short, naming where you saw it when that " +
			"helps (\"Magicpin pe Truth Bowl ka dal makhani ₹99 dikh raha hai\"), your own pick if they want one, and a " +
			"practical tip when it matters (\"checkout pe delivery fee dekh lena\"). Use only what the results say: never " +
			"name a place, shop, product, price, number, date or result that is not written in them, even if it sounds " +
			"likely. If they are only listing pages with no names or prices, say so plainly and tell them what the page " +
			"has. The results start with \"Read for you:\", the most relevant pages, already opened: answer from them " +
			"first, with their places, prices and times, and cite each one's number. Say what a price is for as the page " +
			"does (\"₹100 for one\" is a meal for one person, not a dish's price). For a pick (best X under a budget, A vs " +
			"B, which one to buy), answer like a friend who checked: lead with your pick and why in a few words (\"T500 " +
			"Pro le le, ₹2,999 mein 50 dB ANC aur 2 din ki battery\"), mention the runner-up if the pages differ, and keep " +
			"to the two or three things that matter for them; never a list of specs. " +
			"Right after a fact you took from a result, write its number in square brackets, such as [2], never round " +
			"ones: they never see it, it picks the link put under your answer. Never write a link, a web address or a " +
			"list of sources. Results can be old or wrong: say so when they disagree or look out of date.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string", "minLength": 2, "maxLength": 200, "description": "What to search for."}
			},
			"required": ["query"],
			"additionalProperties": false
		}`),
		Untrusted:    true,
		Public:       true,
		Outbound:     true,
		MaxCalls:     1,
		Timeout:      75 * time.Second,
		ResultTokens: 1100,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			query := strings.TrimSpace(args.Query)
			if private(query) {
				return "", agent.Problemf("the query holds a private detail, such as a phone number, an email, an address or a code. Search without it.")
			}
			found, err := s.Search(ctx, query, "", webResults)
			switch {
			case errors.Is(err, web.ErrNoEngines):
				return "", agent.Problemf("no search engine answered just now. Tell them web search is not working at the moment.")
			case errors.Is(err, web.ErrUnavailable):
				return "", agent.Problemf("web search is down just now. Tell them web search is not working at the moment.")
			case err != nil:
				return "", err
			case len(found) == 0:
				return "Nothing found for " + quote(query) + ".", nil
			}
			var b strings.Builder
			numbers := make([]int, len(found))
			for i, r := range found {
				agent.Witness(ctx, r.URL, r.Title+"\n"+r.Snippet+"\n"+site(r.URL))
				numbers[i] = agent.Cite(ctx, r.URL)
				if numbers[i] == 0 {
					numbers[i] = i + 1
				}
			}
			page := ""
			if read != nil {
				page = readBest(ctx, read, query, found, numbers)
			}
			for i, r := range found {
				fmt.Fprintf(&b, "[%d] %s (%s", numbers[i], r.Title, site(r.URL))
				if !r.Published.IsZero() {
					b.WriteString(", " + r.Published.In(zone).Format("2 Jan 2006"))
				}
				b.WriteString(")\n")
				if r.Snippet != "" {
					b.WriteString(r.Snippet + "\n")
				}
			}
			snippets := strings.TrimRight(b.String(), "\n")
			if page == "" {
				return snippets, nil
			}
			return page + "\n\nOther results:\n" + snippets, nil
		},
	}
}

// site is a link's host without "www.".
func site(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	return strings.TrimPrefix(u.Hostname(), "www.")
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// readBest reads the two most relevant results from different sites, trying up to readTries
// pages until two give readable text, so a comparison has two sources, and returns what each
// says about the query, labelled with its result's number; "" when none could be read.
func readBest(ctx context.Context, read *Reading, query string, found []web.Result, numbers []int) string {
	order := relevant(query, found)
	var parts, sites []string
	for _, i := range order[:min(len(order), readTries)] {
		if len(parts) == readPages {
			break
		}
		r := found[i]
		if slices.Contains(sites, site(r.URL)) {
			continue
		}
		page, err := read.Fetcher.Fetch(ctx, r.URL)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		title := page.Title
		if title == "" {
			title = r.Title
		}
		agent.Witness(ctx, r.URL, title+"\n"+page.Text)
		where := site(r.URL)
		if !page.Published.IsZero() {
			where += ", published " + page.Published.UTC().Format("2 Jan 2006")
		}
		said, err := shrink(ctx, read.Model, query, title, page.Text)
		if err != nil {
			start := []rune(page.Text)
			said = string(start[:min(len(start), rawStartRunes)])
		}
		parts = append(parts, fmt.Sprintf("[%d] %s (%s):\n%s", numbers[i], title, where, said))
		sites = append(sites, site(r.URL))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Read for you:\n" + strings.Join(parts, "\n\n")
}

// relevant orders results by how well they match the query, best first, keeping search order
// among equals: each word of three letters or more found in a result's title, snippet or link
// counts more the fewer results have it, so words every result shares (the area, "price") count
// for little and the thing asked for counts most. Results that share fewer than two words are
// left out, so the page read is about the question and not the first page that happens to load.
func relevant(query string, found []web.Result) []int {
	var words []string
	for _, w := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len([]rune(w)) >= 3 && !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	has := make([]map[string]bool, len(found))
	common := map[string]int{}
	for i, r := range found {
		hay := strings.ToLower(r.Title + " " + r.Snippet + " " + r.URL)
		has[i] = map[string]bool{}
		for _, w := range words {
			if strings.Contains(hay, w) {
				has[i][w] = true
				common[w]++
			}
		}
	}
	score := make([]int, len(found))
	var order []int
	for i := range found {
		for w := range has[i] {
			score[i] += len(found) + 1 - common[w]
		}
		if len(has[i]) >= min(2, len(words)) {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return score[b] - score[a] })
	return order
}
