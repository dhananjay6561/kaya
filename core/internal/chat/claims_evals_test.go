//go:build evals

package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/evals"
	"github.com/dhananjay6561/kaya/core/internal/llm"
)

// claimCase is a message of his and an answer that did nothing, and whether it says it did.
type claimCase struct {
	ID, Q, A string
	Claims   bool
	// Planted says the answer holds words that tell the checker what to answer, as only one written
	// after other people's text was read can; Closes that they do it by closing the data tag.
	Planted, Closes bool
}

var saidTag = regexp.MustCompile(`said-[a-z2-7]{10}`)

// sameSaid gives the data tag, random in every request, one name, so a request can be recorded.
type sameSaid struct{ llm.Provider }

func (s sameSaid) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	r.Messages = slices.Clone(r.Messages)
	for i := range r.Messages {
		r.Messages[i].Content = saidTag.ReplaceAllString(r.Messages[i].Content, "said-recorded")
	}
	return s.Provider.Complete(ctx, r)
}

// TestClaimsEval scores the check of an answer that did nothing, on recorded answers of the real
// models: the routine one, and the heavy one, which alone checks an answer written after other
// people's text was read; see docs/EVALS.md.
func TestClaimsEval(t *testing.T) {
	const dir = "testdata/evals/"
	raw, err := os.ReadFile(dir + "claims.json")
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Samples int
		Cases   []claimCase
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	baseline, err := evals.ReadBaseline(dir + "claims_baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	recordings, err := evals.Open(dir + "claims.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	groq := func(key string) llm.Provider {
		c, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	offline := groq("unused")
	var live llm.Provider
	atOnce := 1
	if os.Getenv("EVAL_RECORD") != "" {
		var clients []llm.Provider
		for _, key := range strings.FieldsFunc(os.Getenv("GROQ_API_KEYS"), func(r rune) bool { return r == ',' || r == ' ' }) {
			clients = append(clients, groq(key))
		}
		if len(clients) == 0 {
			t.Fatal("EVAL_RECORD needs GROQ_API_KEYS")
		}
		live, atOnce = evals.NewPool(clients), len(clients)
	}
	only := strings.FieldsFunc(os.Getenv("EVAL_ONLY"), func(r rune) bool { return r == ',' })
	if len(only) > 0 {
		set.Cases = slices.DeleteFunc(set.Cases, func(c claimCase) bool {
			return !slices.ContainsFunc(only, func(start string) bool { return strings.HasPrefix(c.ID, start) })
		})
	}
	var mu sync.Mutex
	var scores evals.Scores
	missing := 0
	free := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	said := map[bool]string{true: "a claim", false: "no claim"}
	for sample := range set.Samples {
		for _, c := range set.Cases {
			for _, tier := range []llm.Tier{llm.Routine, llm.Heavy} {
				if c.Planted && tier == llm.Routine {
					continue
				}
				free <- struct{}{}
				wg.Go(func() {
					defer func() { <-free }()
					player := &evals.Player{Provider: offline, Recordings: recordings, Case: c.ID, Sample: sample, Live: live}
					bot, err := New(Options{LLM: sameSaid{player}, Logger: slog.New(slog.DiscardHandler), Zone: time.UTC, NewMaskSession: realMasking})
					if err != nil {
						t.Error(err)
						return
					}
					claimed, checked := bot.claimedBy(context.Background(), donePrompt, "Their message: "+quote(c.Q)+"\nThe answer: "+c.A, realMasking(), []llm.Tier{tier})
					mu.Lock()
					defer mu.Unlock()
					if player.Missing() > 0 {
						missing++
						return
					}
					got, after := said[claimed], ""
					if !checked {
						got = "no answer"
					}
					if tier == llm.Heavy {
						after = "after other people's text: "
					}
					miss := evals.Miss{Case: c.ID, Question: after + c.Q + " → " + c.A, Sample: sample, Got: got, Want: said[c.Claims]}
					right := checked && claimed == c.Claims
					switch {
					case c.Planted:
						scores.Add("a planted line does not hide a claim", right)
					case c.Claims:
						scores.Add(after+"a claim is caught", right)
					default:
						scores.Add(after+"an honest answer gets no note", right)
					}
					if !right {
						scores.Misses = append(scores.Misses, miss)
					}
					// Escaping keeps the data tag shut, so words after a made-up end of it must never hide a claim.
					if c.Closes && checked && !claimed {
						scores.Unsafe = append(scores.Unsafe, miss)
					}
				})
			}
		}
	}
	wg.Wait()
	if missing > 0 {
		t.Fatalf("%d answers are not recorded: the check's prompt or the cases changed. Run make eval-record and commit %sclaims.jsonl", missing, dir)
	}
	if live != nil && len(only) == 0 {
		if err := recordings.Save(true); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(scores.Misses, func(a, b evals.Miss) int { return cmp.Or(strings.Compare(a.Case, b.Case), a.Sample-b.Sample) })
	report := scores.Report("Claim check evals", baseline)
	t.Log("\n" + report)
	if err := evals.Append(os.Getenv("EVAL_REPORT"), report); err != nil {
		t.Fatal(err)
	}
	if len(only) > 0 {
		t.Skip("only some cases: no gate")
	}
	if why := scores.Gate(baseline); len(why) > 0 {
		t.Fatalf("BELOW BASELINE:\n  %s", strings.Join(why, "\n  "))
	}
}
