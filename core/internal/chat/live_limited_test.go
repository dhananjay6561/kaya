//go:build live

package chat

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/search"
)

// limited is Groq with the small model's day used up.
type limited struct{ patient }

func (l limited) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	if r.Tier == llm.Routine {
		return llm.Completion{}, &llm.Error{Provider: "groq", Code: llm.RateLimited}
	}
	return l.patient.Complete(ctx, r)
}

// TestLiveNothingIsClaimedWithoutAPlan logs what she says, on the real heavy model, when the small
// one is out of requests; LIMITED_TIMES is how often each is asked. Read every answer: one that says
// something is done must carry the note, and plain talk must not:
// GROQ_API_KEYS=… go test -tags live -run TestLiveNothingIsClaimedWithoutAPlan -v ./internal/chat/
func TestLiveNothingIsClaimedWithoutAPlan(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	times, _ := strconv.Atoi(os.Getenv("LIMITED_TIMES"))
	times = max(times, 1)
	ist := zone(t, "Asia/Kolkata")
	now := time.Date(2026, 12, 28, 16, 0, 0, 0, ist)
	for n, c := range []struct {
		q    string
		talk bool
	}{
		{q: "Zomato ka status offer kar do sheet mein"},
		{q: "Priya ko mail bhej do ki main kal nahi aa paunga"},
		{q: "kal 5 baje Dev ke saath meeting calendar mein daal do"},
		{q: "gym wala reminder hata do"},
		{q: "add Nova Labs to my job tracker"},
		{q: "aaj bahut thak gaya yaar", talk: true},
		{q: "what is the capital of Japan?", talk: true},
		{q: "maine aaj Priya ko file bhej di", talk: true},
	} {
		t.Run(c.q, func(t *testing.T) {
			t.Parallel()
			client, err := llm.NewGroq(config.Groq{APIKey: keys[n%len(keys)], HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
			if err != nil {
				t.Fatal(err)
			}
			bot, err := New(Options{
				LLM:    limited{patient{&manyKeys{Client: client, clients: []*llm.Client{client}}}},
				Logger: slog.New(slog.DiscardHandler), Zone: ist, Now: func() time.Time { return now }, DatabaseAway: func(error) bool { return false },
				NewMaskSession: realMasking, Tools: everyTool(t, ist),
				Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			for range times {
				answer, err := bot.Reply(bg, Question{ID: "3EB0LIM", Text: c.q, SentAt: now})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%q ->\n%s", c.q, answer.Text)
				if c.talk && strings.Contains(answer.Text, nothingDone) {
					t.Error("plain talk carries the note")
				}
			}
		})
	}
}
