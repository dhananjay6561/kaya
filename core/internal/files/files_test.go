package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var bg = context.Background()

const ownPN = "919999999999@s.whatsapp.net"

type rig struct {
	t                                *testing.T
	core, admin                      *store.DB
	me, friend, selfChat, friendChat int64
	seq                              int
	sent                             *Sent
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	r := &rig{t: t, core: core, admin: admin}
	r.me = r.one("SELECT contact_id_for('100000000000001@lid', $1)", ownPN)
	r.friend = r.one("SELECT contact_id_for(NULL, '918888888888@s.whatsapp.net')")
	r.selfChat = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", r.me)
	r.friendChat = r.one("INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", r.friend)
	r.exec("INSERT INTO connection_state (state, own_jid, occurred_at) VALUES ('connected', $1, now())", ownPN)
	r.sent = &Sent{DB: core, MediaDir: t.TempDir(), Wait: 2 * time.Second, Poll: 20 * time.Millisecond}
	return r
}

func (r *rig) one(sql string, args ...any) int64 {
	r.t.Helper()
	var id int64
	if err := r.admin.QueryRow(bg, sql, args...).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.admin.Exec(bg, sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

// file stores a file message and what is known of its file, and returns the message's id.
func (r *rig) file(chat, sender int64, fromMe bool, kind, name, state string, age time.Duration) int64 {
	r.t.Helper()
	r.seq++
	id := r.one(`INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
		VALUES ($1, $2, $3, $4, now() - make_interval(secs => $5), $6, 'live') RETURNING id`,
		chat, fmt.Sprintf("3EB0FILE%04d", r.seq), sender, fromMe, age.Seconds(), kind)
	var fileName *string
	if name != "" {
		fileName = &name
	}
	r.exec(`INSERT INTO media (message_id, mime_type, size_bytes, file_name, state, sha256, stored_at)
		VALUES ($1, 'application/pdf', 9, $2, $3, CASE WHEN $3 = 'stored' THEN repeat('cd', 32) END, CASE WHEN $3 = 'stored' THEN now() END)`, id, fileName, state)
	return id
}

func TestLatestIsTheNewestFileHeHimselfSentToHisOwnChat(t *testing.T) {
	r := newRig(t)
	if _, err := r.sent.Latest(bg, 30*time.Minute); !errors.Is(err, ErrNone) {
		t.Fatalf("with no file: %v", err)
	}
	r.file(r.friendChat, r.friend, false, "document", "from a friend.pdf", "remote", time.Minute)
	r.file(r.friendChat, r.me, true, "document", "sent to a friend.pdf", "remote", time.Minute)
	r.file(r.selfChat, r.me, true, "document", "old.pdf", "remote", 2*time.Hour)
	r.file(r.selfChat, r.me, true, "document", "expired.pdf", "expired", time.Minute)
	gone := r.file(r.selfChat, r.me, true, "document", "deleted.pdf", "remote", time.Minute)
	r.exec("UPDATE messages SET deleted_at = now() WHERE id = $1", gone)
	kayas := r.file(r.selfChat, r.me, true, "document", "one kaya sent.pdf", "remote", time.Minute)
	r.exec(`WITH q AS (SELECT gen_random_uuid() AS id, date_trunc('second', now() + interval '1 hour') AS at)
		INSERT INTO send_requests (id, payload, expires_at, state, wa_id, finished_at)
		SELECT q.id, jsonb_build_object('id', q.id::text, 'expires_at', to_char(q.at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')),
		       q.at, 'sent', m.wa_id, now() FROM q, messages m WHERE m.id = $1`, kayas)
	if _, err := r.sent.Latest(bg, 30*time.Minute); !errors.Is(err, ErrNone) {
		t.Fatalf("none of those is a file he sent to his own chat lately: %v", err)
	}
	r.file(r.selfChat, r.me, true, "document", "admit card.pdf", "remote", 10*time.Minute)
	photo := r.file(r.selfChat, r.me, true, "image", "", "stored", time.Minute)
	got, err := r.sent.Latest(bg, 30*time.Minute)
	if err != nil || got.MessageID != photo || got.Kind != "image" || got.Name != "" || got.MIME != "application/pdf" || got.Size != 9 || got.SentAt.IsZero() || got.Forwarded {
		t.Fatalf("got %+v, %v", got, err)
	}
	r.file(r.selfChat, r.me, true, "document", "from a clock that runs ahead.pdf", "remote", -40*time.Minute)
	if got, err := r.sent.Latest(bg, 30*time.Minute); err != nil || got.MessageID != photo {
		t.Fatalf("a file stamped in the future must not stand in front of the newest one: %+v, %v", got, err)
	}
	passed := r.file(r.selfChat, r.me, true, "document", "passed on.pdf", "remote", time.Second)
	r.exec("UPDATE messages SET forwarded = true WHERE id = $1", passed)
	if got, err := r.sent.Latest(bg, 30*time.Minute); err != nil || got.MessageID != passed || !got.Forwarded {
		t.Fatalf("a file he passed on is his to upload, and is marked: %+v, %v", got, err)
	}
}

func TestOpenAsksForTheFileWaitsAndReadsItByItsHashOnly(t *testing.T) {
	r := newRig(t)
	id := r.file(r.selfChat, r.me, true, "document", "../../etc/passwd", "remote", time.Minute)
	sha := strings.Repeat("ab", 32)
	go func() {
		time.Sleep(150 * time.Millisecond)
		dir := filepath.Join(r.sent.MediaDir, sha[:2])
		_ = os.MkdirAll(dir, 0o750)
		_ = os.WriteFile(filepath.Join(dir, sha), []byte("%PDF-1.7\n"), 0o600)
		_, _ = r.admin.Exec(bg, "UPDATE media SET state = 'stored', sha256 = $2, stored_at = now() WHERE message_id = $1", id, sha)
	}()
	f, size, err := r.sent.Open(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(f)
	_ = f.Close()
	if string(raw) != "%PDF-1.7\n" || size != 9 {
		t.Fatalf("read %q, %d bytes", raw, size)
	}
	if n := r.one("SELECT count(*) FROM media_requests WHERE message_id = $1", id); n != 1 {
		t.Fatalf("%d requests for the file", n)
	}

	r.sent.Wait = 100 * time.Millisecond
	never := r.file(r.selfChat, r.me, true, "document", "never.pdf", "remote", time.Minute)
	if _, _, err := r.sent.Open(bg, never); !errors.Is(err, ErrLate) {
		t.Fatalf("a file that never comes: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(outside, []byte("PRIVATE"), 0o600)
	linkSha := strings.Repeat("ef", 32)
	_ = os.MkdirAll(filepath.Join(r.sent.MediaDir, linkSha[:2]), 0o750)
	if err := os.Symlink(outside, filepath.Join(r.sent.MediaDir, linkSha[:2], linkSha)); err != nil {
		t.Fatal(err)
	}
	planted := r.file(r.selfChat, r.me, true, "document", "planted.pdf", "stored", time.Minute)
	r.exec("UPDATE media SET sha256 = $2 WHERE message_id = $1", planted, linkSha)
	if f, _, err := r.sent.Open(bg, planted); err == nil {
		_ = f.Close()
		t.Fatal("a link in the media folder that leads outside it was followed")
	}
	theirs := r.file(r.friendChat, r.friend, false, "document", "theirs.pdf", "stored", time.Minute)
	r.exec("UPDATE media SET sha256 = $2 WHERE message_id = $1", theirs, sha)
	expired := r.file(r.selfChat, r.me, true, "document", "expired.pdf", "expired", time.Minute)
	for name, other := range map[string]int64{"a friend's file": theirs, "an expired file": expired, "no such message": 999999} {
		if _, _, err := r.sent.Open(bg, other); !errors.Is(err, ErrGone) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
