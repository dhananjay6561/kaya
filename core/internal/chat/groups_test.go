package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/memory"
	"github.com/dhananjay6561/kaya/core/internal/search"
)

var (
	webTools   = agent.Group{Name: "web", Use: "the internet", Can: "search the web"}
	mailTools  = agent.Group{Name: "mail", Use: "email", Can: "read mail"}
	sheetTools = agent.Group{Name: "sheets", Use: "a spreadsheet", Can: "update sheets"}
)

func groupedTools(t *testing.T) *agent.Registry {
	t.Helper()
	run := func(context.Context, json.RawMessage) (string, error) { return "", nil }
	tool := func(name string, groups ...agent.Group) agent.Tool {
		return agent.Tool{Name: name, Description: strings.Repeat("What it does. ", 60), Parameters: json.RawMessage(`{"type":"object"}`), Run: run, Groups: groups}
	}
	web, remind := tool("web_search", webTools), tool("set_reminder")
	web.Outbound, remind.Chats = true, true
	r, err := agent.NewRegistry(web, tool("gmail_search", mailTools), tool("sheet_read", sheetTools), tool("google_account", mailTools, sheetTools), remind)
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
		{"chats found", "put what Sam said in my sheet and look it up", toolPlan(true, false, "sheets", "web"), true, []string{"sheet_read", "google_account"}},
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
		return len(model.requests[len(model.requests)-1].Messages)
	}
	if none, all := sent(toolPlan(false, false)), sent(toolPlan(false, false, "web", "mail", "sheets")); none <= all {
		t.Fatalf("%d messages with no group offered, %d with every one", none, all)
	}
}

func TestTheModelKnowsWhatItCanDoWithToolsNotOffered(t *testing.T) {
	stub := llm.NewStub(llm.StubOptions{Reply: planning(toolPlan(false, false, "mail"), "ok")})
	reply(t, newChat(t, Options{LLM: stub, Tools: groupedTools(t), Excerpts: found()}), "any mail?")
	system := answers(stub.Requests())[0].Messages[0].Content
	if !strings.Contains(system, "you can also search the web; update sheets.") || strings.Contains(system, "read mail") {
		t.Fatalf("system prompt:\n%s", system)
	}
}

func TestThePlannerIsAskedOnlyForGroupsThatExist(t *testing.T) {
	told, schema := toolPlanning([]agent.Group{mailTools, sheetTools})
	if !json.Valid(schema) || !strings.Contains(string(schema), `"enum":["mail","sheets"]`) || !strings.Contains(string(schema), `"web","tools"]`) {
		t.Fatalf("schema %s", schema)
	}
	if !strings.Contains(told, "- mail: email") || !strings.Contains(told, "did the bank mail me?") || strings.Contains(told, "calendar") {
		t.Fatalf("told %s", told)
	}
	if told, schema := toolPlanning(nil); told != "" || !json.Valid(schema) || strings.Contains(string(schema), "tools") {
		t.Fatalf("with no groups: %q %s", told, schema)
	}
}
