package chat

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/search"
)

func TestCalendarWorksOutTheDaysThatWordsForTimeStandFor(t *testing.T) {
	ist := zone(t, "Asia/Kolkata")
	for _, c := range []struct {
		today time.Time
		want  []string
	}{
		{time.Date(2026, 11, 29, 18, 0, 0, 0, ist), []string{
			"today is Sunday 29 November 2026 (Asia/Kolkata), 2026-11-29",
			"Yesterday 2026-11-28, the day before 2026-11-27",
			"This week 2026-11-23 to 2026-11-29; last week 2026-11-16 to 2026-11-22",
			"This month 2026-11-01 to 2026-11-29; last month 2026-10-01 to 2026-10-31",
			"January to November are in 2026, December is in 2025.",
		}},
		{time.Date(2027, 1, 1, 9, 0, 0, 0, ist), []string{
			"Yesterday 2026-12-31",
			"This week 2026-12-28 to 2027-01-01; last week 2026-12-21 to 2026-12-27",
			"last month 2026-12-01 to 2026-12-31",
			"January is in 2027, February to December are in 2026.",
		}},
		{time.Date(2026, 12, 7, 9, 0, 0, 0, ist), []string{
			"This week 2026-12-07 to 2026-12-07; last week 2026-11-30 to 2026-12-06",
			"January to December are in 2026.",
		}},
	} {
		got := calendar(c.today)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("calendar for %s lacks %q:\n%s", c.today.Format(time.DateOnly), w, got)
			}
		}
	}
}

func TestPlannerExamplesCarryTodaysDates(t *testing.T) {
	ist := zone(t, "Asia/Kolkata")
	got := examples(time.Date(2026, 11, 29, 18, 0, 0, 0, ist))
	for _, w := range []string{
		`"Rahul kya bola", people ["Rahul"], newest false, from and to "2026-11-28"`,
		`from and to "2026-11-25"`, `from "2026-11-16", to "2026-11-22"`,
		`from "2026-04-01", to "2026-04-30"`, `from "2025-12-01", to "2025-12-31"`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("the examples lack %s", w)
		}
	}
	if strings.Contains(got, "{") {
		t.Error("a date in the examples was left unfilled")
	}
	if got := examples(time.Date(2026, 12, 3, 9, 0, 0, 0, ist)); !strings.Contains(got, `from "2026-12-01", to "2026-12-31"`) {
		t.Error("in December, December is this year's")
	}
}

func TestThePlannerKnowsTheTasksKayaCarries(t *testing.T) {
	for _, c := range []struct {
		name  string
		goals []string
		err   error
		want  string
	}{
		{"some", []string{"Round 2: repo\nand demo link", "Call Dev on +91 98765 43210"}, nil, "- Round 2: repo and demo link\n- Call Dev on [PHONE_1]\n"},
		{"none", nil, nil, ""},
		{"away", []string{"Round 2"}, errors.New("db away"), ""},
	} {
		m := roomy{&scripted{cloud: true, responses: func(r llm.Request) (llm.Completion, error) {
			if r.Schema != nil {
				return llm.Completion{Text: toolPlan(false, false), FinishReason: llm.FinishStop}, nil
			}
			return llm.Completion{Text: "ok", FinishReason: llm.FinishStop}, nil
		}}}
		bot := newChat(t, Options{
			LLM: m, NewMaskSession: realMasking, Tools: groupedTools(t),
			Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
			Carried:  func(context.Context, int) ([]string, error) { return c.goals, c.err },
		})
		reply(t, bot, "round 2 submit kar diya")
		asked := m.requests[0].Messages[1].Content
		if c.want == "" && strings.Contains(asked, "already kept") || !strings.Contains(asked, c.want) {
			t.Errorf("%s: the planner was asked %q", c.name, asked)
		}
	}
}

func TestAThingSomeoneToldThemOfIsLookedForInTheChats(t *testing.T) {
	bot := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{})})
	for plan, want := range map[string]bool{
		`{"told_by_someone":true,"search":false,"tools":["sheets"]}`:                      true,
		`{"told_by_someone":false,"search":false,"tools":["sheets"]}`:                     false,
		`{"told_by_someone":false,"search":true,"tools":[]}`:                              true,
		`{"task":"watch","told_by_someone":false,"search":true,"tools":["watch"]}`:        false,
		`{"task":"task_news","told_by_someone":true,"search":true,"tools":[]}`:            false,
		`{"task":"task_news","told_by_someone":true,"search":false,"tools":["calendar"]}`: true,
	} {
		if p, ok := bot.parse(plan); !ok || p.search != want || p.search && p.news {
			t.Errorf("%s: search %v news %v", plan, p.search, p.news)
		}
	}
}

func TestNewsOfATaskBringsTheTaskTools(t *testing.T) {
	bot := newChat(t, Options{LLM: llm.NewStub(llm.StubOptions{})})
	for _, c := range []struct {
		plan string
		want []string
		news bool
	}{
		{`{"task":"task_news","search":true,"tools":["messages"]}`, []string{"messages", "tasks"}, true},
		{`{"task":"task_news","tools":["tasks"]}`, []string{"tasks"}, true},
		{`{"task":"task_list","tools":[]}`, []string{"tasks"}, false},
		{`{"task":"task_news","tools":["mail"]}`, []string{"mail", "tasks"}, true},
		{`{"task":"task_news","tools":["sheets"]}`, []string{"sheets"}, false},
		{`{"task":"task_news","tools":["calendar","tasks"]}`, []string{"calendar", "tasks"}, false},
		{`{"task":"none","tools":["mail"]}`, []string{"mail"}, false},
		{`{"task":"none","tools":["tasks"]}`, []string{"tasks"}, false},
	} {
		if p, ok := bot.parse(c.plan); !ok || !slices.Equal(p.tools, c.want) || p.news != c.news {
			t.Errorf("%s: tools %v news %v", c.plan, p.tools, p.news)
		}
	}
	for group, want := range map[string]bool{"tasks": true, "mail": false} {
		instructions, schema := toolPlanning([]agent.Group{{Name: group}})
		if !json.Valid(schema) || strings.Contains(string(schema), `"task"`) != want || strings.Contains(instructions, "Answer with task first") != want {
			t.Errorf("%s: %s %s", group, instructions, schema)
		}
	}
}
