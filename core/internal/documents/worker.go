package documents

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/files"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/kit/logging"
	"github.com/dhananjay6561/kaya/kit/store"
)

// WorkerOptions configure a Worker. Zero values take the defaults noted.
type WorkerOptions struct {
	Store  *Store
	Reader Reader
	Pause  pause.Switch
	Logger *slog.Logger
	// MediaDir is where the gateway keeps downloaded files, by their sha256.
	MediaDir string
	// PerHour is the most files an hour asked of the gateway; 0 asks for none, and only files
	// already downloaded are read.
	PerHour int
	// HistoryDays is how far back documents in the chats are read; 0 reads only those stored since
	// reading began, as photos always are.
	HistoryDays int
	// MaxBytes is the largest file read (25 MB).
	MaxBytes int64
	// Poll is how often new files are looked for (15 s); RetryMax bounds the wait after a failure
	// (10 minutes).
	Poll     time.Duration
	RetryMax time.Duration
	Now      func() time.Time
}

const (
	workerLock = 5011612
	maxTries   = 3
)

// Worker reads the files in the chats: documents of any chat back HistoryDays, and photos in
// direct chats from when reading began. It asks the gateway for a file only when no file of a
// chat is waiting in the gateway's download queue, and no more than PerHour an hour, newest
// first: that queue is first in, first out, and a voice note DJ is waiting on must never stand
// behind old files. It also embeds the pieces of every document read, chat or mail, and lets go
// of the documents of deleted messages.
type Worker struct {
	o    WorkerOptions
	lock *store.Lock

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	running bool

	// asked are the times files were asked for in the last hour, and tries counts the reads of a
	// file that failed in a way that may not last. Both live only as long as the worker.
	asked []time.Time
	tries map[int64]int
}

// NewWorker checks the options and returns a stopped worker.
func NewWorker(o WorkerOptions) (*Worker, error) {
	if o.Store == nil || o.Reader == nil || o.Pause == nil || o.Logger == nil || o.MediaDir == "" {
		return nil, errors.New("documents needs a store, a reader, the pause switch, a logger and the media folder")
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = 25 << 20
	}
	if o.Poll == 0 {
		o.Poll = 15 * time.Second
	}
	if o.RetryMax == 0 {
		o.RetryMax = 10 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Worker{o: o, lock: store.NewLock(o.Store.DB, workerLock), tries: map[int64]int{}}, nil
}

// Start runs the worker until Stop.
func (w *Worker) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	w.cancel, w.done, w.running = cancel, done, true
	go func() {
		defer close(done)
		w.run(ctx)
	}()
}

// Stop ends the worker and waits for it.
func (w *Worker) Stop() {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.running = false
	w.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (w *Worker) run(ctx context.Context) {
	defer w.lock.Release()
	delay := w.o.Poll
	failing := false
	for ctx.Err() == nil {
		err := w.lock.Hold(ctx)
		if err == nil {
			err = w.Step(ctx)
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			if failing {
				w.o.Logger.Info("reading documents works again")
			}
			failing, delay = false, w.o.Poll
			sleep(ctx, w.o.Poll)
		case errors.Is(err, store.ErrLockBusy):
			sleep(ctx, 30*time.Second)
		default:
			if !failing {
				w.o.Logger.Warn("reading documents failed; trying again", logging.Err(err))
			}
			failing = true
			sleep(ctx, delay)
			delay = min(delay*2, w.o.RetryMax)
		}
	}
}

// Step lets go of the documents of deleted messages, reads the next files from the chats, then
// embeds what was read and is not yet, so an embedding service that fails holds up only
// embedding.
func (w *Worker) Step(ctx context.Context) error {
	st, err := w.o.Pause.State(ctx)
	if err != nil || st.Paused {
		return err
	}
	if err := w.o.Store.forgetDeleted(ctx); err != nil {
		return err
	}
	if err := w.files(ctx); err != nil {
		return err
	}
	ids, err := w.o.Store.unembedded(ctx, 10)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := w.o.Store.Embed(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

type file struct {
	id    int64
	state string
	sha   *string
	size  *int64
	name  string
}

// filesSQL are the files to read, the stored ones first and then the newest: documents of a kind
// the extract service reads, back $1 days or stored since reading began, and photos in direct
// chats stored since reading began.
const filesSQL = `
SELECT m.id, md.state, md.sha256, md.size_bytes, coalesce(md.file_name, '')
FROM messages m
JOIN media md ON md.message_id = m.id
JOIN chats ch ON ch.id = m.chat_id
WHERE m.deleted_at IS NULL AND m.kind IN ('document', 'image')
  AND NOT EXISTS (SELECT 1 FROM documents d WHERE d.message_id = m.id)
  AND (m.kind = 'document' AND (m.sent_at > now() - make_interval(days => $1) OR m.id > (SELECT started_after FROM document_reading))
         AND (lower(coalesce(md.mime_type, '')) IN ('application/pdf', 'text/plain',
                'application/vnd.openxmlformats-officedocument.wordprocessingml.document')
              OR lower(coalesce(md.mime_type, '')) LIKE 'image/%'
              OR lower(coalesce(md.file_name, '')) ~ '\.(pdf|docx|txt|jpe?g|png|webp)$')
       OR m.kind = 'image' AND ch.kind = 'direct' AND m.id > (SELECT started_after FROM document_reading))
ORDER BY md.state = 'stored' DESC, m.sent_at DESC, m.id DESC
LIMIT 20`

func (w *Worker) files(ctx context.Context) error {
	var found []file
	err := w.o.Store.DB.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, filesSQL, w.o.HistoryDays)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (file, error) {
			var f file
			err := row.Scan(&f.id, &f.state, &f.sha, &f.size, &f.name)
			return f, err
		})
		return err
	})
	if err != nil {
		return err
	}
	asked := false
	for _, f := range found {
		if f.state == "remote" && (f.size == nil || *f.size <= w.o.MaxBytes) {
			// Only the newest file still with WhatsApp is asked for in a step.
			if !asked {
				asked = true
				if err := w.ask(ctx, f); err != nil {
					return err
				}
			}
			continue
		}
		done, err := w.handle(ctx, f)
		if err != nil || !done {
			return err
		}
	}
	return nil
}

// handle reads one file that needs nothing from the gateway. done is false when the extract
// service is busy or away, and the rest must wait for it.
func (w *Worker) handle(ctx context.Context, f file) (bool, error) {
	src := Source{MessageID: f.id, Name: f.name}
	switch {
	case f.size != nil && *f.size > w.o.MaxBytes:
		return true, w.failed(ctx, src, codeTooLarge)
	case f.state != "stored":
		return true, w.failed(ctx, src, "file_"+f.state)
	case f.sha == nil:
		return true, w.failed(ctx, src, "no_file")
	}
	file, size, err := files.OpenStored(w.o.MediaDir, *f.sha)
	if err != nil {
		return true, w.failed(ctx, src, "no_file")
	}
	defer func() { _ = file.Close() }()
	if size > w.o.MaxBytes {
		return true, w.failed(ctx, src, codeTooLarge)
	}
	started := time.Now()
	t, err := w.o.Reader.Read(ctx, file, size)
	var failed *Error
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.As(err, &failed) && failed.Code == Unavailable:
		// A reader that is down is down for every file alike: wait for it, counting nothing
		// against this one, and say so. One that is up and still failed failed on this file.
		if checker, ok := w.o.Reader.(interface{ Healthy(context.Context) bool }); ok && !checker.Healthy(ctx) {
			return false, errReaderAway
		}
		return w.again(ctx, src, failed.Code, nil)
	case errors.As(err, &failed) && failed.Retry && failed.Code != codeTimeout:
		// Busy reading another file: wait for it, counting nothing against this one.
		return false, nil
	case errors.As(err, &failed) && failed.Retry:
		return w.again(ctx, src, failed.Code, nil)
	case errors.As(err, &failed):
		return true, w.failed(ctx, src, failed.Code)
	default:
		return w.again(ctx, src, "unreadable", err)
	}
	if _, err := w.o.Store.Save(ctx, src, t, ""); err != nil {
		return w.again(ctx, src, "unsaved", err)
	}
	delete(w.tries, f.id)
	w.o.Logger.Info("a document was read", "message", f.id, "kind", t.Kind, "method", t.Method, "pages", t.Pages,
		"chars", len([]rune(t.Text)), "ms", time.Since(started).Milliseconds())
	return true, nil
}

// again counts a failed read of a file. After maxTries it gives the file up with code, so one
// file can never hold up the rest; before that the rest wait, and err is passed on.
func (w *Worker) again(ctx context.Context, src Source, code string, err error) (bool, error) {
	if w.tries[src.MessageID]++; w.tries[src.MessageID] >= maxTries {
		return true, w.failed(ctx, src, code)
	}
	return false, err
}

const (
	codeTooLarge = "too_large"
	codeTimeout  = "timeout"
)

var errReaderAway = errors.New("the extract service is away")

// ask asks the gateway for a file that is still with WhatsApp, unless a file of a chat is still in
// the gateway's queue or the hour's files are used up. Looking at the queue itself, not at what
// this worker remembers asking, keeps it to one file waiting there across restarts too.
func (w *Worker) ask(ctx context.Context, f file) error {
	var queued bool
	if err := w.o.Store.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM media_requests r JOIN messages m ON m.id = r.message_id
		WHERE m.kind IN ('document', 'image'))`).Scan(&queued); err != nil || queued {
		return err
	}
	now := w.o.Now()
	kept := w.asked[:0]
	for _, at := range w.asked {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	w.asked = kept
	if len(w.asked) >= w.o.PerHour {
		return nil
	}
	if _, err := w.o.Store.DB.Exec(ctx, `INSERT INTO media_requests (message_id) VALUES ($1) ON CONFLICT DO NOTHING`, f.id); err != nil {
		return err
	}
	w.asked = append(w.asked, now)
	return nil
}

func (w *Worker) failed(ctx context.Context, src Source, code string) error {
	delete(w.tries, src.MessageID)
	w.o.Logger.Info("a document could not be read", "message", src.MessageID, "error_code", code)
	_, err := w.o.Store.Save(ctx, src, Text{}, code)
	return err
}
