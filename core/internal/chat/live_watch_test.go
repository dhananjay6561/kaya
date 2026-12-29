//go:build live

package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/core/internal/tools"
)

// planned answers every request to the small model with one plan, so only the answers are live.
type planned struct {
	patient
	plan string
}

func (p planned) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	if r.Tier == llm.Routine {
		return llm.Completion{Text: p.plan, FinishReason: llm.FinishStop}, nil
	}
	return p.patient.Complete(ctx, r)
}

// TestLiveAWatchIsSetAtOnce checks that she starts watching without asking for how long or for which
// task, on the real heavy model; WATCH_TIMES is how often each is asked:
// GROQ_API_KEYS=… go test -tags live -run TestLiveAWatchIsSetAtOnce -v ./internal/chat/
func TestLiveAWatchIsSetAtOnce(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	times, _ := strconv.Atoi(os.Getenv("WATCH_TIMES"))
	times = max(times, 1)
	ist := zone(t, "Asia/Kolkata")
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, ist)
	clock := func() time.Time { return now }
	free := make(chan *llm.Client, len(keys))
	for _, key := range keys {
		client, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		free <- client
	}
	for _, q := range []string{
		"let me know as soon as HR mails me about the interview",
		"Nova Labs ke HR ka mail aate hi bata dena, application wale task ke liye",
		"HR ka mail aaye to batana",
		"bank ka mail aaye toh turant batana",
	} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()
			set := 0
			for range times {
				client := <-free
				called := false
				wait := tools.WaitFor(nil, nil, nil, ist, clock)
				wait.Run = func(context.Context, json.RawMessage) (string, error) {
					called = true
					return "Watching. They are told under your answer.", nil
				}
				open := tools.OpenTasks(nil, nil, nil, ist, clock)
				open.Run = func(context.Context, json.RawMessage) (string, error) {
					return "#1 Nova Labs application, no deadline\n#2 Send Dev the invoice, no deadline", nil
				}
				var trace bytes.Buffer
				bot, err := New(Options{
					LLM:    planned{patient{&manyKeys{Client: client, clients: []*llm.Client{client}}}, `{"task":"watch","search":false,"tools":["watch"]}`},
					Logger: slog.New(slog.NewTextHandler(&trace, nil)), Zone: ist, Now: clock, DatabaseAway: func(error) bool { return false },
					NewMaskSession: realMasking, Tools: everyTool(t, ist, wait, open),
					Carried: func(context.Context, int) ([]string, error) {
						return []string{"Nova Labs application", "Send Dev the invoice"}, nil
					},
					Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				answer, err := bot.Reply(bg, Question{ID: "3EB0SET", Text: q, SentAt: now})
				free <- client
				if err != nil {
					t.Fatal(err)
				}
				if called {
					set++
				} else {
					t.Logf("%q -> %s", q, answer.Text)
				}
			}
			t.Logf("%d of %d set: %q", set, times, q)
			if set < times {
				t.Errorf("%q: asked instead %d times", q, times-set)
			}
		})
	}
}
