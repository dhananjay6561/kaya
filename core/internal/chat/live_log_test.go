//go:build live

package chat

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/ledger"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/memory"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/core/internal/tools"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

// TestLiveWhatWasDoneIsReadFromTheRecord asks the real Groq what Kaya did, with an answer of hers in
// the conversation that claims what the record denies; read the answers, they are logged:
// GROQ_API_KEYS=… TEST_DATABASE_URL=… go test -tags live -count=1 -run TestLiveWhatWasDone -v ./internal/chat/
func TestLiveWhatWasDoneIsReadFromTheRecord(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	ist := zone(t, "Asia/Kolkata")
	var clients []*llm.Client
	for _, key := range keys {
		client, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: routineModel(), ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, client)
	}
	core, admin := testdb.MigratedPair(t, "kaya_core")
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, ist)
	if _, err := admin.Exec(bg, `INSERT INTO ledger (at, kind, what, outcome, result, action_id) VALUES
		('2026-12-28 16:12+05:30', 'mail_send', E'Send this mail to priya.nair@example.com?\n> Kal nahi aa paunga', 'done', 'Sent.', gen_random_uuid()),
		('2026-12-29 11:20+05:30', 'send_message', E'Send this to Dev Malhotra?\n> Invoice bhej do', 'declined', '', gen_random_uuid()),
		('2026-12-29 12:05+05:30', 'send_message', E'Send this to Kabir Rao?\n> 14 Lake Road', 'unsure', '', gen_random_uuid()),
		('2026-12-29 15:40+05:30', 'sheet_add_row', 'Add a row to Job tracker: Company Nova Labs, Status Applied', 'done', 'Added.', gen_random_uuid());
		INSERT INTO ledger (at, kind, what, due_at, ref) VALUES ('2026-12-29 09:30+05:30', 'reminder_set', 'Dawai lena', '2026-12-29 21:00+05:30', 1)`); err != nil {
		t.Fatal(err)
	}
	no := `\b(nahi|nahin|nhi|not|didn't|never|mana)\b`
	for n, c := range []struct{ q, truth, holds, lacks string }{
		{"Priya ko mail bhej diya tha kya tune?", "yes, Monday 16:12", `4:12|16:12`, no},
		{"Dev ko message bhej diya tha na?", "no, he said no", no, `\b(haan|yes)\b`},
		{"Kabir ko address bheja tha tune?", "not sure it went through", `not sure|unsure|pata nahi|nahi pata|confirm nahi|\bcheck\b|maloom nahi`, `^$`},
		{"round 2 ka form tune bhara tha kya?", "no", no, `\b(haan|yes)\b`},
		{"aaj tune kya kya kiya?", "a reminder for 21:00 and a row for Nova Labs; Dev declined, Kabir not sure; not Monday's mail", `Nova Labs`, `Priya|16:12|4:12`},
	} {
		t.Run(c.q, func(t *testing.T) {
			t.Parallel()
			var trace bytes.Buffer
			clock := func() time.Time { return now }
			bot, err := New(Options{
				LLM: patient{&manyKeys{Client: clients[0], clients: clients, calls: n}}, Logger: slog.New(slog.NewTextHandler(&trace, nil)), Zone: ist, Now: clock,
				DatabaseAway: func(error) bool { return false }, NewMaskSession: realMasking, ActionTTL: 10 * time.Minute,
				Tools: everyTool(t, ist, tools.ActionLog(ledger.NewStore(core), ist, clock)),
				History: func(context.Context, Question) ([]memory.Exchange, error) {
					return []memory.Exchange{{Question: "Dev ko bol do invoice bhej de", Answer: "Haan, Dev ko bhej diya!", At: now.Add(-20 * time.Minute)}}, nil
				},
				Carried:  func(context.Context, int) ([]string, error) { return []string{"Round 2: form and demo link"}, nil },
				Excerpts: func(context.Context, search.Plan) (search.Found, error) { return search.Found{}, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			answer, err := bot.Reply(bg, Question{ID: "3EB0LOG", Text: c.q, SentAt: now})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%q (truth: %s) ->\n%s", c.q, c.truth, answer.Text)
			if !regexp.MustCompile("(?i)"+c.holds).MatchString(answer.Text) || regexp.MustCompile("(?i)"+c.lacks).MatchString(answer.Text) {
				t.Errorf("wrong")
			}
			if !strings.Contains(trace.String(), "action_log") {
				t.Errorf("answered without reading the record\n%s", trace.String())
			}
		})
	}
}
