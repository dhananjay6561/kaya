//go:build live

package chat

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/google"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/memory"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/core/internal/sheets/sheetstest"
	"github.com/dhananjay6561/kaya/core/internal/tools"
)

// everyTool is every tool Kaya has, for planning and counting only: none of them can run but the
// ones given, which take the place of their namesakes.
func everyTool(t *testing.T, ist *time.Location, real ...agent.Tool) *agent.Registry {
	t.Helper()
	all := []agent.Tool{
		tools.Clock(ist, time.Now), tools.OpenTasks(nil, nil, nil, ist, time.Now), tools.AddTask(nil, nil, ist, time.Now), tools.UpdateTask(nil, nil, ist, time.Now), tools.SetReminder(nil, ist, time.Now), tools.ListReminders(nil, ist, time.Now),
		tools.CancelReminder(nil, ist, time.Now), tools.MoveReminder(nil, ist, time.Now), tools.RemindAgain(nil, ist, time.Now), tools.WebSearch(nil, nil, ist, nil), tools.ReadPage(nil, nil, nil), tools.FindDocuments(nil, ist),
		tools.ReadDocument(nil, ist), tools.GoogleAccount(nil, ist, nil), tools.GoogleDisconnect(nil, nil), tools.CalendarEvents(nil, nil, ist, time.Now),
		tools.CalendarAdd(nil, nil, ist, time.Now), tools.MailSearch(nil, nil, ist), tools.MailRead(nil, nil, ist), tools.MailAttachment(nil, nil, nil, nil, ist, nil),
		tools.MailSend(nil, nil, nil), tools.SheetsFind(nil, nil, ist), tools.SheetRead(nil, nil), tools.SheetUpdate(nil, nil, nil), tools.SheetAddRow(nil, nil, nil),
		tools.SheetCreate(nil, nil), tools.SheetStyle(nil, nil, nil), tools.SheetSummary(nil, nil, nil), tools.SheetChart(nil, nil, nil),
		tools.WaitFor(nil, nil, nil, ist, time.Now), tools.StopWaiting(nil),
		tools.DriveUpload(nil, nil, nil, ist), tools.DriveFiles(nil, nil, ist), tools.DriveShare(nil, nil, nil, ist), tools.SendMessage(nil, nil),
	}
	for i := range all {
		for _, tool := range real {
			if all[i].Name == tool.Name {
				all[i] = tool
			}
		}
	}
	r, err := agent.NewRegistry(all...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestLiveToolPlans puts requests in DJ's words to the real planner with every tool Kaya has, and
// checks the groups it picks hold the ones needed, and that the conversation then gets room:
// GROQ_API_KEYS=… go test -tags live -run TestLiveToolPlans -v ./internal/chat/
func TestLiveToolPlans(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	ist := zone(t, "Asia/Kolkata")
	at := time.Date(2026, 12, 15, 11, 0, 0, 0, ist)
	registry := everyTool(t, ist)
	var bots []*Chat
	for _, key := range keys {
		groq, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		bot, err := New(Options{
			LLM: groq, Logger: slog.New(slog.DiscardHandler), Zone: ist, Now: func() time.Time { return at }, DatabaseAway: func(error) bool { return false },
			NewMaskSession: realMasking, Tools: registry, Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		bots = append(bots, bot)
	}
	before := func(question, answer string) []memory.Exchange {
		return []memory.Exchange{{Question: question, Answer: answer, At: at.Add(-2 * time.Minute)}}
	}
	missed, extra, searched := 0, 0, 0
	cases := []struct {
		q      string
		before []memory.Exchange
		want   []string
		search bool
	}{
		{q: "hi kaise ho"},
		{q: "yaar aaj bahut thak gaya"},
		{q: "goroutine aur thread mein kya farak hai"},
		{q: "am i free saturday?", want: []string{"calendar"}},
		{q: "kal 5 baje dentist ka event daal do calendar mein", want: []string{"calendar"}},
		{q: "aaj koi mail aaya kya hr se", want: []string{"mail"}},
		{q: "dev.sharma@example.com ko mail kar do ki kal nahi aa paunga", want: []string{"mail"}},
		{q: "job tracker mein zomato ka status offer kar do", want: []string{"sheets"}},
		{q: "trackr me kitne rejected h", want: []string{"sheets"}},
		{q: "ek naya sheet banao gym log, date exercise sets", want: []string{"sheet_design"}},
		{q: "iska status wise pie chart bana do", before: before("job tracker mein kitne rejected hain", "3 rejected hain."), want: []string{"sheet_design"}},
		{q: "nahi 14 lakh", before: before("job tracker mein acme ka ctc 13 lakh kar do", "Acme ki row mein CTC 13,00,000 kar du?"), want: []string{"sheets"}},
		{q: "ye photo drive pe upload kar do", want: []string{"drive"}},
		{q: "uska link de do share karne ke liye", before: before("resume drive pe daal do", "Resume.pdf Drive mein daal diya."), want: []string{"drive"}},
		{q: "mere admit card mein venue kya hai", want: []string{"documents"}},
		{q: "connect my google account", want: []string{"google"}},
		{q: "connect then", before: before("am i free saturday", "Google account connected nahi hai, connect karu?"), want: []string{"google"}},
		{q: "6 baje yaad dilana gym jaana hai", want: []string{"reminders"}},
		{q: "mere reminders dikhao", want: []string{"reminders"}},
		{q: "Kabir ko bol do main late ho jaunga", want: []string{"messages"}},
		{q: "kya kya pending hai mera", want: []string{"tasks"}},
		{q: "round 2 ke liye repo aur demo link chahiye kal 11:59 tak", want: []string{"tasks"}},
		{q: "repo ho gaya, bas demo bacha hai", want: []string{"tasks"}},
		{q: "drop it", before: before("(Nothing from them here: you sent the message below on your own, about a task you carry for them.)", "*New task from Dev:* Send Dev the invoice\nDue Sat 26 Dec, 18:00. (#2)"), want: []string{"tasks"}},
		{q: "new york mein abhi kitne baje hai", want: []string{"clock"}},
		{q: "hsr mein 150 ke andar dal makhani kahan milegi", want: []string{"web"}},
		{q: "https://example.com/post ye padh ke bata kya likha hai", want: []string{"web"}},
		{q: "mail mein invite dhundo aur calendar mein daal do", want: []string{"mail", "calendar"}},
		{q: "Kabir ne kal kya bola trip ke baare mein", search: true},
		{q: "Kabir ne jo company batayi thi usko job tracker mein add kar do", want: []string{"sheets"}, search: true},
	}
	smallest := 1 << 20
	for i, c := range cases {
		var p needs
		for try := 0; ; try++ {
			var err error
			if p, err = bots[(i+try)%len(bots)].plan(bg, Question{ID: "3EB0PLAN", Text: c.q, SentAt: at}, c.before, "", at); err != nil {
				t.Fatal(err)
			}
			if p.tools != nil || try == 8 {
				break
			}
			time.Sleep(12 * time.Second)
		}
		offered := bots[0].choose(p, p.search)
		room := 4000 - bots[0].toolTokens(offered) - bots[0].o.LLM.CountTokens(SystemPrompt(at, ist, llm.Cloud)+bots[0].notOffered(offered))
		smallest = min(smallest, room)
		status := "ok"
		for _, w := range c.want {
			if !slices.Contains(p.tools, w) {
				status, missed = "MISSED "+w, missed+1
			}
		}
		if len(p.tools) > len(c.want) {
			extra++
		}
		if p.search != c.search {
			status, searched = status+" SEARCH WRONG", searched+1
		}
		t.Logf("%q -> %v search %v web %v, room %d: %s", c.q, p.tools, p.search, p.web, room, status)
		time.Sleep(6 * time.Second)
	}
	t.Logf("%d cases: missed %d, wider than needed %d, search wrong %d, least room %d", len(cases), missed, extra, searched, smallest)
	if missed > 1 || searched > 2 {
		t.Errorf("missed %d groups and got %d searches wrong; the bar is one and two", missed, searched)
	}
	if smallest < 300 {
		t.Errorf("only %d tokens left for the conversation", smallest)
	}
}

// manyKeys is Groq with the calls spread over several keys, so a test stays within their limits.
type manyKeys struct {
	*llm.Client
	clients []*llm.Client
	calls   int
}

func (m *manyKeys) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	m.calls++
	return m.clients[m.calls%len(m.clients)].Complete(ctx, r)
}

// TestLiveConversationWithEveryTool talks to the real Groq as production does, with every tool
// and 4,000 tokens, and checks Kaya still knows what was said before and what a correction is to:
// GROQ_API_KEYS=… go test -tags live -run TestLiveConversationWithEveryTool -v ./internal/chat/
func TestLiveConversationWithEveryTool(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	ist := zone(t, "Asia/Kolkata")
	at := time.Date(2026, 12, 12, 11, 0, 0, 0, ist)
	accounts := liveAccounts{{Email: "dev.sharma@example.com", Scopes: []string{"openid", "email", google.ScopeSheets, google.ScopeDriveMeta, google.ScopeDriveFile}}}
	own := func(context.Context) (string, error) { return "919999999999@s.whatsapp.net", nil }
	book := sheetstest.NewJobs()
	registry := everyTool(t, ist, tools.SheetsFind(book, accounts, ist), tools.SheetRead(book, accounts),
		tools.SheetUpdate(book, accounts, own), tools.SheetAddRow(book, accounts, own))
	past := []memory.Exchange{
		{ID: 1, Question: "maine naya laptop le liya, Nimbus 14", Answer: "Badhiya! Nimbus 14 solid hai.", At: at.Add(-50 * time.Minute)},
		{ID: 2, Question: "aur uska bag bhi order kiya blue wala", Answer: "Blue bag, nice choice.", At: at.Add(-48 * time.Minute)},
	}
	var proposed []actions.Proposal
	var trace bytes.Buffer
	groq := &manyKeys{}
	for _, key := range keys {
		client, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		groq.clients = append(groq.clients, client)
	}
	groq.Client = groq.clients[0]
	bot, err := New(Options{
		LLM: groq, Logger: slog.New(slog.NewJSONHandler(&trace, nil)), Zone: ist, Now: func() time.Time { return at }, DatabaseAway: func(error) bool { return false },
		NewMaskSession: realMasking, Tools: registry, ActionTTL: 10 * time.Minute,
		History:  func(context.Context, Question) ([]memory.Exchange, error) { return past, nil },
		Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
		Propose: func(_ context.Context, p actions.Proposal) (actions.Action, error) {
			proposed = append(proposed, p)
			return actions.Action{Proposal: p, ID: "11111111-1111-1111-1111-111111111111", ExpiresAt: at.Add(10 * time.Minute)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		q, says, value string
		row            int
	}{
		{q: "mera naya laptop kaunsa tha bhul gaya", says: "nimbus"},
		{q: "job tracker mein zomato ka status offer kar do", value: "Offer", row: 4},
		{q: "nahi interview kar do", value: "Interview", row: 4},
	} {
		var answer Answer
		for try := 0; ; try++ {
			proposed = nil
			trace.Reset()
			var err error
			if answer, err = bot.Reply(bg, Question{ID: "3EB0TALK", Text: c.q, SentAt: at}); err == nil {
				break
			}
			if try == 5 {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Second)
		}
		t.Logf("%q ->\n%s\n%s", c.q, answer.Text, trace.String())
		if !strings.Contains(strings.ToLower(answer.Text), c.says) {
			t.Errorf("%q: the answer does not say %q", c.q, c.says)
		}
		if c.value == "" && len(proposed) > 0 || c.value != "" && len(proposed) != 1 {
			t.Fatalf("%q: %d proposals", c.q, len(proposed))
		}
		if c.value != "" {
			if err := (sheetWant{kind: tools.SheetUpdateKind, row: c.row, cells: map[string]any{"Status": c.value}}).matches(proposed[0]); err != nil {
				t.Errorf("%q: %v", c.q, err)
			}
		}
		past = append(past, memory.Exchange{ID: int64(10 + i), Question: c.q, Answer: answer.Text, At: at})
		time.Sleep(15 * time.Second)
	}
}
