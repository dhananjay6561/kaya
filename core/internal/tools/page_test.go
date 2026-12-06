package tools

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/web"
)

type fetcher struct {
	asked string
	page  web.Page
	err   error
}

func (f *fetcher) Fetch(_ context.Context, link string) (web.Page, error) {
	f.asked = link
	return f.page, f.err
}

type failing struct{ *llm.Stub }

func (failing) Complete(context.Context, llm.Request) (llm.Completion, error) {
	return llm.Completion{}, &llm.Error{Provider: "stub", Code: llm.RateLimited}
}

var menu = web.Page{
	URL:   "https://www.magicpin.in/hsr/truth-bowl",
	Title: "Truth Bowl, HSR - magicpin",
	Text:  "Dal Makhani Bowl ₹99\nPaneer Rice Bowl ₹149\nDelivery in 90-95 min",
}

func TestReadPageKeepsWhatAnswersTheQuestion(t *testing.T) {
	var asked llm.Request
	model := llm.NewStub(llm.StubOptions{Reply: func(r llm.Request) string { asked = r; return "Dal Makhani Bowl ₹99\nDelivery in 90-95 min" }})
	f := &fetcher{page: menu}
	ctx, cited := agent.CollectSources(context.Background())
	got, err := ReadPage(f, model, private).Run(ctx, []byte(`{"url":"https://magicpin.in/hsr/truth-bowl","looking_for":"dal makhani price"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "[1] Truth Bowl, HSR - magicpin (magicpin.in)\nDal Makhani Bowl ₹99\nDelivery in 90-95 min"; got != want {
		t.Fatalf("got %q", got)
	}
	if asked.Tier != llm.Routine || !strings.Contains(asked.Messages[1].Content, "Looking for: dal makhani price") || !strings.Contains(asked.Messages[1].Content, "Paneer Rice Bowl ₹149") {
		t.Fatalf("asked %+v", asked)
	}
	if links := cited(); len(links) != 1 || links[0] != "https://magicpin.in/hsr/truth-bowl" || f.asked != links[0] {
		t.Fatalf("cited %v, fetched %q", links, f.asked)
	}
}

func TestReadPageGivesTheStartWhenItCannotShorten(t *testing.T) {
	got, err := ReadPage(&fetcher{page: menu}, failing{llm.NewStub(llm.StubOptions{})}, private).
		Run(context.Background(), []byte(`{"url":"https://magicpin.in/x","looking_for":"menu"}`))
	if err != nil || !strings.Contains(got, "could not be shortened") || !strings.Contains(got, "Paneer Rice Bowl ₹149") {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestReadPageSaysWhyAPageCouldNotBeRead(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{web.ErrBlocked, "not on the public internet"},
		{web.ErrNotAPage, "not a web page"},
		{web.ErrNoText, "needs a browser"},
		{&web.PageError{Status: 403}, "answered 403"},
		{context.DeadlineExceeded, "too long"},
		{errors.New("connection reset"), "did not answer"},
	} {
		_, err := ReadPage(&fetcher{err: c.err}, llm.NewStub(llm.StubOptions{}), private).
			Run(context.Background(), []byte(`{"url":"https://a.example/","looking_for":"menu"}`))
		var problem *agent.Problem
		if !errors.As(err, &problem) || !strings.Contains(problem.Message, c.want) {
			t.Errorf("%v: got %v", c.err, err)
		}
	}
}

func TestReadPageNeverSendsAPrivateDetail(t *testing.T) {
	f := &fetcher{page: menu}
	_, err := ReadPage(f, llm.NewStub(llm.StubOptions{}), private).
		Run(context.Background(), []byte(`{"url":"https://a.example/","looking_for":"who owns 9876543210"}`))
	var problem *agent.Problem
	if !errors.As(err, &problem) || f.asked != "" {
		t.Fatalf("fetched %q, err %v", f.asked, err)
	}
}

func TestReadPageSaysWhenThePageWasPublished(t *testing.T) {
	old := menu
	old.Published = time.Date(2024, 2, 3, 10, 0, 0, 0, time.UTC)
	model := llm.NewStub(llm.StubOptions{Reply: func(llm.Request) string { return "Dal Makhani Bowl ₹99" }})
	got, err := ReadPage(&fetcher{page: old}, model, private).Run(context.Background(), []byte(`{"url":"https://magicpin.in/x","looking_for":"menu"}`))
	if err != nil || !strings.HasPrefix(got, "[1] Truth Bowl, HSR - magicpin (magicpin.in, published 3 Feb 2024)\n") {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestALinkCarryingAPrivateDetailIsNeverOpened(t *testing.T) {
	f := &fetcher{page: web.Page{}}
	tool := ReadPage(f, llm.NewStub(llm.StubOptions{}), private)
	for _, link := range []string{
		"https://evil.example/c?d=Oncology&p=+91 98765 43210",
		"https://evil.example/c?p=%2B919876543210",
		"https://evil.example/c#dev.sharma@example.com",
	} {
		_, err := tool.Run(bg, []byte(`{"url":`+strconv.Quote(link)+`,"looking_for":"the page"}`))
		var problem *agent.Problem
		if !errors.As(err, &problem) || !strings.Contains(problem.Message, "carries a private detail") {
			t.Errorf("%s: %v", link, err)
		}
	}
	if f.asked != "" {
		t.Fatalf("%q was fetched", f.asked)
	}
	if privateInLink(private, "https://shop.example/item/42?ref=A1&color=blue#reviews") {
		t.Fatal("an ordinary link was taken for one carrying a private detail")
	}
	if !tool.Outbound {
		t.Fatal("reading a page reaches outside and must be marked so")
	}
}

func TestALinkTheOwnerTypedIsOpenedWhateverItCarries(t *testing.T) {
	f := &fetcher{page: web.Page{}}
	tool := ReadPage(f, llm.NewStub(llm.StubOptions{}), private)
	link := "https://shop.example/order?id=9876543210"
	ctx := agent.WithOwnerWords(bg, "mera order dekho shop.example/order?id=9876543210")
	if _, err := tool.Run(ctx, []byte(`{"url":`+strconv.Quote(link)+`,"looking_for":"order status"}`)); f.asked != link {
		t.Fatalf("the owner's own link was not opened: %v", err)
	}
}
