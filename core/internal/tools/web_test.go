package tools

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/masking"
	"github.com/dhananjay6561/kaya/core/internal/web"
)

type searcher struct {
	query, within string
	limit         int
	results       []web.Result
	err           error
}

func (s *searcher) Search(_ context.Context, query, within string, limit int) ([]web.Result, error) {
	s.query, s.within, s.limit = query, within, limit
	return s.results, s.err
}

func private(s string) bool { return masking.NewSession().Mask(s, "") != s }

func TestWebSearchListsResultsWithTheirLinks(t *testing.T) {
	s := &searcher{results: []web.Result{
		{
			Title: "iPhone 17 price in India", URL: "https://shop.example/iphone-17", Snippet: "Starts at Rs 82,900.",
			Published: time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC),
		},
		{Title: "Untitled", URL: "https://www.news.example/a"},
	}}
	got, err := run(t, WebSearch(s, private, kolkata(t), nil), `{"query":"  iphone 17 price india "}`)
	if err != nil {
		t.Fatal(err)
	}
	want := "[1] iPhone 17 price in India (shop.example, 27 Nov 2026)\nStarts at Rs 82,900.\n" +
		"[2] Untitled (news.example)"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if s.query != "iphone 17 price india" || s.within != "" || s.limit != webResults {
		t.Fatalf("asked %+v", s)
	}
}

func TestWebSearchSaysWhenNothingWasFound(t *testing.T) {
	got, err := run(t, WebSearch(&searcher{}, private, time.UTC, nil), `{"query":"zzqx"}`)
	if err != nil || got != `Nothing found for "zzqx".` {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestWebSearchNeverSendsAPrivateDetail(t *testing.T) {
	for _, q := range []string{"who owns +91 98765 43210", "priya.sharma@example.com linkedin"} {
		s := &searcher{}
		_, err := run(t, WebSearch(s, private, time.UTC, nil), `{"query":"`+q+`"}`)
		var problem *agent.Problem
		if !errors.As(err, &problem) || s.query != "" {
			t.Errorf("%q: searched %q, err %v", q, s.query, err)
		}
	}
}

func TestWebSearchTellsTheModelWhenSearchIsDown(t *testing.T) {
	for _, cause := range []error{web.ErrNoEngines, web.ErrUnavailable} {
		_, err := run(t, WebSearch(&searcher{err: cause}, private, time.UTC, nil), `{"query":"news"}`)
		var problem *agent.Problem
		if !errors.As(err, &problem) || !strings.Contains(problem.Message, "not working") {
			t.Errorf("%v: got %v", cause, err)
		}
	}
	other := errors.New("boom")
	if _, err := run(t, WebSearch(&searcher{err: other}, private, time.UTC, nil), `{"query":"news"}`); !errors.Is(err, other) {
		t.Errorf("got %v", err)
	}
}

func TestWebSearchNumbersResultsForTheWholeRun(t *testing.T) {
	ctx, cited := agent.CollectSources(bg)
	agent.Cite(ctx, "https://earlier.example/")
	s := &searcher{results: []web.Result{{Title: "A", URL: "https://a.example/"}, {Title: "Earlier", URL: "https://earlier.example/"}}}
	tool := WebSearch(s, private, time.UTC, nil)
	got, err := tool.Run(ctx, []byte(`{"query":"q"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got != "[2] A (a.example)\n[1] Earlier (earlier.example)" {
		t.Fatalf("got %q", got)
	}
	if links := cited(); len(links) != 2 || links[1] != "https://a.example/" {
		t.Fatalf("cited %v", links)
	}
}

type pages map[string]web.Page

func (p pages) Fetch(_ context.Context, link string) (web.Page, error) {
	page, ok := p[link]
	if !ok {
		return web.Page{}, &web.PageError{Status: 403}
	}
	return page, nil
}

func TestWebSearchReadsTheBestPageItself(t *testing.T) {
	s := &searcher{results: []web.Result{
		{Title: "Dal makhani near you - Swiggy", URL: "https://www.swiggy.com/x", Snippet: "Order online"},
		{Title: "Dal Makhani Restaurants in HSR - Zomato", URL: "https://www.zomato.com/hsr/dal-makhani", Snippet: "View restaurants"},
		{Title: "Flats in HSR", URL: "https://flats.example/hsr"},
	}}
	read := &Reading{
		Fetcher: pages{"https://www.zomato.com/hsr/dal-makhani": {Title: "Dal Makhani Restaurants in HSR", Text: "Makhani Darbar\n₹100 for one\n15-20 min"}},
		Model:   llm.NewStub(llm.StubOptions{Reply: func(llm.Request) string { return "Makhani Darbar: ₹100 for one, 15-20 min" }}),
	}
	ctx, _ := agent.CollectSources(context.Background())
	got, err := WebSearch(s, private, time.UTC, read).Run(ctx, []byte(`{"query":"dal makhani hsr under 150"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "Read for you:\n[2] Dal Makhani Restaurants in HSR (zomato.com):\nMakhani Darbar: ₹100 for one, 15-20 min\n\nOther results:\n[1] Dal makhani near you - Swiggy") {
		t.Fatalf("got %q", got)
	}
	none := &Reading{Fetcher: pages{}, Model: read.Model}
	if got, _ := WebSearch(s, private, time.UTC, none).Run(context.Background(), []byte(`{"query":"q"}`)); strings.Contains(got, "Read for you") {
		t.Fatalf("no page could be read, yet: %q", got)
	}
}

func TestTheMostRelevantResultIsReadFirst(t *testing.T) {
	found := []web.Result{
		{Title: "All Stocks Under 150 Rs", URL: "https://dhan.co/stocks-under-150"},
		{Title: "Buy Rice Online", URL: "https://blinkit.com/rice", Snippet: "delivery in minutes"},
		{Title: "Dal Makhani Restaurants in HSR", URL: "https://www.zomato.com/bangalore/delivery-in-hsr/dish-dal-makhani", Snippet: "Order dal makhani online"},
		{Title: "HSR Layout dal makhani", URL: "https://magicpin.in/hsr", Snippet: "dal makhani delivery"},
	}
	if got := relevant("dal makhani HSR Layout delivery", found); !slices.Equal(got, []int{3, 2}) {
		t.Fatalf("order %v", got)
	}
}

func TestWordsEveryResultSharesCountForLittle(t *testing.T) {
	found := []web.Result{
		{Title: "Project HSR Layout flats", URL: "https://magicbricks.example/hsr-layout", Snippet: "HSR Layout price 1.6 Cr"},
		{Title: "Houses in HSR Layout", URL: "https://housing.example/hsr-layout", Snippet: "HSR Layout price"},
		{Title: "Dal Makhani in HSR", URL: "https://zomato.example/hsr/dal-makhani", Snippet: "dal makhani delivery"},
	}
	if got := relevant("dal makhani delivery HSR Layout price under 150", found); got[0] != 2 {
		t.Fatalf("order %v", got)
	}
}

func TestWebSearchReadsTwoSites(t *testing.T) {
	s := &searcher{results: []web.Result{
		{Title: "Best earbuds under 3000 - Geekman", URL: "https://geekman.example/earbuds-3000", Snippet: "best earbuds under 3000"},
		{Title: "Earbuds under 3000 part 2 - Geekman", URL: "https://geekman.example/earbuds-3000-2", Snippet: "best earbuds under 3000"},
		{Title: "Best earbuds under 3000 - Smartprix", URL: "https://smartprix.example/earbuds", Snippet: "best earbuds under 3000"},
	}}
	read := &Reading{
		Fetcher: pages{
			"https://geekman.example/earbuds-3000":   {Title: "Geekman", Text: "Realme Buds T500 Pro ₹2,999"},
			"https://geekman.example/earbuds-3000-2": {Title: "Geekman 2", Text: "CMF Buds 2 ₹2,799"},
			"https://smartprix.example/earbuds":      {Title: "Smartprix", Text: "OnePlus Nord Buds 3 Pro ₹3,099"},
		},
		Model: llm.NewStub(llm.StubOptions{Reply: func(r llm.Request) string {
			c := r.Messages[1].Content
			return c[strings.LastIndex(c, "\n")+1:]
		}}),
	}
	got, err := WebSearch(s, private, time.UTC, read).Run(context.Background(), []byte(`{"query":"best earbuds under 3000"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Realme Buds T500 Pro ₹2,999") || !strings.Contains(got, "OnePlus Nord Buds 3 Pro ₹3,099") || strings.Contains(got, "CMF Buds 2 ₹2,799") {
		t.Fatalf("got %q", got)
	}
}
