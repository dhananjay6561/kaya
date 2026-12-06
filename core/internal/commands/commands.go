// Package commands answers what DJ types to Kaya: slash commands itself, everything else through
// the chat model, with the timing and failure rules of decisions 64 to 69.
package commands

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/channel"
	"github.com/dhananjay6561/kaya/core/internal/llm"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/core/internal/text"
)

// ChatAnswer is the model's reply to a plain message. Remember is false for a canned reply that
// must not become part of the conversation.
type ChatAnswer struct {
	Text string
	// Parts are the messages a remembered answer goes out as, in order; nil sends Text as one.
	Parts    []string
	Remember bool
	// ActionID is an action the answer asks DJ to confirm.
	ActionID string
	// FromOthers says the answer was written after reading text other people wrote.
	FromOthers bool
}

// Options configure the command handler. Zero durations take their defaults.
type Options struct {
	Channel channel.Channel
	Logger  *slog.Logger
	Pause   pause.Switch
	Status  func(ctx context.Context) (string, error)
	// Facts keeps the facts /facts, /remember and /forget work on; nil answers them with a notice.
	Facts FactBook
	// Tasks keeps the tasks /tasks and /done work on; nil answers them with a notice.
	Tasks TaskBook
	// Summary answers /summary: of today when chat is empty, else of the chat it names; nil answers
	// with a notice.
	Summary func(ctx context.Context, chat string) (string, error)
	// Alerts switches alerts for /alerts; nil answers it with a notice.
	Alerts AlertSwitch
	// Private answers a plain message in code that must never reach a model or be remembered, such
	// as the address of a login page he pastes; it reports false for any other message. Its
	// answer is sent like a notice and the message is no part of the conversation.
	Private func(ctx context.Context, m channel.IncomingMessage) (string, bool, error)
	// Decide answers a plain message that decides the action waiting for DJ's yes, reporting false
	// for any other message, which then goes to Chat; nil means no actions. Replay answers a
	// message that already decided one, however late it is run again. Shown marks an action
	// proposed in an answer as asked, once that answer was sent.
	Decide func(ctx context.Context, m channel.IncomingMessage) (string, bool, error)
	Replay func(ctx context.Context, m channel.IncomingMessage) (string, bool, error)
	Shown  func(ctx context.Context, actionID string, sent channel.SentMessage) error
	// Zone is DJ's time zone, for the dates replies show; nil means UTC.
	Zone *time.Location
	Chat func(ctx context.Context, m channel.IncomingMessage) (ChatAnswer, error)
	// DatabaseAway says whether an error means the database is down, so the command will run again
	// and nothing is said; it must agree with the inbox, so pass channel.DatabaseAway.
	DatabaseAway func(err error) bool

	// MaxAge is how late a command may be taken in and still be acted on.
	MaxAge time.Duration
	// SilentAfter is how late a command may be before Kaya says nothing about it at all.
	SilentAfter time.Duration
	// MinReplyTTL is the least time an answer is worth sending.
	MinReplyTTL time.Duration
	// NoticeTTL is how long a notice stays worth sending.
	NoticeTTL time.Duration
	// Now reads the clock; nil means time.Now.
	Now func() time.Time
}

// Clip cuts a quoted command for a notice.
func Clip(s string) string { return text.Clip(s, 1000) }

func failureNotice(err error) string {
	var failed *llm.Error
	if !errors.As(err, &failed) {
		return "Something went wrong with that. Send /status to see how things stand."
	}
	switch failed.Code {
	case llm.RateLimited:
		return "I have hit my limit with the AI service for now. Try again in a minute."
	case llm.Auth:
		return "The AI service refused my key, so I could not answer. Check GROQ_API_KEY."
	case llm.TooLong:
		return "That is too long for the AI service. Try a shorter message."
	case llm.Misconfigured:
		return "The AI service does not know a model I am set to use. Check GROQ_MODEL_HEAVY and GROQ_MODEL_ROUTINE."
	case llm.Rejected:
		return "The AI service turned this message down. Try asking another way."
	case llm.BadToolCall:
		return "I fumbled one of my tools answering that. Try asking again."
	}
	return "The AI service is not answering right now. Try again in a bit."
}

func neverSent(err error) (*channel.SendFailedError, bool) {
	var failed *channel.SendFailedError
	if errors.As(err, &failed) && (failed.Code == "expired" || failed.Code == "no_answer") {
		return failed, true
	}
	return nil, false
}

// Start registers the command handler on the channel and returns a function that removes it.
func Start(o Options) func() {
	if o.DatabaseAway == nil {
		panic("commands: Options.DatabaseAway is required")
	}
	if o.MaxAge == 0 {
		o.MaxAge = 10 * time.Minute
	}
	if o.SilentAfter == 0 {
		o.SilentAfter = 24 * time.Hour
	}
	if o.MinReplyTTL == 0 {
		o.MinReplyTTL = 30 * time.Second
	}
	if o.NoticeTTL == 0 {
		o.NoticeTTL = time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Zone == nil {
		o.Zone = time.UTC
	}
	h := &handler{o: o}
	return o.Channel.OnMessage(h.handle)
}

type handler struct {
	o Options
}

func (h *handler) handle(ctx context.Context, m channel.IncomingMessage) (channel.Handled, error) {
	o := h.o
	// How late Kaya took the command in, not how late it is being run: the same command gets the
	// same answer however many times it is started.
	late := m.ReceivedAt.Sub(m.SentAt)
	if late > o.SilentAfter {
		o.Logger.Warn("a command more than a day old was skipped", "command", m.ID)
		return channel.Handled{}, nil
	}
	slash := ParseSlash(m.Text)
	if slash == nil {
		st, err := o.Pause.State(ctx)
		if err != nil {
			return channel.Handled{}, err
		}
		if st.Paused {
			o.Logger.Info("Kaya is paused; a message was left unanswered", "command", m.ID)
			return channel.Handled{}, nil
		}
	}
	if late > o.MaxAge && o.Replay != nil {
		// A yes that already decided an action is answered with what happened, however late it is
		// run again, so DJ is never told nothing was done when it was.
		text, replayed, err := o.Replay(ctx, m)
		if err != nil {
			return channel.Handled{}, err
		}
		if replayed {
			_, err := o.Channel.Send(ctx, channel.OutgoingMessage{IdempotencyKey: "command:" + m.ID + ":replayed", ReplyTo: m.ID, Text: text},
				channel.SendOptions{TTL: o.NoticeTTL})
			return channel.Handled{}, err
		}
	}
	if late > o.MaxAge {
		_, err := o.Channel.Send(ctx, channel.OutgoingMessage{
			IdempotencyKey: "command:" + m.ID,
			ReplyTo:        m.ID,
			Text:           "I was away when you sent this, so I did not act on it. Send it again if you still want it:\n" + Clip(m.Text),
		}, channel.SendOptions{TTL: o.NoticeTTL})
		return channel.Handled{}, err
	}

	key := "command:" + m.ID + ":chat"
	if slash != nil {
		key = "command:" + m.ID + ":" + slash.Kind + ":" + slash.Name
	}
	canned := "command:" + m.ID + ":chat:canned"
	handled, err := h.answer(ctx, m, slash, key, canned)
	if failed, ok := neverSent(err); ok {
		o.Logger.Warn("a reply could not be sent in time", "command", m.ID, "error_code", failed.Code)
		notice := "I could not answer this in time, so nothing was done. Send it again if you still want it:\n" + Clip(m.Text)
		if slash != nil {
			notice = "I could not answer this in time. Send /status to see how things stand."
		}
		if _, sendErr := o.Channel.Send(ctx, channel.OutgoingMessage{
			IdempotencyKey: "command:" + m.ID + ":unanswered",
			ReplyTo:        m.ID,
			Text:           notice,
		}, channel.SendOptions{TTL: o.NoticeTTL}); sendErr != nil {
			return handled, sendErr
		}
	}
	return handled, err
}

func (h *handler) answer(ctx context.Context, m channel.IncomingMessage, slash *Slash, key, canned string) (channel.Handled, error) {
	o := h.o
	earlier, err := o.Channel.Follow(ctx, key)
	if err != nil {
		return channel.Handled{}, err
	}
	if earlier != nil {
		if slash != nil {
			return channel.Handled{}, nil
		}
		ids, err := h.rest(ctx, key, earlier.ID)
		// How an answer sent in an earlier attempt was written is no longer known, so it counts
		// as drawn from other people's text.
		return h.partly(m, ids, err, true)
	}
	if slash == nil {
		cannedEarlier, err := o.Channel.Follow(ctx, canned)
		if err != nil {
			return channel.Handled{}, err
		}
		if cannedEarlier != nil {
			return channel.Handled{}, nil
		}
	}
	if o.Now().Sub(m.SentAt) > o.MaxAge {
		return channel.Handled{}, &channel.SendFailedError{RequestID: key, Code: "expired"}
	}

	produced, err := h.produce(ctx, m, slash)
	if err != nil {
		return channel.Handled{}, err
	}
	// The answer is worth sending until the command itself would count as too old.
	ttl := max(o.MinReplyTTL, o.MaxAge-o.Now().Sub(m.SentAt))
	sendKey := key
	if slash == nil && !produced.Remember {
		sendKey = canned
	}
	// An answer asking DJ to confirm an action must be sent as written, so the action marked as
	// asked is the one he sees; a different answer queued earlier under the same key fails instead.
	opts := channel.SendOptions{TTL: ttl, TextMayChange: produced.ActionID == ""}
	if slash == nil && produced.Remember && produced.ActionID == "" && len(produced.Parts) > 1 {
		fromOthers := produced.FromOthers
		sent, err := o.Channel.SendAll(ctx, parts(sendKey, m.ID, produced.Parts), opts)
		ids := make([]string, len(sent))
		for i, s := range sent {
			ids[i] = s.ID
		}
		return h.partly(m, ids, err, fromOthers)
	}
	sent, err := o.Channel.Send(ctx, channel.OutgoingMessage{IdempotencyKey: sendKey, ReplyTo: m.ID, Text: produced.Text}, opts)
	if err != nil {
		return channel.Handled{}, err
	}
	if produced.ActionID != "" && o.Shown != nil {
		if err := o.Shown(ctx, produced.ActionID, sent); err != nil {
			return channel.Handled{}, err
		}
	}
	if slash == nil && produced.Remember {
		return channel.Handled{AnswerIDs: []string{sent.ID}, FromOthers: produced.FromOthers}, nil
	}
	return channel.Handled{}, nil
}

// parts are the messages of an answer sent as a few: the first quotes DJ's message under key, as
// a one-message answer does, and the rest follow under keys of their own.
func parts(key, replyTo string, texts []string) []channel.OutgoingMessage {
	out := make([]channel.OutgoingMessage, len(texts))
	for i, t := range texts {
		out[i] = channel.OutgoingMessage{IdempotencyKey: partKey(key, i), Text: t}
	}
	out[0].ReplyTo = replyTo
	return out
}

func partKey(key string, i int) string {
	if i == 0 {
		return key
	}
	return key + ":" + strconv.Itoa(i+1)
}

// rest follows the messages after first that an answer was sent as, which were queued with it,
// and returns the ones sent in order, with the first that the gateway gave up on.
func (h *handler) rest(ctx context.Context, key, first string) ([]string, error) {
	ids := []string{first}
	var failed error
	for i := 1; ; i++ {
		next, err := h.o.Channel.Follow(ctx, partKey(key, i))
		var notSent *channel.SendFailedError
		switch {
		case errors.As(err, &notSent):
			failed = cmp.Or(failed, err)
		case err != nil:
			return ids, err
		case next == nil:
			return ids, failed
		default:
			ids = append(ids, next.ID)
		}
	}
}

// partly settles an answer sent as a few messages: once any of them reached DJ he has the answer,
// so it is remembered as the messages he got and he is never told nothing was done; only when the
// gateway gave up on all of them does the failure stand.
func (h *handler) partly(m channel.IncomingMessage, ids []string, err error, fromOthers bool) (channel.Handled, error) {
	var notSent *channel.SendFailedError
	if err != nil && (len(ids) == 0 || !errors.As(err, &notSent)) {
		return channel.Handled{}, err
	}
	if err != nil {
		h.o.Logger.Warn("part of an answer was not sent", "command", m.ID, "sent", len(ids), "error_code", notSent.Code)
	}
	return channel.Handled{AnswerIDs: ids, FromOthers: fromOthers}, nil
}

// produce works out the answer. When that fails for a reason of its own, DJ is told once and the
// command fails; when core is stopping or the database is away, nothing is said and it runs again.
func (h *handler) produce(ctx context.Context, m channel.IncomingMessage, slash *Slash) (ChatAnswer, error) {
	o := h.o
	var answer ChatAnswer
	var err error
	decided := false
	if slash == nil && o.Private != nil {
		answer.Text, decided, err = o.Private(ctx, m)
	}
	if slash == nil && o.Decide != nil && !decided && err == nil {
		answer.Text, decided, err = o.Decide(ctx, m)
		// What an action answers with can hold words other people chose (a file's name, a
		// contact's, a mail's subject), so it is remembered as a record, never as Kaya's own say.
		answer.Remember, answer.FromOthers = decided, decided
	}
	switch {
	case err != nil || decided:
	case slash != nil:
		answer.Text, err = answerSlash(ctx, slash, m, o)
	default:
		answer, err = o.Chat(ctx, m)
	}
	if err == nil {
		return answer, nil
	}
	if ctx.Err() != nil || o.DatabaseAway(err) {
		return ChatAnswer{}, err
	}
	if _, sendErr := o.Channel.Send(ctx, channel.OutgoingMessage{
		IdempotencyKey: "command:" + m.ID + ":failed",
		ReplyTo:        m.ID,
		Text:           failureNotice(err),
	}, channel.SendOptions{TTL: o.NoticeTTL}); sendErr != nil {
		return ChatAnswer{}, sendErr
	}
	return ChatAnswer{}, err
}
