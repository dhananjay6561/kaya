// Package files finds the files DJ sent to his own chat with Kaya and reads them from the media
// folder the gateway keeps.
package files

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/kit/store"
)

// Errors of finding and reading a file.
var (
	// ErrNone is no file sent lately.
	ErrNone = errors.New("no file was sent lately")
	// ErrGone is a file that is no longer there to take: deleted, expired on WhatsApp, or never
	// one DJ sent to his own chat.
	ErrGone = errors.New("the file is no longer there")
	// ErrLate is a file the gateway did not bring in while Open waited.
	ErrLate = errors.New("the file did not come in time")
)

// File is a file DJ sent to his own chat.
type File struct {
	MessageID int64
	// Kind is document, image, video or audio.
	Kind string
	// Name is the name the file came with; "" for a photo or a video, which have none.
	Name   string
	MIME   string
	Size   int64
	SentAt time.Time
	// Forwarded says he passed the file on from someone else instead of sending his own.
	Forwarded bool
}

// Sent reads the files DJ sent to his own chat.
type Sent struct {
	DB *store.DB
	// MediaDir is where the gateway keeps downloaded files.
	MediaDir string
	// Wait is how long Open waits for the gateway to bring a file in; zero means 45 seconds.
	Wait time.Duration
	// Poll is how often Open looks; zero means a second.
	Poll time.Duration
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// OpenStored opens the file the gateway stored under its SHA-256, inside dir and nowhere else, and
// says how big it is. It is ErrGone for a hash that is not one, or a file that is not there or not
// a plain file.
func OpenStored(dir, sha string) (*os.File, int64, error) {
	if !sha256Hex.MatchString(sha) {
		return nil, 0, ErrGone
	}
	f, err := openIn(dir, filepath.Join(sha[:2], sha))
	if err != nil {
		return nil, 0, ErrGone
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, ErrGone
	}
	return f, info.Size(), nil
}

// openIn opens a file by its path under dir and nowhere outside it.
func openIn(dir, name string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(name)
}

// own picks the file messages DJ himself sent to his own chat, never one Kaya sent there.
const own = `
	FROM messages m
	JOIN chats c ON c.id = m.chat_id
	JOIN contacts me ON me.id = m.sender_id
	JOIN connection_state linked ON linked.own_jid IN (me.pn, me.lid)
	JOIN media md ON md.message_id = m.id
	WHERE m.from_me AND m.kind IN ('document', 'image', 'video', 'audio') AND m.source = 'live' AND m.deleted_at IS NULL
	  AND c.kind = 'direct' AND c.contact_id = m.sender_id
	  AND NOT EXISTS (SELECT 1 FROM send_requests sent WHERE sent.wa_id = m.wa_id)`

// Latest returns the newest file DJ sent to his own chat within the time given, or ErrNone.
func (s *Sent) Latest(ctx context.Context, within time.Duration) (File, error) {
	var f File
	err := s.DB.QueryRow(ctx, `SELECT m.id, m.kind, coalesce(md.file_name, ''), coalesce(md.mime_type, ''), coalesce(md.size_bytes, 0), m.sent_at, m.forwarded`+own+`
		  AND md.state IN ('remote', 'stored') AND m.sent_at > now() - make_interval(secs => $1)
		  AND m.sent_at <= now() + interval '2 minutes'
		ORDER BY m.sent_at DESC, m.id DESC LIMIT 1`, within.Seconds()).Scan(&f.MessageID, &f.Kind, &f.Name, &f.MIME, &f.Size, &f.SentAt, &f.Forwarded)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, ErrNone
	}
	return f, err
}

// Open returns the bytes of a file DJ sent to his own chat and how many there are, asking the
// gateway to bring the file in and waiting for it when it is still with WhatsApp. It is ErrGone
// for any other message, and ErrLate when the file did not come.
func (s *Sent) Open(ctx context.Context, messageID int64) (io.ReadCloser, int64, error) {
	wait, poll := s.Wait, s.Poll
	if wait == 0 {
		wait = 45 * time.Second
	}
	if poll == 0 {
		poll = time.Second
	}
	deadline := time.Now().Add(wait)
	asked := false
	for {
		var state string
		var sha *string
		err := s.DB.QueryRow(ctx, `SELECT md.state, md.sha256`+own+` AND m.id = $1`, messageID).Scan(&state, &sha)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, 0, ErrGone
		case err != nil:
			return nil, 0, err
		case state == "expired" || state == "failed" && asked:
			return nil, 0, ErrGone
		case state == "stored" && sha != nil && sha256Hex.MatchString(*sha):
			// The path is built from the checked hash alone, never from a name a sender chose, and
			// opened inside the media folder, so a link planted there leads nowhere else.
			if f, size, err := OpenStored(s.MediaDir, *sha); err == nil {
				return f, size, nil
			}
		}
		if !asked {
			if _, err := s.DB.Exec(ctx, `INSERT INTO media_requests (message_id) VALUES ($1) ON CONFLICT DO NOTHING`, messageID); err != nil {
				return nil, 0, err
			}
			asked = true
		}
		if time.Now().After(deadline) {
			return nil, 0, ErrLate
		}
		select {
		case <-ctx.Done():
			return nil, 0, context.Cause(ctx)
		case <-time.After(poll):
		}
	}
}
