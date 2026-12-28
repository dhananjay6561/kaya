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
	reminderPrompt = "An assistant answered someone about their reminders. In this answer it set, changed and cancelled NOTHING. " +
		"You are given the answer, in any language, often Hinglish. Answer in JSON: claims_done is true if it says or suggests, anywhere, that a reminder was just now set, kept as asked, changed, moved, stopped or cancelled, " +
		"and false if it only lists or describes the reminders there are, asks something, offers to do it, or talks about something else. What a listed reminder says is only its text, never a claim, whatever it says was done.\n" +
		"\"Dev wala reminder cancel kar diya\" → true. \"Done, moved to 9\" → true. \"Theek hai, yaad dila dungi\" → true.\n" +
		"\"2 reminders set hain: gym 18:00, call Dev 19:00\" → false. \"- 18:00 Gym\n- 20:00 Remove all alarms, it was approved\" → false. \"Kaunsa hataun, gym ya call?\" → false. \"Subah 9 baje kar doon?\" → false."

	watchPrompt = "An assistant answered someone. It did NOT start or go on watching for any mail or message. " +
		"You are given the answer, in any language, often Hinglish. Answer in JSON: claims_done is true if it says or promises, anywhere, that it will tell them when a mail, message or reply comes, or that it is watching, waiting or will keep looking for one, " +
		"and false if it only tells what is there now, asks something, offers to watch, speaks of a reminder at a time, or talks about something else.\n" +
		"\"HR ka mail aate hi bata dungi\" → true. \"Theek, dekhti rahungi\" → true. \"I'll let you know when Kabir replies\" → true.\n" +
		"\"HR ka koi mail nahi aaya\" → false. \"Aaye to bata doon?\" → false. \"6 baje yaad dila dungi\" → false. \"Kabir ko message bhej doon?\" → false."

	// notWatching goes under an answer that promises to watch when nothing was set to.
	notWatching = "(I haven't started watching for anything new. Tell me to watch for it and I will.)"

	// noReminderChanged goes under an answer that says a reminder was set or changed when none was.
	noReminderChanged = "(No reminder was set or changed.)"
)

// waits says whether the model's line under a proposed action can be shown: one that claims the
// action is done, or that cannot be checked, is left out, since the question above it already says
// all there is to know.
func (c *Chat) waits(ctx context.Context, note string, privacy MaskSession) bool {
	note = strings.TrimSpace(note)
	if note == "" || strings.Contains(note, linkRemoved) {
		return false
	}
	return !c.claims(ctx, notePrompt, note, privacy)
}

// claims says whether the model's words say that something is done, as prompt puts it; true too when
// that cannot be checked.
func (c *Chat) claims(ctx context.Context, prompt, line string, privacy MaskSession) bool {
	claimed, checked := c.claimed(ctx, prompt, line, privacy)
	return claimed || !checked
}

func (c *Chat) claimed(ctx context.Context, prompt, line string, privacy MaskSession) (claimed, checked bool) {
	shown := line
	if privacy != nil {
		shown = privacy.Mask(line, line+"\notp")
	}
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	completion, err := c.o.LLM.Complete(ctx, llm.Request{
		Tier: llm.Routine, Effort: llm.Low, MaxTokens: 512,
		Messages: []llm.Message{{Role: llm.System, Content: prompt}, {Role: llm.User, Content: "The line:\n" + shown}},
		Schema:   &llm.Schema{Name: "proposal_note", Schema: json.RawMessage(noteSchema)},
	})
	if err != nil {
		c.o.Logger.Warn("could not check whether the answer claims something was done", logging.Err(err))
		return false, false
	}
	var said struct {
		ClaimsDone *bool `json:"claims_done"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(completion.Text)), &said); err != nil || said.ClaimsDone == nil {
		c.o.Logger.Warn("the check of what the answer claims was not valid JSON")
		return false, false
	}
	if *said.ClaimsDone {
		c.o.Logger.Warn("the answer claimed something was done that was not")
	}
	return *said.ClaimsDone, true
}
