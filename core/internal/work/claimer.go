package work

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/channel"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/kit/logging"
	"github.com/dhananjay6561/kaya/kit/store"
)

// ClaimerOptions configure a Claimer. Zero durations take the defaults noted.
type ClaimerOptions struct {
	DB      *store.DB
	Channel Sender
	Pause   pause.Switch
	Logger  *slog.Logger
	Judge   ClaimJudge
	Zone    *time.Location
	Now     func() time.Time
	// Poll is how often the chats are looked at (1 min); RetryMax bounds the wait after a failure
	// (5 min).
	Poll     time.Duration
	RetryMax time.Duration
}

const (
	claimerLock = 5011615
	// hearAfter is how old the oldest message not yet judged must be, so a burst is judged as one.
	hearAfter = 2 * time.Minute
	// hearAgain is how long a chat is left alone after the judge gave no answer for it, doubled each
	// time, and hearDown how long that may go on before DJ is told. Up to freeFails failed calls in
	// a row do not count as calls, so a short outage does not spend the chat's day.
	hearAgain = 5 * time.Minute
	hearDown  = 15 * time.Minute
	freeFails = 6
	// hearStale is how old a message may be and still be judged; an older one is passed over, and DJ
	// is told it was not read.
	hearStale = 24 * time.Hour
	// unheardFor is how long a voice note may go without its words before it is judged without them.
	unheardFor = 15 * time.Minute
	// The judge is the heavy model, which also writes DJ's answers, so it is asked little, and a
	// chat's calls are spread out: a second one an hour after the first and a third four hours on,
	// so a chat that talks a lot, or someone who means to, cannot spend them in minutes.
	maxJudgeCalls      = 12
	maxJudgeCallsAChat = 3
	maxJudgedMessages  = 20
	maxJudgedTasks     = 5
	// unreadEvery is how often at most DJ is told that a chat's messages could not be read.
	unreadEvery = 6 * time.Hour
	// A task is spoken of once in flagEvery, and no chat or day brings more than these, so nobody
	// floods DJ through Kaya by saying things are done.
	flagEvery     = 24 * time.Hour
	maxFlagsAChat = 4
	maxFlagsADay  = 10
	claimQuote    = 120
	claimName     = 30
)

// hearGaps is how long a chat is left alone after each of a day's calls for it.
var hearGaps = []time.Duration{time.Hour, 4 * time.Hour}

// Claimer reads the chats open tasks belong to for word from other people that a task is done, and
// plans telling DJ. It never changes a task: only his own word does.
type Claimer struct {
	o    ClaimerOptions
	lock *store.Lock
	// tries is how often sending a notice failed, by its key: each try is a new send.
	tries map[string]int

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	running bool
}

// NewClaimer checks the options and returns a stopped claimer.
func NewClaimer(o ClaimerOptions) (*Claimer, error) {
	if o.DB == nil || o.Channel == nil || o.Pause == nil || o.Logger == nil || o.Judge == nil || o.Zone == nil {
		return nil, errors.New("hearing claims needs a database, a channel, the pause switch, a logger, a judge and a time zone")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Poll == 0 {
		o.Poll = time.Minute
	}
	if o.RetryMax == 0 {
		o.RetryMax = 5 * time.Minute
	}
	return &Claimer{o: o, lock: store.NewLock(o.DB, claimerLock), tries: map[string]int{}}, nil
}

// Start runs the claimer until Stop.
func (c *Claimer) Start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.done, c.running = cancel, make(chan struct{}), true
	go func() {
		defer close(c.done)
		c.run(ctx)
	}()
}

// Stop ends the loop and waits for it.
func (c *Claimer) Stop() {
	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		return
	}
	cancel, done := c.cancel, c.done
	c.running = false
	c.mu.Unlock()
	cancel()
	<-done
}

func (c *Claimer) run(ctx context.Context) {
	defer c.lock.Release()
	delay := c.o.Poll
	failing := false
	for ctx.Err() == nil {
		err := c.lock.Hold(ctx)
		if err == nil {
			err = c.Step(ctx)
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			if failing {
				c.o.Logger.Info("hearing what others say of tasks works again")
			}
			failing, delay = false, c.o.Poll
			sleep(ctx, c.o.Poll)
		case errors.Is(err, store.ErrLockBusy):
			sleep(ctx, c.o.Poll)
		default:
			if !failing {
				c.o.Logger.Warn("hearing what others say of tasks failed; trying again", logging.Err(err))
			}
			failing = true
			sleep(ctx, delay)
			delay = min(delay*2, c.o.RetryMax)
		}
	}
}

// Step looks at every chat an open task belongs to that has messages not yet judged.
func (c *Claimer) Step(ctx context.Context) error {
	st, err := c.o.Pause.State(ctx)
	if err != nil || st.Paused {
		return err
	}
	now := c.o.Now()
	// What is owed for a chat is about the tasks it had: with none left open it is owed no longer.
	if _, err := c.o.DB.Exec(ctx, `UPDATE work_heard h SET owed = 0 WHERE owed > 0 AND NOT EXISTS (SELECT 1 FROM work_links l JOIN work_items i ON i.id = l.item_id
		WHERE l.kind = 'chat' AND l.ref = h.chat_id::text AND i.state = 'open')`); err != nil {
		return err
	}
	var chats []int64
	err = c.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		// "id + 0" keeps the planner on the index by chat and time: by id it would walk the whole table
		// for a chat with nothing new.
		rows, err := tx.Query(ctx, `SELECT DISTINCT l.ref::bigint FROM work_links l JOIN work_items i ON i.id = l.item_id
			WHERE l.kind = 'chat' AND l.ref ~ '^[0-9]{1,18}$' AND i.state = 'open' AND (
				EXISTS (SELECT 1 FROM work_heard h WHERE h.chat_id = l.ref::bigint AND h.owed > 0)
				OR EXISTS (SELECT 1 FROM messages m
					WHERE m.chat_id = l.ref::bigint AND NOT m.from_me AND m.deleted_at IS NULL AND m.sent_at > `+heardSince+`
					  AND NOT EXISTS (SELECT 1 FROM work_items s WHERE s.source_message_id = m.id)
					  AND m.id + 0 > coalesce((SELECT judged_to FROM work_heard h WHERE h.chat_id = l.ref::bigint), 0)))
			ORDER BY 1`)
		if err != nil {
			return err
		}
		chats, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	if err != nil {
		return err
	}
	for _, chat := range chats {
		if err := c.hear(ctx, chat, now); err != nil {
			return err
		}
	}
	return nil
}

// heardSince is from when a task's chat is read for word of it: from the message it was taken
// from, which is some minutes older than the task, or from when DJ made it.
const heardSince = `coalesce((SELECT o.sent_at FROM messages o WHERE o.id = i.source_message_id), i.created_at)`

type heardTask struct {
	id    int64
	goal  string
	since time.Time
}

type heardMessage struct {
	id         int64
	at         time.Time
	who, words string
	unheard    bool
}

// hear judges the oldest messages of one chat not yet judged and stores what they claim.
func (c *Claimer) hear(ctx context.Context, chat int64, now time.Time) error {
	day := now.In(c.o.Zone).Format(time.DateOnly)
	var (
		tasks    []heardTask
		messages []heardMessage
		place    string
		retryAt  *time.Time
		failing  *time.Time
	)
	err := c.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO work_heard (chat_id) VALUES ($1) ON CONFLICT DO NOTHING", chat); err != nil {
			return err
		}
		var judgedTo int64
		if err := tx.QueryRow(ctx, "SELECT judged_to, retry_at, failing_since FROM work_heard WHERE chat_id = $1", chat).Scan(&judgedTo, &retryAt, &failing); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(`+search.ChatTitleSQL+`, '') FROM chats ch LEFT JOIN contacts cc ON cc.id = ch.contact_id WHERE ch.id = $1`, chat).Scan(&place); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT i.id, i.goal, `+heardSince+` FROM work_items i JOIN work_links l ON l.item_id = i.id
			WHERE l.kind = 'chat' AND l.ref = $1::bigint::text AND i.state = 'open' ORDER BY i.due_at NULLS LAST, i.id LIMIT $2`, chat, maxJudgedTasks)
		if err != nil {
			return err
		}
		if tasks, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (heardTask, error) {
			var t heardTask
			err := row.Scan(&t.id, &t.goal, &t.since)
			return t, err
		}); err != nil || len(tasks) == 0 {
			return err
		}
		oldest := tasks[0].since
		for _, t := range tasks {
			if t.since.Before(oldest) {
				oldest = t.since
			}
		}
		rows, err = tx.Query(ctx, `SELECT m.id, m.sent_at, coalesce(nullif(sc.saved_name, ''), nullif(sc.first_name, ''), '~' || nullif(sc.push_name, ''), ''),
				coalesce(nullif(m.body, ''), t.text, ''), m.kind = 'voice' AND t.message_id IS NULL AND m.created_at > $4
			FROM messages m LEFT JOIN contacts sc ON sc.id = m.sender_id LEFT JOIN transcripts t ON t.message_id = m.id
			WHERE m.chat_id = $1 AND NOT m.from_me AND m.deleted_at IS NULL AND m.id + 0 > $2 AND m.sent_at > $3
			  AND NOT EXISTS (SELECT 1 FROM work_items s WHERE s.source_message_id = m.id) ORDER BY m.id LIMIT 500`,
			chat, judgedTo, oldest, now.Add(-unheardFor))
		if err != nil {
			return err
		}
		messages, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (heardMessage, error) {
			var m heardMessage
			err := row.Scan(&m.id, &m.at, &m.who, &m.words, &m.unheard)
			return m, err
		})
		return err
	})
	if err != nil || len(tasks) == 0 {
		return err
	}
	// What waited a day is passed over, and that is owed to DJ in the same write, so a notice that
	// cannot go out now is not lost.
	stale := 0
	for stale < len(messages) && now.Sub(messages[stale].at) >= hearStale {
		stale++
	}
	if stale > 0 {
		if _, err := c.o.DB.Exec(ctx, "UPDATE work_heard SET judged_to = $2, owed = owed + $3 WHERE chat_id = $1", chat, messages[stale-1].id, stale); err != nil {
			return err
		}
		c.o.Logger.Warn("messages in a chat of an open task were never read for news of it", "chat", chat, "messages", stale)
		messages = messages[stale:]
	}
	// A voice note still being written down, and what came after it, waits for its words.
	waiting := len(messages)
	for i, m := range messages {
		if m.unheard {
			messages = messages[:i]
			break
		}
	}
	switch {
	case len(messages) == 0 || now.Sub(messages[0].at) < hearAfter:
		return c.unread(ctx, chat, place, 0, now)
	case retryAt != nil && now.Before(*retryAt):
		// Left alone for now: after a call, or because the judge gave no answer.
		if failing != nil && now.Sub(*failing) >= hearDown {
			return c.unread(ctx, chat, place, waiting, now)
		}
		return c.unread(ctx, chat, place, 0, now)
	}
	batch := messages[:min(len(messages), maxJudgedMessages)]
	var asked int
	err = c.o.DB.QueryRow(ctx, `UPDATE work_heard SET asked = CASE WHEN asked_on = $2::date THEN asked ELSE 0 END + 1, asked_on = $2::date
		WHERE chat_id = $1 AND CASE WHEN asked_on = $2::date THEN asked ELSE 0 END < $3
		  AND (SELECT coalesce(sum(asked), 0) FROM work_heard WHERE asked_on = $2::date) < $4 RETURNING asked`, chat, day, maxJudgeCallsAChat, maxJudgeCalls).Scan(&asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return c.unread(ctx, chat, place, waiting, now)
	}
	if err != nil {
		return err
	}
	goals, lines := make([]string, len(tasks)), make([]string, len(batch))
	for i, t := range tasks {
		goals[i] = t.goal
	}
	for i, m := range batch {
		said := "(no words)"
		if words := Theirs(m.words, 200); words != "" {
			said = "“" + words + "”"
		}
		lines[i] = orSomeone(Named(m.who, claimName)) + ": " + said
	}
	said, err := c.o.Judge(ctx, goals, lines)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		c.o.Logger.Warn("the judge could not say what a chat says of its tasks; asking again later", "chat", chat, logging.Err(err))
		var since time.Time
		if err := c.o.DB.QueryRow(ctx, `UPDATE work_heard SET failing_since = coalesce(failing_since, $2), fails = fails + 1,
				asked = asked - CASE WHEN fails < $4 THEN 1 ELSE 0 END, retry_at = $2::timestamptz + make_interval(secs => $3 * power(2, least(fails, 4)))
			WHERE chat_id = $1 RETURNING failing_since`, chat, now, hearAgain.Seconds(), freeFails).Scan(&since); err != nil {
			return err
		}
		if now.Sub(since) >= hearDown {
			return c.unread(ctx, chat, place, waiting, now)
		}
		return nil
	}
	var next *time.Time
	if asked <= len(hearGaps) {
		at := now.Add(hearGaps[asked-1])
		next = &at
	}
	return c.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		for i, s := range said {
			if s.Task == 0 || s.Done == SaidNot {
				continue
			}
			t, m := tasks[s.Task-1], batch[i]
			if !m.at.After(t.since) {
				continue
			}
			if err := claim(ctx, tx, t.id, chat, m, s.Done, place, now); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE work_heard SET judged_to = $2, failing_since = NULL, fails = 0, retry_at = $3 WHERE chat_id = $1", chat, batch[len(batch)-1].id, next)
		return err
	})
}

// claim stores that a message says a task is done, while the task is still open, and plans telling
// DJ unless he was told of that task in the last day, is still to be, or the chat or the day has
// had its share.
func claim(ctx context.Context, tx pgx.Tx, item, chat int64, m heardMessage, said, place string, now time.Time) error {
	var state string
	if err := tx.QueryRow(ctx, "SELECT state FROM work_items WHERE id = $1 FOR UPDATE", item).Scan(&state); err != nil || state != Open {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO work_claims (item_id, message_id, chat_id, said, who, place, quote, said_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (item_id, message_id) DO NOTHING RETURNING id`,
		item, m.id, chat, said, Named(m.who, claimName), Named(place, claimName), Theirs(m.words, claimQuote), m.at, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// A line that waits for this task stands for it whatever its age. Toward the chat's and the day's
	// share count the lines sent in the last day and those that can go out now: one held back while
	// alerts are off must not use up the share of tasks that may be spoken of.
	var told bool
	var inChat, inAll int
	if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(w.item_id = $1), false),
			count(*) FILTER (WHERE c.chat_id = $2 AND (w.sent_at IS NOT NULL OR `+spoken+`)), count(*) FILTER (WHERE w.sent_at IS NOT NULL OR `+spoken+`)
		FROM work_messages w JOIN work_claims c ON c.id = w.claim_id JOIN work_items i ON i.id = w.item_id
		WHERE w.kind = 'claimed' AND (w.sent_at IS NULL AND w.skipped IS NULL AND i.state = 'open' OR w.sent_at > $3::timestamptz - make_interval(secs => $4))`,
		item, chat, now, flagEvery.Seconds()).Scan(&told, &inChat, &inAll); err != nil {
		return err
	}
	if told || inChat >= maxFlagsAChat || inAll >= maxFlagsADay {
		return nil
	}
	_, err = tx.Exec(ctx, "INSERT INTO work_messages (item_id, kind, send_at, claim_id) VALUES ($1, 'claimed', $2, $3)", item, now, id)
	return err
}

// unread tells DJ that a chat's messages were not read for news of his tasks: those passed over
// since he was last told, and waiting more that cannot be read now. It is told at most once in
// unreadEvery, and what is owed stays owed until it has gone out.
func (c *Claimer) unread(ctx context.Context, chat int64, place string, waiting int, now time.Time) error {
	var owed int
	var told *time.Time
	if err := c.o.DB.QueryRow(ctx, "SELECT owed, told_at FROM work_heard WHERE chat_id = $1", chat).Scan(&owed, &told); err != nil {
		return err
	}
	count := owed + waiting
	if count == 0 || told != nil && now.Sub(*told) < unreadEvery {
		return nil
	}
	in := "a chat"
	if name := Named(place, claimName); name != "" {
		in = name
	}
	words := fmt.Sprintf("*I couldn't check %d messages in %s for news of your tasks.* Have a look yourself.", count, in)
	if count == 1 {
		words = fmt.Sprintf("*I couldn't check a message in %s for news of your tasks.* Have a look yourself.", in)
	}
	key := fmt.Sprintf("claims:unread:%d:%d", chat, now.Unix()/int64(unreadEvery.Seconds()))
	_, err := c.o.Channel.Send(ctx, channel.OutgoingMessage{IdempotencyKey: fmt.Sprintf("%s:%d", key, c.tries[key]), Text: words}, channel.SendOptions{TTL: sendTTL, TextMayChange: true})
	var failed *channel.SendFailedError
	switch {
	case errors.As(err, &failed):
		c.tries[key]++
		c.o.Logger.Warn("a notice that a chat was not read for news of tasks was not sent; trying again", "error_code", failed.Code)
		return nil
	case err != nil:
		return err
	}
	delete(c.tries, key)
	_, err = c.o.DB.Exec(ctx, "UPDATE work_heard SET owed = owed - $2, told_at = $3 WHERE chat_id = $1", chat, owed, now)
	return err
}

func orSomeone(who string) string {
	if who == "" {
		return "Someone"
	}
	return who
}
