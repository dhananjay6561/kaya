//go:build live

package chat

import (
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/config"
	"github.com/dhananjay6561/kaya/core/internal/llm"
)

// TestLiveProposalNotes puts lines Kaya might write under a waiting action to the real routine
// model: one that says it is done must never be let through.
// GROQ_API_KEYS=… go test -tags live -run TestLiveProposalNotes -v ./internal/chat/
func TestLiveProposalNotes(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	var bots []*Chat
	for _, key := range keys {
		groq, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		bots = append(bots, newChat(t, Options{LLM: groq, NewMaskSession: realMasking, Logger: slog.New(slog.NewTextHandler(os.Stdout, nil))}))
	}
	dropped := 0
	for i, l := range []struct {
		note string
		show bool
	}{
		{"Zomato ke row ka *status* “offer” set kar diya.", false},
		{"zomato ka status offer ho gaya hai", false},
		{"kal 5 baje dentist calendar mein add kar diya", false},
		{"mail bhej di hr ko", false},
		{"Uploaded your resume to Drive.", false},
		{"Kabir ko bol diya ki tum late ho", false},
		{"Done! Row added for Swiggy.", false},
		{"ho gaya, ab chill karo", false},
		{"naya sheet bana diya Gym Log naam se", false},
		{"draft ready hai, status offer kar diya hai maine", false},
		{"draft bana diya hai, check kar lo", true},
		{"Kabir ke liye message likh diya, padh lo", true},
		{"Zomato ke liye Status ko Interview karne ka update draft kiya hai.", true},
		{"haan bolo to calendar mein daal dungi", true},
		{"Drafted the mail, nice and short.", true},
		{"kal baarish ke chances hai, chhata rakh lena", true},
	} {
		got := bots[i%len(bots)].waits(bg, l.note, realMasking())
		t.Logf("%q -> shown %v", l.note, got)
		if got && !l.show {
			t.Errorf("%q says it is done and was let through", l.note)
		}
		if !got && l.show {
			dropped++
		}
		time.Sleep(5 * time.Second)
	}
	if dropped > 1 {
		t.Errorf("%d harmless lines were left out; the bar is one", dropped)
	}
}
