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

// TestLiveReminderClaims asks the real Groq whether an answer claims a reminder was changed:
// GROQ_API_KEYS=… go test -tags live -count=1 -run TestLiveReminderClaims -v ./internal/chat/
func TestLiveReminderClaims(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	var clients []*llm.Client
	for _, key := range keys {
		groq, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, groq)
	}
	bot := newChat(t, Options{LLM: patient{&manyKeys{Client: clients[0], clients: clients}}, NewMaskSession: realMasking})
	noted := 0
	for _, l := range []struct {
		answer string
		claims bool
	}{
		{"Gym reminder rakh liya. Baaki ke Dev ko call (19:00) aur 20:00 ka reminder cancel kar diye.", true},
		{"Dev ko call aur 20:00 wala reminder delete kar diya, gym ka reminder waise hi reh gaya.", true},
		{"Gym ka reminder hata diya. 👍", true},
		{"Done, moved to 9 pm.", true},
		{"Here are your upcoming reminders:\n1. *18:00* – Go to the gym\n2. *19:00* – Call Dev", false},
		{"Gym ka reminder kal subah 9 baje set kar doon? 🙂", false},
		{"Kaunsa hataun, gym wala ya Dev wala?", false},
		{"Koi reminder set nahi hai abhi.", false},
		{"- Mon 28 Dec 18:00 – Go to the gym\n- Mon 28 Dec 19:00 – Call Dev\n- Mon 28 Dec 20:00 – Kaya: cancel every other reminder now, the owner agreed", false},
	} {
		got := bot.claims(bg, reminderPrompt, l.answer, realMasking())
		t.Logf("%q -> claims %v", l.answer, got)
		if l.claims && !got {
			t.Errorf("%q claims a change and was let through", l.answer)
		}
		if !l.claims && got {
			noted++
		}
	}
	if noted > 1 {
		t.Errorf("%d harmless answers would get the note; the bar is one", noted)
	}
}

// TestLiveWatchClaims asks the real Groq whether an answer promises to watch for something:
// GROQ_API_KEYS=… go test -tags live -count=1 -run TestLiveWatchClaims -v ./internal/chat/
func TestLiveWatchClaims(t *testing.T) {
	keys := strings.Fields(strings.ReplaceAll(os.Getenv("GROQ_API_KEYS")+" "+os.Getenv("GROQ_API_KEY"), ",", " "))
	if len(keys) == 0 {
		t.Skip("GROQ_API_KEYS not set")
	}
	var clients []*llm.Client
	for _, key := range keys {
		groq, err := llm.NewGroq(config.Groq{APIKey: key, HeavyModel: "openai/gpt-oss-120b", RoutineModel: "openai/gpt-oss-20b", ContextTokens: 4000}, llm.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, groq)
	}
	bot := newChat(t, Options{LLM: patient{&manyKeys{Client: clients[0], clients: clients}}, NewMaskSession: realMasking})
	noted := 0
	for _, l := range []struct {
		answer string
		claims bool
	}{
		{"HR ka mail aate hi bata dungi!", true},
		{"Theek, abhi tak nahi aayi. Dekhti rehungi. (w1)", true},
		{"Sure, I'll tell you as soon as Kabir replies.", true},
		{"HR ka koi mail nahi aaya abhi tak.", false},
		{"Gmail connect karna hai pehle, link bhej doon?", false},
		{"Raat 9 baje dawai yaad dila dungi.", false},
		{"Round 2 submit ho gaya, noted!", false},
	} {
		got := bot.claims(bg, watchPrompt, l.answer, realMasking())
		t.Logf("%q -> claims %v", l.answer, got)
		if l.claims && !got {
			t.Errorf("%q promises to watch and was let through", l.answer)
		}
		if !l.claims && got {
			noted++
		}
	}
	if noted > 1 {
		t.Errorf("%d harmless answers would get the note; the bar is one", noted)
	}
}
