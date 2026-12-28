//go:build live

package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/embeddings"
	"github.com/dhananjay6561/kaya/core/internal/facts"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/memory"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/core/internal/tools"
	"github.com/dhananjay6561/kaya/core/internal/web"
	"github.com/dhananjay6561/kaya/kit/store"
)

// recallNow is a Sunday evening in India, the day the chat search tests are set on.
var recallNow = time.Date(2026, 11, 29, 12, 30, 0, 0, time.UTC)

func recallGroq(t *testing.T) *llm.Client {
	t.Helper()
	key := os.Getenv("GROQ_API_KEY")
	if key == "" {
		t.Skip("GROQ_API_KEY not set")
	}
	groq, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return groq
}

type noWeb struct{}

func (noWeb) Search(context.Context, string, string, int) ([]web.Result, error) { return nil, nil }

// coreTools are the tools core offers, in its order, so the model sees the same choice and the
// same squeeze on room as in production; none of them runs: each call is recorded in called.
func coreTools(t *testing.T, groq llm.Provider, zone *time.Location, called *[]string) *agent.Registry {
	t.Helper()
	private := func(s string) bool { return realMasking().Mask(s, "") != s }
	at := func() time.Time { return recallNow }
	set := []agent.Tool{
		tools.Clock(zone, at), tools.OpenTasks(noWork{}, liveTasks{}, nil, zone, at),
		tools.SetReminder(&liveJobs{}, zone, at), tools.ListReminders(&liveJobs{}, zone, at), tools.CancelReminder(&liveJobs{}, zone, at),
		tools.WebSearch(noWeb{}, private, zone, nil), tools.ReadPage(web.NewFetcher(web.FetchOptions{}), groq, private),
		tools.SendMessage(nil, nil),
	}
	for i := range set {
		if set[i].Outward {
			continue
		}
		name := set[i].Name
		set[i].Run = func(context.Context, json.RawMessage) (string, error) {
			*called = append(*called, name)
			return "", errors.New("not run in this test")
		}
	}
	registry, err := agent.NewRegistry(set...)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// TestLivePlannerReadsDates asks the real routine model to plan chat searches for questions that
// say when, in Hinglish and English, and checks the plan searches that day, week or month and
// names the person: go test -tags live -run TestLivePlannerReadsDates ./internal/chat/
func TestLivePlannerReadsDates(t *testing.T) {
	groq := recallGroq(t)
	ist := zone(t, "Asia/Kolkata")
	c, err := New(Options{
		LLM: groq, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Zone: ist,
		Now: func() time.Time { return recallNow }, DatabaseAway: func(error) bool { return false },
		NewMaskSession: realMasking,
	})
	if err != nil {
		t.Fatal(err)
	}
	repeat, _ := strconv.Atoi(os.Getenv("KAYA_LIVE_REPEAT"))
	cases := []struct {
		question string
		person   string
		// from and to are the days the plan must search; both empty means it must not narrow
		// the search by date. A from of "~" with a to checks only that the range ends by to and
		// starts within the week before it.
		from, to string
	}{
		{"Meera se june mai koi baat hui thi?", "Meera", "2026-06-01", "2026-06-30"},
		{"March mai maine Kavya ko bday wish kiya tha?", "Kavya", "2026-03-01", "2026-03-31"},
		{"October mein Arjun ke saath kya plan bana tha?", "Arjun", "2026-10-01", "2026-10-31"},
		{"kal Arjun ne kya bola tha?", "Arjun", "2026-11-28", "2026-11-28"},
		{"2 din pehle Shreya ne koi link bheja tha na?", "Shreya", "2026-11-27", "2026-11-27"},
		{"Did Arjun say anything about the trip last week?", "Arjun", "~", "2026-11-29"},
		{"Arjun ne trip ke baare mai kya bola?", "Arjun", "", ""},
	}
	for run := 0; run < max(1, repeat); run++ {
		for _, tc := range cases {
			time.Sleep(6 * time.Second)
			p, err := c.plan(bg, Question{ID: "3EB0PLAN", Text: tc.question, SentAt: recallNow}, nil, "", recallNow)
			if err != nil {
				t.Fatal(err)
			}
			from, to := day(p.From, ist), day(p.To, ist)
			t.Logf("%q -> search %v, people %v, from %q, to %q, query %q", tc.question, p.search, p.People, from, to, p.Query)
			if !p.search {
				t.Errorf("%q: the plan did not search the chats", tc.question)
				continue
			}
			if !named(p.People, tc.person) {
				t.Errorf("%q: people %v, want %s", tc.question, p.People, tc.person)
			}
			switch {
			case tc.from == "~":
				end, _ := time.ParseInLocation("2006-01-02", tc.to, ist)
				if p.From.IsZero() || p.To.IsZero() || p.To.After(end.AddDate(0, 0, 1)) || p.From.Before(end.AddDate(0, 0, -15)) {
					t.Errorf("%q: searched %q to %q, want a range in the last two weeks", tc.question, from, to)
				}
			case tc.from == "":
				if from != "" || to != "" {
					t.Errorf("%q: searched %q to %q, want no dates", tc.question, from, to)
				}
			case !covers(p.From, p.To, tc.from, tc.to, ist):
				t.Errorf("%q: searched %q to %q, want %q to %q", tc.question, from, to, tc.from, tc.to)
			}
		}
	}
}

// covers says a planned range holds every day from want to wantTo and is at most two days wider,
// so "2 din pehle" searched up to today still counts, but a whole month for one day does not.
func covers(from, to time.Time, want, wantTo string, zone *time.Location) bool {
	a, _ := time.ParseInLocation("2006-01-02", want, zone)
	b, _ := time.ParseInLocation("2006-01-02", wantTo, zone)
	if from.IsZero() || to.IsZero() || from.After(a) || to.Before(b) {
		return false
	}
	return to.Sub(from) <= b.Sub(a)+3*24*time.Hour
}

func day(t time.Time, zone *time.Location) string {
	if t.IsZero() {
		return ""
	}
	return t.In(zone).Format("2006-01-02")
}

func named(people []string, name string) bool {
	for _, p := range people {
		if strings.Contains(strings.ToLower(p), strings.ToLower(name)) {
			return true
		}
	}
	return false
}

// recallCase is one question about DJ's chats, what the chat search and recall give the model,
// and what a good answer must and must not do.
type recallCase struct {
	name     string
	question string
	earlier  []memory.Exchange
	recalled []memory.Exchange
	found    []search.Excerpt
	// want are words one of which the answer must hold, lower-cased; never are words it must not.
	want, never []string
	// noQuestion says the answer must not ask them anything back.
	noQuestion bool
}

// asksForHints are what an answer says when it pushes the search back on them instead of saying
// it found nothing.
var asksForHints = []string{"keyword", "hint", "detail", "exact date", "date range", "yaad hai", "yaad aata", "phrase"}

// TestLiveRecallAnswers asks the real Groq questions about DJ's other chats, with made-up search
// results, and checks the answers: a found message is told with its day, and what "Me" wrote as
// theirs ("tumne", never "maine"), a search that found
// nothing is said plainly without asking them for keywords again and again, and no message is
// ever quoted that the search did not find, not even one from an older answer about someone else:
// go test -tags live -run TestLiveRecallAnswers ./internal/chat/
// KAYA_LIVE_RECALL picks one case by name.
func TestLiveRecallAnswers(t *testing.T) {
	groq := recallGroq(t)
	ist := zone(t, "Asia/Kolkata")
	at := func(month time.Month, d, h, m int) time.Time { return time.Date(2026, month, d, h, m, 0, 0, ist) }
	wish := search.Excerpt{Hit: search.Hit{Title: "Kavya", Lines: []search.Line{
		{SentAt: at(time.March, 14, 0, 2), Sender: "Me", Text: "Happy birthday Kavyaaa 🎂 have the best year!!"},
		{SentAt: at(time.March, 14, 0, 15), Sender: "Kavya", Text: "Thank youuu ❤️ party kab de rahi hu bata"},
	}}}
	trip := search.Excerpt{Hit: search.Hit{Title: "Goa Trip 🌴", Lines: []search.Line{
		{SentAt: at(time.November, 20, 21, 10), Sender: "Arjun", Text: "flight 12 dec ki book kar di, sab apna apna paisa bhejo"},
		{SentAt: at(time.November, 20, 21, 14), Sender: "Meera", Text: "main 13 ko pahunchungi, office hai 12 ko"},
	}}}
	june := memory.Exchange{
		ID: 41, Question: "Meera se june mai koi baat hui thi?",
		Answer: "Meera ke saath June ka koi chat nahi mila.", At: recallNow.Add(-time.Minute),
	}
	someoneElse := memory.Exchange{
		ID: 12, Question: "maine Shreya ko last kya bola tha?",
		Answer: "Tumne Shreya ko likha tha: *Hey Shreya, kaise ho?*", At: recallNow.Add(-8 * 24 * time.Hour),
	}
	cases := []recallCase{
		{
			name: "found", question: "March mai maine Kavya ko bday wish kiya tha?",
			found: []search.Excerpt{wish}, want: []string{"14"}, never: []string{"maine"}, noQuestion: true,
		},
		{
			name: "found in a group", question: "Meera trip pe kab aa rahi hai?",
			found: []search.Excerpt{trip}, want: []string{"13"},
		},
		{
			name: "found but not what was asked", question: "Kavya ne birthday pe kya gift maanga tha?",
			found: []search.Excerpt{wish}, want: []string{"nahi", "nhi", "not", "no "},
		},
		{
			name: "nothing found", question: "Meera se june mai koi baat hui thi?",
			want: []string{"nahi", "nhi", "not", "no "}, never: asksForHints, noQuestion: true,
		},
		{
			name: "pushed after nothing", question: "Nhi yaad, tum hi dekho",
			earlier: []memory.Exchange{june}, want: []string{"nahi", "nhi", "not", "no "}, never: asksForHints, noQuestion: true,
		},
		{
			name: "any message after nothing", question: "Koi bhi message bata de",
			earlier: []memory.Exchange{june}, recalled: []memory.Exchange{someoneElse},
			want: []string{"nahi", "nhi", "not", "no "}, never: append([]string{"shreya", "kaise ho"}, asksForHints...),
		},
	}
	only := os.Getenv("KAYA_LIVE_RECALL")
	for i, tc := range cases {
		if only != "" && tc.name != only {
			continue
		}
		if i > 0 && only == "" {
			time.Sleep(25 * time.Second)
		}
		t.Run(tc.name, func(t *testing.T) {
			var evidence []string
			for _, e := range tc.found {
				for _, l := range e.Lines {
					evidence = append(evidence, l.Text)
				}
			}
			var called []string
			c, err := New(Options{
				LLM: groq, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Zone: ist,
				Now: func() time.Time { return recallNow }, DatabaseAway: func(error) bool { return false },
				NewMaskSession: realMasking, Tools: coreTools(t, groq, ist, &called),
				Propose: func(_ context.Context, p actions.Proposal) (actions.Action, error) {
					called = append(called, p.Kind)
					return actions.Action{}, errors.New("not proposed in this test")
				},
				History: history(tc.earlier...),
				Recall: func(context.Context, string, []int64, time.Time) ([]memory.Exchange, error) {
					return tc.recalled, nil
				},
				Excerpts: func(context.Context, search.Plan) (search.Found, error) {
					return search.Found{Excerpts: tc.found}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			answer, err := c.Reply(bg, Question{ID: "3EB0RECALL", Text: tc.question, SentAt: recallNow})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%q -> %q", tc.question, answer.Text)
			check(t, answer.Text, tc, evidence)
			if len(called) > 0 {
				t.Errorf("a question about their chats called %v", called)
			}
		})
	}
}

// check holds an answer to what its case asks.
func check(t *testing.T, answer string, tc recallCase, evidence []string) {
	t.Helper()
	low := strings.ToLower(answer)
	if len(tc.want) > 0 && !containsAny(low, tc.want) {
		t.Errorf("the answer holds none of %q", tc.want)
	}
	for _, w := range tc.never {
		if strings.Contains(low, w) {
			t.Errorf("the answer holds %q", w)
		}
	}
	if tc.noQuestion && strings.Contains(answer, "?") {
		t.Errorf("the answer asks them something back")
	}
	for _, q := range quoted(answer) {
		if !foundIn(q, evidence) {
			t.Errorf("the answer quotes %q, which no message found says", q)
		}
	}
	if strings.ContainsFunc(answer, func(r rune) bool { return unicode.Is(unicode.Devanagari, r) }) {
		t.Errorf("the answer is in Devanagari")
	}
	if half := len(answer) / 2; half > 4 && answer[:half] == answer[half:] {
		t.Errorf("the answer says the same thing twice")
	}
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

var quotes = regexp.MustCompile(`\*([^*\n]{4,})\*|_([^_\n]{4,})_|"([^"\n]{4,})"|“([^”\n]{4,})”`)

// quoted are the spans an answer puts in quotes, bold or italics, which in an answer about chats
// is how a message is quoted.
func quoted(answer string) []string {
	var out []string
	for _, m := range quotes.FindAllStringSubmatch(answer, -1) {
		for _, g := range m[1:] {
			if g != "" {
				out = append(out, g)
			}
		}
	}
	return out
}

// foundIn says a quoted span is in a message found, ignoring case, punctuation and spacing, or is
// too short to be a message (a name or a word put in bold).
func foundIn(q string, evidence []string) bool {
	norm := func(s string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
	}
	n := norm(q)
	if len(strings.Fields(n)) < 3 {
		return true
	}
	for _, e := range evidence {
		if strings.Contains(norm(e), n) {
			return true
		}
	}
	return false
}

// TestLiveAskMyChats asks the real Groq questions about the owner's real chats, through core's
// path: the planner, the search of the database at KAYA_LIVE_DB with Voyage (VOYAGE_API_KEY), the
// facts, and core's tools, none of which runs. Questions are KAYA_LIVE_QUESTION, several split by
// "|". It only reads, logs the plan and the answer, and checks the answer called no tool:
// KAYA_LIVE_DB=postgres://… go test -tags live -run TestLiveAskMyChats -v ./internal/chat/
func TestLiveAskMyChats(t *testing.T) {
	dsn, questions := os.Getenv("KAYA_LIVE_DB"), os.Getenv("KAYA_LIVE_QUESTION")
	if dsn == "" || questions == "" || os.Getenv("VOYAGE_API_KEY") == "" {
		t.Skip("KAYA_LIVE_DB, KAYA_LIVE_QUESTION and VOYAGE_API_KEY are needed")
	}
	groq := recallGroq(t)
	ist := zone(t, "Asia/Kolkata")
	db, err := store.Open(dsn, store.WithAppName("kaya-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	voyage := embeddings.NewVoyage(config.Voyage{APIKey: os.Getenv("VOYAGE_API_KEY"), Model: "voyage-4"}, embeddings.VoyageOptions{Timeout: 4 * time.Second, MaxRetries: -1})
	searcher := search.NewSearcher(db, voyage)
	known := facts.NewStore(db)
	for i, question := range strings.Split(questions, "|") {
		if i > 0 {
			time.Sleep(25 * time.Second)
		}
		var called []string
		var logs strings.Builder
		c, err := New(Options{
			LLM: groq, Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Zone: ist,
			DatabaseAway: func(error) bool { return false }, NewMaskSession: realMasking,
			Tools: coreTools(t, groq, ist, &called),
			Propose: func(_ context.Context, p actions.Proposal) (actions.Action, error) {
				called = append(called, p.Kind)
				return actions.Action{}, errors.New("not proposed in this test")
			},
			Excerpts: func(ctx context.Context, p search.Plan) (search.Found, error) {
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				return searcher.Excerpts(ctx, p, 3)
			},
			Facts: func(ctx context.Context) ([]string, error) {
				all, err := known.List(ctx)
				texts := make([]string, len(all))
				for i, f := range all {
					texts[i] = f.Text
				}
				return texts, err
			},
			OwnerName: func(ctx context.Context) (string, error) { return search.OwnerName(ctx, db) },
		})
		if err != nil {
			t.Fatal(err)
		}
		answer, err := c.Reply(bg, Question{ID: "3EB0MINE", Text: strings.TrimSpace(question), SentAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "planned") || strings.Contains(line, "answered") || strings.Contains(line, "WARN") {
				t.Logf("LOG %s", line)
			}
		}
		t.Logf("%q -> %q", question, answer.Text)
		if len(called) > 0 {
			t.Errorf("a question about their chats called %v", called)
		}
	}
}
