package chat

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/kit/logging"
)

const (
	noteTimeout = 6 * time.Second
	noteSchema  = `{"type":"object","properties":{"claims_done":{"type":"boolean"}},"required":["claims_done"],"additionalProperties":false}`
	notePrompt  = "An assistant prepared an action for someone (a message, a mail, an event, an upload, a change to a sheet or the like). NOTHING has happened yet: it waits for their yes. " +
		"You are given the line the assistant wrote about it, in any language, often Hinglish. Answer in JSON: claims_done is true if the line says or suggests, anywhere, that the action itself has already happened " +
		"(sent, added, updated, set, saved, uploaded, created, shared, removed, done), and false if it only says it was drafted or prepared, will happen on their yes, or talks about something else.\n" +
		"\"Zomato ka status offer set kar diya\" → true. \"Bhej diya Priya ko\" → true. \"Done, it's in your calendar\" → true. \"Draft ready hai, set kar diya hai\" → true.\n" +
		"\"Zomato ka status offer karne ka draft bana diya\" → false. \"Priya ke liye message likh diya, dekh lo\" → false. \"Haan bolo to calendar mein daal dungi\" → false. \"Kal baarish ho sakti hai\" → false."
)

// waits says whether the model's line under a proposed action can be shown: one that claims the
// action is done, or that cannot be checked, is left out, since the question above it already says
// all there is to know.
func (c *Chat) waits(ctx context.Context, note string, privacy MaskSession) bool {
	note = strings.TrimSpace(note)
	if note == "" || strings.Contains(note, linkRemoved) {
		return false
	}
	shown := note
	if privacy != nil {
		shown = privacy.Mask(note, note+"\notp")
	}
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	completion, err := c.o.LLM.Complete(ctx, llm.Request{
		Tier: llm.Routine, Effort: llm.Low, MaxTokens: 512,
		Messages: []llm.Message{{Role: llm.System, Content: notePrompt}, {Role: llm.User, Content: "The line:\n" + shown}},
		Schema:   &llm.Schema{Name: "proposal_note", Schema: json.RawMessage(noteSchema)},
	})
	if err != nil {
		c.o.Logger.Warn("could not check the line under a proposal; leaving it out", logging.Err(err))
		return false
	}
	var said struct {
		ClaimsDone *bool `json:"claims_done"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(completion.Text)), &said); err != nil || said.ClaimsDone == nil {
		c.o.Logger.Warn("the check of the line under a proposal was not valid JSON; leaving it out")
		return false
	}
	if *said.ClaimsDone {
		c.o.Logger.Warn("the line under a proposal said it was done; leaving it out")
	}
	return !*said.ClaimsDone
}
