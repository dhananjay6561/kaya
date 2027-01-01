package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/memory"
	"github.com/dhananjay6561/kaya/core/internal/search"
)

var (
	webTools   = agent.Group{Name: "web", Use: "the internet", Can: "search the web"}
	mailTools  = agent.Group{Name: "mail", Use: "email", Can: "read mail"}
	sheetTools = agent.Group{Name: "sheets", Use: "a spreadsheet", Can: "update sheets"}

	accountTools  = agent.Group{Name: "google", Use: "a Google account", Can: "connect Google"}
	reminderTools = agent.Group{Name: "reminders", Use: "a reminder", Can: "cancel reminders"}
)

func groupedTools(t *testing.T) *agent.Registry {
	t.Helper()
	run := func(context.Context, json.RawMessage) (string, error) { return "", nil }
	tool := func(name string, groups ...agent.Group) agent.Tool {
		return agent.Tool{Name: name, Description: strings.Repeat("What it does. ", 60), Parameters: json.RawMessage(`{"type":"object"}`), Run: run, Groups: groups}
	}
	web, remind := tool("web_search", webTools), tool("set_reminder")
	account, cancel := tool("google_account", accountTools, mailTools, sheetTools), tool("cancel_reminder", reminderTools)
	web.Outbound, account.Outbound, remind.Chats, cancel.Unasked = true, true, true, true
	r, err := agent.NewRegistry(web, tool("gmail_search", mailTools), tool("sheet_read", sheetTools), account, remind, cancel)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func toolPlan(search, web bool, groups ...string) string {
	return fmt.Sprintf(`{"search":%t,"query":"","people":[],"groups":[],"newest":false,"from":"","to":"","web":%t,"tools":%s}`, search, web, jsonList(append([]string{}, groups...)))
}

func TestReplyOffersOnlyTheToolsTheQuestionNeeds(t *testing.T) {
	for _, c := range []struct {
		name, question, plan string
		found                bool
		want                 []string
	}{
		{"talk", "hi", toolPlan(false, false), false, []string{"set_reminder"}},
		{"one group", "any mail?", toolPlan(false, false, "mail"), false, []string{"gmail_search", "google_account", "set_reminder"}},
		{"two groups", "mail to sheet", toolPlan(false, false, "mail", "sheets"), false, []string{"gmail_search", "sheet_read", "google_account", "set_reminder"}},
		{"the web", "dal makhani near me", toolPlan(false, true), false, []string{"web_search", "set_reminder"}},
		{"a link", "read https://example.com/a", toolPlan(false, false), false, []string{"web_search", "set_reminder"}},
		{"an address is no link", "mail dev@example.com", toolPlan(false, false, "mail"), false, []string{"gmail_search", "google_account", "set_reminder"}},
		{"chats found", "put what Sam said in my sheet and look it up", toolPlan(true, false, "sheets", "web"), true, []string{"sheet_read"}},
		{"chats found and a reminder to cancel", "cancel what Sam said", toolPlan(true, false, "reminders"), true, []string{"set_reminder"}},
		{"chats found and only the web chosen", "is what Sam said true", toolPlan(true, true), true, []string{"set_reminder"}},
		{"a link with an @", "read https://example.com/@sam/post", toolPlan(false, false), false, []string{"web_search", "set_reminder"}},
		{"chats, nothing found", "look up what Sam said", toolPlan(true, false, "web"), false, []string{"web_search"}},
		{"a plan that failed", "hi", "not json", false, []string{"set_reminder"}},
	} {
		stub := llm.NewStub(llm.StubOptions{Reply: planning(c.plan, "ok")})
		excerpts := func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil }
		if c.found {
			excerpts = found(search.Excerpt{Hit: search.Hit{Title: "Sam", Lines: []search.Line{{SentAt: now, Sender: "Sam", Text: "office at 9"}}}})
		}
		reply(t, newChat(t, Options{LLM: stub, Tools: groupedTools(t), Excerpts: excerpts}), c.question)
		var got []string
		for _, s := range answers(stub.Requests())[0].Tools {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: offered %v, want %v", c.name, got, c.want)
		}
	}
}

func TestToolsLeftOutMakeRoomForTheConversation(t *testing.T) {
	var past []memory.Exchange
	for range 40 {
		past = append(past, memory.Exchange{Question: strings.Repeat("q", 1500), Answer: strings.Repeat("a", 1500), At: now})
	}
	sent := func(plan string) int {
		model := roomy{&scripted{responses: func(r llm.Request) (llm.Completion, error) {
			if r.Schema != nil {
				return llm.Completion{Text: plan, FinishReason: llm.FinishStop}, nil
			}
			return llm.Completion{Text: "ok", FinishReason: llm.FinishStop}, nil
		}}}
		reply(t, newChat(t, Options{
			LLM: model, History: history(past...), Tools: groupedTools(t),
			Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
		}), "hi")
		sent := answers(model.requests)
		return len(sent[len(sent)-1].Messages)
	}
	if none, all := sent(toolPlan(false, false)), sent(toolPlan(false, false, "web", "mail", "sheets")); none <= all {
		t.Fatalf("%d messages with no group offered, %d with every one", none, all)
	}
}

func TestTheModelKnowsWhatItCanDoWithToolsNotOffered(t *testing.T) {
	sam := found(search.Excerpt{Hit: search.Hit{Title: "Sam", Lines: []search.Line{{SentAt: now, Sender: "Sam", Text: "office at 9"}}}})
	for _, c := range []struct {
		name, plan string
		excerpts   func(context.Context, search.Plan) (search.Found, error)
		want       string
	}{
		{"mail", toolPlan(false, false, "mail"), found(), "you can also search the web; update sheets; cancel reminders. "},
		{"a sheet and the chats", toolPlan(true, false, "sheets"), sam, "you can also search the web; read mail; connect Google; cancel reminders. "},
	} {
		stub := llm.NewStub(llm.StubOptions{Reply: planning(c.plan, "ok")})
		reply(t, newChat(t, Options{LLM: stub, Tools: groupedTools(t), Excerpts: c.excerpts}), "q")
		if system := answers(stub.Requests())[0].Messages[0].Content; !strings.Contains(system, c.want) {
			t.Errorf("%s: system prompt:\n%s", c.name, system)
		}
	}
}

func TestAScheduledJobGetsEveryToolWhenThePlanNamesNone(t *testing.T) {
	stub := llm.NewStub(llm.StubOptions{Reply: planning(toolPlan(false, false), "ok")})
	reply(t, newChat(t, Options{LLM: stub, Tools: groupedTools(t), Excerpts: found(), Unattended: true}), "q")
	r := answers(stub.Requests())[0]
	if len(r.Tools) != 6 || strings.Contains(r.Messages[0].Content, "you can also") {
		t.Fatalf("%d tools, system prompt:\n%s", len(r.Tools), r.Messages[0].Content)
	}
}

func TestThePlannerIsAskedOnlyForGroupsThatExist(t *testing.T) {
	told, schema := toolPlanning([]agent.Group{mailTools, sheetTools})
	if !json.Valid(schema) || !strings.Contains(string(schema), `"enum":["mail","sheets"]`) || !strings.Contains(string(schema), `"web","tools"]`) {
		t.Fatalf("schema %s", schema)
	}
	if !strings.Contains(told, "- mail: email") || !strings.Contains(told, "did the bank mail me?") || strings.Contains(told, `["calendar"]`) {
		t.Fatalf("told %s", told)
	}
	if told, schema := toolPlanning(nil); told != "" || !json.Valid(schema) || strings.Contains(string(schema), "tools") {
		t.Fatalf("with no groups: %q %s", told, schema)
	}
}

func TestAFollowUpGetsTheToolsTheLastAnswerUsed(t *testing.T) {
	for _, c := range []struct {
		name, plan string
		asked      bool
		later      time.Duration
		want       []string
	}{
		{"no group planned", toolPlan(false, false), false, time.Minute, []string{"sheet_read", "google_account", "set_reminder"}},
		{"the plan failed", "not json", false, time.Minute, []string{"sheet_read", "google_account"}},
		{"another group planned", toolPlan(false, false, "web"), false, time.Minute, []string{"web_search", "set_reminder"}},
		{"another group planned after a question for a yes", toolPlan(false, false, "web"), true, time.Minute, []string{"web_search", "sheet_read", "google_account", "set_reminder"}},
		{"much later", toolPlan(false, false), true, time.Hour, []string{"set_reminder"}},
	} {
		at := now
		stub := llm.NewStub(llm.StubOptions{Reply: planning(c.plan, "ok")})
		chat := newChat(t, Options{LLM: stub, Tools: groupedTools(t), Excerpts: found(), Now: func() time.Time { return at }})
		chat.used([]agent.Call{{Tool: "sheet_read"}}, c.asked, nil, at)
		at = at.Add(c.later)
		reply(t, chat, "no, 14")
		var got []string
		for _, s := range answers(stub.Requests())[0].Tools {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: offered %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTaskToolsAreOfferedWhenThePlanFailsAndKayaCarriesTasks(t *testing.T) {
	registry, err := agent.NewRegistry(
		agent.Tool{Name: "add_task", Description: "d", Parameters: []byte(`{"type":"object"}`), Chats: true, Groups: []agent.Group{{Name: tasksGroup}}, Run: noRun},
		agent.Tool{Name: "update_task", Description: "d", Parameters: []byte(`{"type":"object"}`), Unasked: true, Groups: []agent.Group{{Name: tasksGroup}}, Run: noRun},
		agent.Tool{Name: "set_reminder", Description: "d", Parameters: []byte(`{"type":"object"}`), Chats: true, Groups: []agent.Group{{Name: "reminders"}}, Run: noRun},
		agent.Tool{Name: "gmail_search", Description: "d", Parameters: []byte(`{"type":"object"}`), Groups: []agent.Group{{Name: "mail"}}, Run: noRun},
	)
	if err != nil {
		t.Fatal(err)
	}
	c := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{}), Tools: registry})
	for _, tc := range []struct {
		unplanned, excerpts bool
		want                []string
	}{
		{true, false, []string{"add_task", "set_reminder", "update_task"}},
		{true, true, []string{"add_task", "set_reminder"}},
		{false, false, []string{"add_task", "set_reminder"}},
	} {
		if got := c.choose(needs{search: true, unplanned: tc.unplanned}, tc.excerpts).Names(); !slices.Equal(got, tc.want) {
			t.Errorf("unplanned %v, excerpts %v: offered %v, want %v", tc.unplanned, tc.excerpts, got, tc.want)
		}
	}
}

func TestAQuestionAboutTasksDoesNotBringTheToolThatChangesThem(t *testing.T) {
	group := []agent.Group{{Name: tasksGroup}}
	registry, err := agent.NewRegistry(
		agent.Tool{Name: "open_tasks", Description: "d", Parameters: []byte(`{"type":"object"}`), Untrusted: true, Groups: group, Run: noRun},
		agent.Tool{Name: "update_task", Description: "d", Parameters: []byte(`{"type":"object"}`), Unasked: true, Groups: group, Run: noRun},
	)
	if err != nil {
		t.Fatal(err)
	}
	c := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{}), Tools: registry})
	names := func(n needs) []string { return c.choose(c.carry(n, now), false).Names() }
	if got := names(needs{tools: []string{tasksGroup}}); !slices.Equal(got, []string{"open_tasks"}) {
		t.Errorf("a question was offered %v", got)
	}
	if got := names(needs{tools: []string{tasksGroup}, news: true}); !slices.Equal(got, []string{"open_tasks", "update_task"}) {
		t.Errorf("news was offered %v", got)
	}
	for _, news := range []bool{false, true} {
		want := []string{"open_tasks"}
		if news {
			want = append(want, "update_task")
		}
		c.used([]agent.Call{{Tool: "open_tasks"}}, false, c.choose(needs{tools: []string{tasksGroup}, news: news}, false), now)
		if got := names(needs{}); !slices.Equal(got, want) {
			t.Errorf("a short follow-up to a message with news %v was offered %v", news, got)
		}
	}
}

func TestAReminderIsStoppedOnlyWhenTheMessageAsksForIt(t *testing.T) {
	group := []agent.Group{{Name: remindersGroup, Use: "a reminder", Can: "set reminders"}}
	params := json.RawMessage(`{"type":"object"}`)
	registry, err := agent.NewRegistry(
		agent.Tool{Name: "list_reminders", Description: "d", Parameters: params, Untrusted: true, Groups: group, Run: noRun},
		agent.Tool{Name: "cancel_reminder", Description: "d", Parameters: params, Unasked: true, Groups: group, Run: noRun},
		agent.Tool{Name: "gmail_search", Description: "d", Parameters: params, Untrusted: true, Groups: []agent.Group{mailTools}, Run: noRun},
	)
	if err != nil {
		t.Fatal(err)
	}
	const held = "stop or change a reminder that is set"
	plan := func(changes bool, groups ...string) string {
		return fmt.Sprintf(`{"search":false,"tools":%s,"changes_reminder":%t}`, jsonList(append([]string{}, groups...)), changes)
	}
	for _, c := range []struct {
		name  string
		plans []string
		want  []string
		held  bool
	}{
		{"asking which are set", []string{plan(false, "reminders")}, []string{"list_reminders"}, true},
		{"asking to stop one", []string{plan(true, "reminders")}, []string{"cancel_reminder", "list_reminders"}, false},
		{"asking to stop one, no group named", []string{plan(true)}, []string{"cancel_reminder", "list_reminders"}, false},
		{"mail and reminders", []string{plan(false, "mail", "reminders")}, []string{"gmail_search", "list_reminders"}, true},
		{"a plan that failed", []string{"not json"}, nil, false},
		{"a short follow-up to a list", []string{plan(false, "reminders"), plan(false)}, []string{"list_reminders"}, true},
		{"a short follow-up to stopping one", []string{plan(true, "reminders"), plan(false)}, []string{"cancel_reminder", "list_reminders"}, false},
		{"a search after stopping one", []string{plan(true, "reminders"), `{"search":true,"tools":[],"changes_reminder":false}`}, []string{"list_reminders"}, true},
		{"a failed plan after stopping one", []string{plan(true, "reminders"), "not json"}, []string{"list_reminders"}, true},
		{"a list after stopping one", []string{plan(true, "reminders"), plan(false, "reminders")}, []string{"list_reminders"}, true},
	} {
		var offered []string
		var system string
		asked := -1
		m := roomy{&scripted{responses: func(r llm.Request) (llm.Completion, error) {
			if r.Schema != nil && r.Schema.Name == "proposal_note" {
				return llm.Completion{Text: `{"claims_done":false}`, FinishReason: llm.FinishStop}, nil
			}
			if r.Schema != nil {
				asked++
				return llm.Completion{Text: c.plans[asked], FinishReason: llm.FinishStop}, nil
			}
			if r.Messages[len(r.Messages)-1].Role == llm.ToolRole {
				return llm.Completion{Text: "ok", FinishReason: llm.FinishStop}, nil
			}
			offered, system = nil, r.Messages[0].Content
			for _, s := range r.Tools {
				offered = append(offered, s.Name)
			}
			if asked < len(c.plans)-1 {
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c", Name: "list_reminders", Arguments: "{}"}}, FinishReason: llm.FinishToolCalls}, nil
			}
			return llm.Completion{Text: "ok", FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{LLM: m, Tools: registry, Excerpts: found()})
		for range c.plans {
			reply(t, bot, "q")
		}
		slices.Sort(offered)
		if !slices.Equal(offered, c.want) || strings.Contains(system, held) != c.held {
			t.Errorf("%s: offered %v, want %v; told it can stop one later %v", c.name, offered, c.want, strings.Contains(system, held))
		}
	}
}

func TestAnotherTopicAfterAQuestionForAYesBringsNothingThatActsAtOnce(t *testing.T) {
	registry, err := agent.NewRegistry(
		agent.Tool{Name: "cancel_reminder", Description: "d", Parameters: []byte(`{"type":"object"}`), Unasked: true, Groups: []agent.Group{{Name: remindersGroup}}, Run: noRun},
		agent.Tool{Name: "update_task", Description: "d", Parameters: []byte(`{"type":"object"}`), Unasked: true, Groups: []agent.Group{{Name: tasksGroup}}, Run: noRun},
		agent.Tool{Name: "gmail_search", Description: "d", Parameters: []byte(`{"type":"object"}`), Groups: []agent.Group{mailTools}, Run: noRun},
	)
	if err != nil {
		t.Fatal(err)
	}
	c := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{}), Tools: registry})
	c.used([]agent.Call{{Tool: "cancel_reminder"}, {Tool: "update_task"}}, true, registry, now)
	if got := c.choose(c.carry(needs{tools: []string{"mail"}}, now), false).Names(); !slices.Equal(got, []string{"gmail_search"}) {
		t.Errorf("a question about mail was offered %v", got)
	}
	if got := c.choose(c.carry(needs{}, now), false).Names(); !slices.Equal(got, []string{"cancel_reminder", "update_task"}) {
		t.Errorf("a short follow-up was offered %v", got)
	}
}

func TestThePlannerIsAskedAboutRemindersOnlyWhenThereAreTools(t *testing.T) {
	for _, c := range []struct {
		groups []agent.Group
		want   bool
	}{{[]agent.Group{mailTools}, false}, {[]agent.Group{mailTools, reminderTools}, true}} {
		told, schema := toolPlanning(c.groups)
		if !json.Valid(schema) || strings.Contains(told, "changes_reminder") != c.want || strings.Contains(string(schema), `"tools","changes_reminder"]`) != c.want {
			t.Errorf("%d groups: told %s\nschema %s", len(c.groups), told, schema)
		}
	}
}

func noRun(context.Context, json.RawMessage) (string, error) { return "", nil }

func TestAnAnswerCannotLeaveOutAnOpenTask(t *testing.T) {
	due := []agent.Due{{Mark: "#1", Line: "• Round 2\nDue Fri"}, {Mark: "#12", Line: "• Send the deck"}}
	for answer, want := range map[string][]string{
		"Round 2 (#1), then the deck (#12)":      nil,
		"Both are for Dev (#12, #1).":            nil,
		"Sirf ek kaam: sab done, #1 drop. (#12)": {"• Round 2\nDue Fri (#1)"},
		"Only the deck is left (#12).":           {"• Round 2\nDue Fri (#1)"},
		"Round 2 (#1) and one more":              {"• Send the deck (#12)"},
		"#1 Round 2, due Fri\n• *#12* the deck":  nil,
		"#12 the deck":                           {"• Round 2\nDue Fri (#1)"},
		"Nothing is pending.":                    {"• Round 2\nDue Fri (#1)", "• Send the deck (#12)"},
	} {
		if got := unmentioned(answer, due); !slices.Equal(got, want) {
			t.Errorf("%q leaves out %q, want %q", answer, got, want)
		}
	}
}

func TestNewsOfATaskIsReadAgainstTheOpenOnes(t *testing.T) {
	group := []agent.Group{{Name: tasksGroup, Use: "d", Can: "keep tasks"}}
	params := json.RawMessage(`{"type":"object"}`)
	list := func(ctx context.Context, _ json.RawMessage) (string, error) {
		agent.AddDue(ctx, agent.Due{Mark: "#1", Line: "• Round 2"})
		return "#1 Round 2", nil
	}
	done := func(context.Context, json.RawMessage) (string, error) { return "#1 is done", nil }
	r, err := agent.NewRegistry(
		agent.Tool{Name: "open_tasks", Description: "d", Parameters: params, Untrusted: true, Groups: group, Run: list},
		agent.Tool{Name: "update_task", Description: "d", Parameters: params, Unasked: true, Groups: group, Run: done},
		agent.Tool{Name: "set_reminder", Description: "d", Parameters: params, Run: done},
	)
	if err != nil {
		t.Fatal(err)
	}
	const news, asks = `{"task":"task_news","search":false,"tools":[]}`, `{"task":"task_list","search":false,"tools":[]}`
	for _, c := range []struct {
		name, plan string
		goals      []string
		calls      []string
		read       bool
		nudged     bool
		asked      int
		want       string
	}{
		{"news", news, []string{"Round 2"}, []string{"update_task"}, true, false, 2, "Nice!"},
		{"news the model first takes for talk", news, []string{"Round 2"}, []string{"", "update_task"}, true, false, 3, "Nice!"},
		{"news that changed nothing", news, []string{"Round 2"}, nil, true, false, 2, "Nice!\n\n(No task was added or changed.)\nAlso open:\n• Round 2 (#1)"},
		{"news and a reminder", news, []string{"Round 2"}, []string{"set_reminder"}, true, false, 2, "Nice!\n\n(No task was added or changed.)\nAlso open:\n• Round 2 (#1)"},
		{"news when asking again fails", news, []string{"Round 2"}, []string{"", "fail"}, true, false, 2, "Nice!\n\n(No task was added or changed.)\nAlso open:\n• Round 2 (#1)"},
		{"news with none open", news, nil, nil, false, false, 2, "Nice!\n\n(No task was added or changed.)"},
		{"a question", asks, []string{"Round 2"}, nil, true, false, 1, "Nice!\n\nAlso open:\n• Round 2 (#1)"},
		{"no plan", "what?", []string{"Round 2"}, nil, false, true, 1, "Nice!\n\n" + nothingDone},
	} {
		at := 0
		m := roomy{&scripted{cloud: true, responses: func(req llm.Request) (llm.Completion, error) {
			if req.Schema != nil {
				return llm.Completion{Text: c.plan, FinishReason: llm.FinishStop}, nil
			}
			if at++; at <= len(c.calls) && c.calls[at-1] == "fail" {
				return llm.Completion{}, &llm.Error{Provider: "fake", Code: llm.RateLimited}
			} else if at <= len(c.calls) && c.calls[at-1] != "" {
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c", Name: c.calls[at-1], Arguments: "{}"}}, FinishReason: llm.FinishToolCalls}, nil
			}
			return llm.Completion{Text: "Nice!", FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{
			LLM: m, NewMaskSession: realMasking, Tools: r,
			Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
			Carried:  func(context.Context, int) ([]string, error) { return c.goals, nil },
		})
		got := reply(t, bot, "round 2 submit kar diya")
		sent := answers(m.requests)
		last := sent[0].Messages[len(sent[0].Messages)-1]
		read := last.Role == llm.ToolRole && strings.Contains(last.Content, "#1 Round 2")
		nudged := strings.Contains(sent[0].Messages[0].Content, readTasksFirst)
		if read != c.read || nudged != c.nudged || len(sent) != c.asked || got.Text != c.want {
			t.Errorf("%s: tasks read %v, nudged %v, asked %d times, answered %q", c.name, read, nudged, len(sent), got.Text)
		}
	}
}

func TestAnAnswerCannotClaimAReminderItDidNotChange(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	done := func(context.Context, json.RawMessage) (string, error) { return "ok", nil }
	reminders := []agent.Group{{Name: remindersGroup, Use: "d", Can: "set reminders"}}
	r, err := agent.NewRegistry(
		agent.Tool{Name: "list_reminders", Description: "d", Parameters: params, Groups: reminders, Run: done},
		agent.Tool{Name: "cancel_reminder", Description: "d", Parameters: params, Unasked: true, Groups: reminders, Run: done},
		agent.Tool{Name: "weather", Description: "d", Parameters: params, Groups: []agent.Group{{Name: "web", Use: "d", Can: "look things up"}}, Run: done},
	)
	if err != nil {
		t.Fatal(err)
	}
	const about, other = `{"search":false,"tools":["reminders"],"changes_reminder":true}`, `{"search":false,"tools":["web"],"changes_reminder":false}`
	const said = "Dev wala cancel kar diya."
	const talk, list = `{"search":false,"tools":[],"changes_reminder":false}`, `{"task":"reminder_list","search":false,"tools":["reminders"],"changes_reminder":false}`
	for _, c := range []struct{ name, plan, call, check, want string }{
		{"taken for talk", talk, "", `{"claims_done":true}`, said + "\n\n" + noReminderChanged},
		{"talk that could not be checked", talk, "", "", said},
		{"asking which are set", list, "", `{"claims_done":true}`, said},
		{"nothing was called", about, "", `{"claims_done":true}`, said + "\n\n" + noReminderChanged},
		{"only the list was read", about, "list_reminders", `{"claims_done":true}`, said + "\n\n" + noReminderChanged},
		{"it was cancelled", about, "cancel_reminder", `{"claims_done":true}`, said},
		{"the check says it claims nothing", about, "", `{"claims_done":false}`, said},
		{"the check failed", about, "", "", said + "\n\n" + noReminderChanged},
		{"about something else", other, "", `{"claims_done":true}`, said},
	} {
		called := false
		m := roomy{&scripted{cloud: true, responses: func(req llm.Request) (llm.Completion, error) {
			switch {
			case req.Schema != nil && req.Schema.Name == "proposal_note":
				return llm.Completion{Text: c.check, FinishReason: llm.FinishStop}, nil
			case req.Schema != nil:
				return llm.Completion{Text: c.plan, FinishReason: llm.FinishStop}, nil
			case c.call != "" && !called:
				called = true
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c", Name: c.call, Arguments: "{}"}}, FinishReason: llm.FinishToolCalls}, nil
			}
			return llm.Completion{Text: said, FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{
			LLM: m, NewMaskSession: realMasking, Tools: r, Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
			DatabaseAway: func(error) bool { return false }, History: func(context.Context, Question) ([]memory.Exchange, error) {
				return []memory.Exchange{{Question: "mere reminders dikhao", Answer: "Gym 18:00, Dev 19:00.", At: now.Add(-time.Minute)}}, nil
			},
		})
		if got := reply(t, bot, "gym wala rehne do"); got.Text != c.want {
			t.Errorf("%s: answered %q, want %q", c.name, got.Text, c.want)
		}
	}
}

func TestAnAnswerWithNoPlanCannotClaimWhatWasNotDone(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	done := func(context.Context, json.RawMessage) (string, error) { return "ok", nil }
	r, err := agent.NewRegistry(
		agent.Tool{Name: "set_reminder", Description: "d", Parameters: params, Chats: true, Groups: []agent.Group{{Name: remindersGroup, Use: "d", Can: "set reminders"}}, Run: done},
	)
	if err != nil {
		t.Fatal(err)
	}
	const said = "Zomato ka status offer kar diya."
	for _, c := range []struct{ name, call, routine, heavy, want string }{
		{"the heavy model sees the claim", "", "", `{"claims_done":true}`, said + "\n\n" + nothingDone},
		{"the heavy model sees none", "", "", `{"claims_done":false}`, said},
		{"no model could look", "", "", "", said + "\n\n" + nothingDone},
		{"the routine model is back", "", `{"claims_done":false}`, `{"claims_done":true}`, said},
		{"a reminder was set", "set_reminder", "", `{"claims_done":true}`, said},
	} {
		called := false
		m := roomy{&scripted{cloud: true, responses: func(req llm.Request) (llm.Completion, error) {
			check := c.heavy
			if req.Tier == llm.Routine {
				check = c.routine
			}
			switch {
			case req.Schema != nil && req.Schema.Name == "proposal_note" && check != "":
				return llm.Completion{Text: check, FinishReason: llm.FinishStop}, nil
			case req.Schema != nil:
				return llm.Completion{}, &llm.Error{Provider: "fake", Code: llm.RateLimited}
			case c.call != "" && !called:
				called = true
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c", Name: c.call, Arguments: "{}"}}, FinishReason: llm.FinishToolCalls}, nil
			}
			return llm.Completion{Text: said, FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{LLM: m, NewMaskSession: realMasking, Tools: r, Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil }})
		if got := reply(t, bot, "zomato ka status offer kar do"); got.Text != c.want {
			t.Errorf("%s: answered %q, want %q", c.name, got.Text, c.want)
		}
	}
}

func TestAPromiseToWatchNeedsAWatch(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	done := func(context.Context, json.RawMessage) (string, error) { return "ok", nil }
	tasks, mail := agent.Group{Name: tasksGroup, Use: "d", Can: "keep tasks"}, agent.Group{Name: "mail", Use: "d", Can: "read mail"}
	r, err := agent.NewRegistry(
		agent.Tool{Name: "wait_for", Description: "d", Parameters: params, Groups: []agent.Group{tasks, mail}, Run: done},
		agent.Tool{Name: "gmail_search", Description: "d", Parameters: params, Groups: []agent.Group{mail}, Run: done},
	)
	if err != nil {
		t.Fatal(err)
	}
	const said = "HR ka mail aate hi bata dungi."
	for _, c := range []struct{ name, call, check, want string }{
		{"a mail question that sets a watch", "wait_for", `{"claims_done":true}`, said},
		{"a promise with nothing behind it", "gmail_search", `{"claims_done":true}`, said + "\n\n" + notWatching},
		{"no promise", "gmail_search", `{"claims_done":false}`, said},
	} {
		called := false
		m := roomy{&scripted{cloud: true, responses: func(req llm.Request) (llm.Completion, error) {
			switch {
			case req.Schema != nil && req.Schema.Name == "proposal_note":
				return llm.Completion{Text: c.check, FinishReason: llm.FinishStop}, nil
			case req.Schema != nil:
				return llm.Completion{Text: `{"search":false,"tools":["mail"]}`, FinishReason: llm.FinishStop}, nil
			case !called:
				called = true
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c", Name: c.call, Arguments: "{}"}}, FinishReason: llm.FinishToolCalls}, nil
			}
			return llm.Completion{Text: said, FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{LLM: m, NewMaskSession: realMasking, Tools: r, Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil }})
		if got := reply(t, bot, "HR ka mail aaye to batana"); got.Text != c.want {
			t.Errorf("%s: answered %q, want %q", c.name, got.Text, c.want)
		}
	}
}

func TestStoppingAWatchIsOfferedOnlyWhenTheMessageIsAboutWatching(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	watch, tasks, mail := agent.Group{Name: watchGroup, Use: "d", Can: "watch"}, agent.Group{Name: tasksGroup, Use: "d", Can: "keep tasks"}, agent.Group{Name: "mail", Use: "d", Can: "read mail"}
	r, err := agent.NewRegistry(
		agent.Tool{Name: "open_tasks", Description: "d", Parameters: params, Groups: []agent.Group{tasks, watch}, Run: noRun},
		agent.Tool{Name: "update_task", Description: "d", Parameters: params, Unasked: true, Groups: []agent.Group{tasks}, Run: noRun},
		agent.Tool{Name: "wait_for", Description: "d", Parameters: params, Groups: []agent.Group{watch, tasks, mail}, Run: noRun},
		agent.Tool{Name: "stop_waiting", Description: "d", Parameters: params, Unasked: true, Groups: []agent.Group{watch, tasks}, Run: noRun},
	)
	if err != nil {
		t.Fatal(err)
	}
	c := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{}), Tools: r})
	for answer, want := range map[string][]string{
		`{"task":"watch","tools":[]}`:            {"open_tasks", "stop_waiting", "wait_for"},
		`{"task":"watch","tools":["reminders"]}`: {"open_tasks", "stop_waiting", "wait_for"},
		`{"task":"task_news","tools":[]}`:        {"open_tasks", "stop_waiting", "update_task", "wait_for"},
		`{"task":"task_list","tools":[]}`:        {"open_tasks", "wait_for"},
		`{"task":"mail","tools":[]}`:             {"wait_for"},
		`{"task":"none","tools":["mail"]}`:       {"wait_for"},
	} {
		n, ok := c.parse(answer)
		if !ok {
			t.Fatalf("%s was not read", answer)
		}
		got := c.choose(n, false).Names()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: offered %v, want %v", answer, got, want)
		}
	}
	if told, schema := toolPlanning(r.Groups()); !strings.Contains(told, `"watch" if it asks`) || !json.Valid(schema) || !strings.Contains(string(schema), `"task_news","watch","mail"`) {
		t.Errorf("told %s\nschema %s", told, schema)
	}
}

func TestWhatIsKeptIsReadBeforeItIsTold(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	var read []string
	tool := func(name, group string) agent.Tool {
		return agent.Tool{Name: name, Description: "d", Parameters: params, Groups: []agent.Group{{Name: group, Use: "d", Can: "d"}}, Run: func(context.Context, json.RawMessage) (string, error) {
			read = append(read, name)
			return "ok", nil
		}}
	}
	r, err := agent.NewRegistry(tool("open_tasks", tasksGroup), tool("list_reminders", remindersGroup))
	if err != nil {
		t.Fatal(err)
	}
	for answer, want := range map[string][]string{
		`{"task":"reminder_list","tools":[],"search":false}`:                                    {"list_reminders"},
		`{"task":"task_list","tools":[],"search":false}`:                                        {"open_tasks"},
		`{"task":"none","tools":["reminders"],"search":false}`:                                  nil,
		`{"task":"reminder_list","tools":["reminders"],"search":false,"changes_reminder":true}`: nil,
	} {
		read = nil
		m := roomy{&scripted{responses: func(req llm.Request) (llm.Completion, error) {
			switch {
			case req.Schema != nil && req.Schema.Name == "proposal_note":
				return llm.Completion{Text: `{"claims_done":false}`, FinishReason: llm.FinishStop}, nil
			case req.Schema != nil:
				return llm.Completion{Text: answer, FinishReason: llm.FinishStop}, nil
			}
			return llm.Completion{Text: "None are set.", FinishReason: llm.FinishStop}, nil
		}}}
		reply(t, newChat(t, Options{LLM: m, Tools: r, Excerpts: found()}), "q")
		if !slices.Equal(read, want) {
			t.Errorf("%s: read %v, want %v", answer, read, want)
		}
	}
}

func TestWhatKayaDidIsReadFromTheRecord(t *testing.T) {
	params := json.RawMessage(`{"type":"object"}`)
	var read []string
	tool := func(name, group string) agent.Tool {
		return agent.Tool{Name: name, Description: "d", Parameters: params, Groups: []agent.Group{{Name: group, Use: "d", Can: "d"}}, Run: func(context.Context, json.RawMessage) (string, error) {
			read = append(read, name)
			return "Mon 28 Dec: done\n  Set a reminder Gym", nil
		}}
	}
	cancel, web, remind := tool("cancel_reminder", remindersGroup), tool("web_search", webGroup), agent.Tool{Name: "set_reminder", Description: "d", Parameters: params, Chats: true, Run: func(context.Context, json.RawMessage) (string, error) { return "", nil }}
	cancel.Unasked, web.Outbound = true, true
	record := tool("action_log", logGroup)
	record.Chats = true
	r, err := agent.NewRegistry(record, tool("list_reminders", remindersGroup), tool("wait_for", watchGroup), cancel, web, remind)
	if err != nil {
		t.Fatal(err)
	}
	for plan, want := range map[string]struct {
		read    []string
		offered bool
	}{
		`{"asks_what_you_did":true,"task":"task_news","tools":[],"search":true}`:                                                                  {[]string{"action_log"}, true},
		`{"asks_what_you_did":true,"task":"reminder_list","tools":["reminders","watch","web"],"search":false,"web":true,"changes_reminder":true}`: {[]string{"action_log"}, true},
		`{"asks_what_you_did":false,"task":"none","tools":["log"],"search":false}`:                                                                {nil, true},
		`not a plan`: {nil, true},
		`{"asks_what_you_did":false,"task":"none","tools":[],"search":false}`: {nil, false},
	} {
		read = nil
		recalled := false
		m := roomy{&scripted{responses: func(req llm.Request) (llm.Completion, error) {
			switch {
			case req.Schema != nil && req.Schema.Name == "proposal_note":
				return llm.Completion{Text: `{"claims_done":true}`, FinishReason: llm.FinishStop}, nil
			case req.Schema != nil:
				return llm.Completion{Text: plan, FinishReason: llm.FinishStop}, nil
			}
			return llm.Completion{Text: "Haan, gym ka reminder set kar diya tha.", FinishReason: llm.FinishStop}, nil
		}}}
		a := reply(t, newChat(t, Options{LLM: m, Tools: r, Excerpts: found(), Recall: func(context.Context, string, []int64, time.Time) ([]memory.Exchange, error) {
			recalled = true
			return nil, nil
		}}), "gym wala reminder set kiya tha kya?")
		if !slices.Equal(read, want.read) {
			t.Errorf("%s: read %v, want %v", plan, read, want.read)
		}
		var offered []string
		for _, req := range answers(m.requests) {
			for _, spec := range req.Tools {
				offered = append(offered, spec.Name)
			}
		}
		if slices.Contains(offered, "action_log") != want.offered || want.read != nil && (slices.Contains(offered, "cancel_reminder") || slices.Contains(offered, "web_search")) {
			t.Errorf("%s: offered %v", plan, offered)
		}
		if want.read != nil && (recalled || strings.Contains(a.Text, noReminderChanged) || strings.Contains(a.Text, notWatching)) {
			t.Errorf("%s: recalled %v, answered %q", plan, recalled, a.Text)
		}
	}
}
