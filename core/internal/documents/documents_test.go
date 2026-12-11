package documents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/contracts"
	"github.com/dhananjay6561/kaya/core/internal/embeddings"
	"github.com/dhananjay6561/kaya/core/internal/pause"
	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var bg = context.Background()

func TestPiecesKeepEveryWordAndStayInSize(t *testing.T) {
	para := strings.Repeat("Candidates must carry a photo id and this card. ", 8)
	text := strings.Repeat(para+"\n\n", 12) + strings.Repeat("x", 4500)
	pieces := Pieces(text)
	if len(pieces) < 5 {
		t.Fatalf("only %d pieces", len(pieces))
	}
	var joined strings.Builder
	for i, p := range pieces {
		if n := utf8.RuneCountInString(p); n == 0 || n > maxPiece {
			t.Errorf("piece %d has %d characters", i, n)
		}
		joined.WriteString(p)
	}
	strip := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if strip(joined.String()) != strip(text) {
		t.Error("the pieces do not hold the text")
	}
	if got := Pieces("  short  "); len(got) != 1 || got[0] != "short" {
		t.Errorf("short text: %q", got)
	}
	if got := Pieces(" \n "); len(got) != 0 {
		t.Errorf("blank text: %q", got)
	}
	if got := Pieces(strings.Repeat("परीक्षा ", 600)); len(got) < 2 || !utf8.ValidString(got[0]) {
		t.Errorf("hindi was cut inside a letter or not at all: %d pieces", len(got))
	}
}

func TestClientReadsByTheContractAndSaysWhatToRetry(t *testing.T) {
	v, err := contracts.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	var body string
	reply := func(status int, raw string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = r.URL.Path + ":" + string(b)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, raw)
		}))
	}
	srv := reply(200, `{"version":1,"kind":"pdf","method":"ocr","pages":3,"pages_read":3,"text":"Venue: Hall 3","truncated":false}`)
	got, err := NewClient(srv.URL, v).Read(bg, strings.NewReader("%PDF"), 4)
	srv.Close()
	if err != nil || got.Text != "Venue: Hall 3" || got.Method != "ocr" || got.Pages != 3 || body != "/extract:%PDF" {
		t.Fatalf("got %+v %v, sent %q", got, err, body)
	}
	for raw, want := range map[string]Error{
		`{"version":1,"error":"busy"}`:        {Code: "busy", Retry: true},
		`{"version":1,"error":"timeout"}`:     {Code: "timeout", Retry: true},
		`{"version":1,"error":"unsupported"}`: {Code: "unsupported"},
		`{"version":1,"error":"unreadable"}`:  {Code: "unreadable"},
	} {
		srv := reply(503, raw)
		_, err := NewClient(srv.URL, v).Read(bg, strings.NewReader("x"), 1)
		srv.Close()
		var failed *Error
		if !errors.As(err, &failed) || *failed != want {
			t.Errorf("%s: %v", raw, err)
		}
	}
	srv = reply(502, "<html>bad gateway</html>")
	_, err = NewClient(srv.URL, v).Read(bg, strings.NewReader("x"), 1)
	srv.Close()
	var failed *Error
	if !errors.As(err, &failed) || !failed.Retry {
		t.Errorf("a broken answer from a server in trouble: %v", err)
	}
	srv = reply(200, `{"version":1,"kind":"pdf","text":"sneaky"}`)
	if _, err := NewClient(srv.URL, v).Read(bg, strings.NewReader("x"), 1); err == nil || errors.As(err, &failed) {
		t.Errorf("an answer off the contract was taken: %v", err)
	}
	srv.Close()
	if _, err := NewClient("http://127.0.0.1:1", v).Read(bg, strings.NewReader("x"), 1); !errors.As(err, &failed) || failed.Code != Unavailable {
		t.Errorf("a service that is away: %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	client := NewClient(slow.URL, v)
	client.HTTP.Timeout = 50 * time.Millisecond
	_, err = client.Read(bg, strings.NewReader("x"), 1)
	slow.Close()
	if !errors.As(err, &failed) || failed.Code != "timeout" {
		t.Errorf("a file the client gave up waiting on counts as slow: %v", err)
	}
	if NewClient("http://127.0.0.1:1", v).Healthy(bg) {
		t.Error("a service that is away was called healthy")
	}
}

type fakeReader struct {
	mu    sync.Mutex
	texts map[string]string
	err   error
	read  []string
	down  bool
}

func (f *fakeReader) Healthy(context.Context) bool { return !f.down }

func (f *fakeReader) Read(_ context.Context, body io.Reader, _ int64) (Text, error) {
	raw, _ := io.ReadAll(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, string(raw))
	if f.err != nil {
		return Text{}, f.err
	}
	return Text{Kind: "pdf", Method: "text_layer", Pages: 1, PagesRead: 1, Text: f.texts[string(raw)]}, nil
}

type rig struct {
	t                *testing.T
	core, admin      *store.DB
	media            string
	rahul, chat, grp int64
	seq              int
	reader           *fakeReader
	now              time.Time
	store            *Store
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	r := &rig{t: t, core: core, admin: admin, media: t.TempDir(), reader: &fakeReader{texts: map[string]string{}}, now: time.Now()}
	r.one(&r.rahul, "SELECT contact_id_for('100000000000002@lid', '918888888888@s.whatsapp.net')")
	r.one(&r.chat, "INSERT INTO chats (kind, contact_id) VALUES ('direct', $1) RETURNING id", r.rahul)
	r.one(&r.grp, "INSERT INTO chats (kind, jid, name) VALUES ('group', '120363000000000001@g.us', 'Batch 2027') RETURNING id")
	r.exec("UPDATE contacts SET saved_name = 'Rahul' WHERE id = $1", r.rahul)
	r.store = &Store{DB: core, Embeddings: embeddings.NewStub(), Logger: slog.New(slog.DiscardHandler)}
	return r
}

func (r *rig) one(dst *int64, sql string, args ...any) {
	r.t.Helper()
	if err := r.admin.QueryRow(bg, sql, args...).Scan(dst); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.admin.Exec(bg, sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// file stores a message with a file in chat, sent ago, its media row remote.
func (r *rig) file(chat int64, kind, mime, name, caption string, ago time.Duration) int64 {
	r.t.Helper()
	r.seq++
	var id int64
	var body *string
	if caption != "" {
		body = &caption
	}
	r.one(&id, `INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
		VALUES ($1, $2, $3, false, now() - make_interval(secs => $5), $4, $6, 'live') RETURNING id`,
		chat, fmt.Sprintf("3EB0D%d", r.seq), r.rahul, kind, ago.Seconds(), body)
	r.exec(`INSERT INTO media (message_id, mime_type, size_bytes, file_name) VALUES ($1, $2, 4000, nullif($3, ''))`, id, mime, name)
	return id
}

// arrive stores a file's bytes as the gateway would.
func (r *rig) arrive(id int64, content string) {
	r.t.Helper()
	sha := fmt.Sprintf("%064x", id)
	r.exec(`UPDATE media SET state = 'stored', sha256 = $2, stored_at = now() WHERE message_id = $1`, id, sha)
	if err := os.MkdirAll(filepath.Join(r.media, sha[:2]), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.media, sha[:2], sha), []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) worker(perHour int) *Worker {
	r.t.Helper()
	w, err := NewWorker(WorkerOptions{
		Store: r.store, Reader: r.reader, Pause: &pause.Memory{}, Logger: slog.New(slog.DiscardHandler),
		MediaDir: r.media, PerHour: perHour, HistoryDays: 365, Now: func() time.Time { return r.now },
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

func (r *rig) step(w *Worker) {
	r.t.Helper()
	if err := w.Step(bg); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) requested() []int64 {
	r.t.Helper()
	var ids []int64
	if err := r.admin.InTx(bg, func(tx pgx.Tx) error {
		rows, err := tx.Query(bg, `SELECT message_id FROM media_requests ORDER BY message_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *rig) document(id int64) (state, text, code string) {
	r.t.Helper()
	var e *string
	if err := r.admin.QueryRow(bg, `SELECT state, text, error FROM documents WHERE message_id = $1`, id).Scan(&state, &text, &e); err != nil {
		return "", "", ""
	}
	if e != nil {
		code = *e
	}
	return state, text, code
}

func TestWorkerReadsStoredFilesAndAsksForOneMissingFileAtATime(t *testing.T) {
	r := newRig(t)
	old := r.file(r.chat, "document", "application/pdf", "notes.pdf", "", 48*time.Hour)
	admit := r.file(r.grp, "document", "application/pdf", "Admit_Card_2027.pdf", "admit card aa gaya", time.Hour)
	stored := r.file(r.chat, "document", "application/pdf", "rent.pdf", "", 72*time.Hour)
	r.arrive(stored, "rent")
	r.reader.texts["rent"] = "Rent agreement for flat 4B"
	r.reader.texts["admit"] = "ADMIT CARD\nVenue: Example Public School, Sector 9\nReporting time: 08:30 AM"
	w := r.worker(20)
	r.step(w)
	if state, text, _ := r.document(stored); state != "done" || text != "Rent agreement for flat 4B" {
		t.Fatalf("the stored file: %q %q", state, text)
	}
	if got := r.requested(); len(got) != 1 || got[0] != admit {
		t.Fatalf("asked for %v, want only the newest missing file %d", got, admit)
	}
	r.step(w)
	if got := r.requested(); len(got) != 1 {
		t.Fatalf("asked again before the first came: %v", got)
	}
	r.exec(`DELETE FROM media_requests`)
	r.arrive(admit, "admit")
	r.step(w)
	if state, text, _ := r.document(admit); state != "done" || !strings.Contains(text, "Venue") {
		t.Fatalf("the admit card: %q %q", state, text)
	}
	if got := r.requested(); len(got) != 1 || got[0] != old {
		t.Fatalf("then asked for %v, want %d", got, old)
	}
}

func TestWorkerAsksForNothingWhileAFileIsQueuedAndKeepsToItsHour(t *testing.T) {
	r := newRig(t)
	a := r.file(r.chat, "document", "application/pdf", "a.pdf", "", time.Minute)
	b := r.file(r.chat, "document", "application/pdf", "b.pdf", "", time.Hour)
	w := r.worker(1)
	r.step(w)
	r.now = r.now.Add(3 * time.Hour)
	r.step(w)
	if got := r.requested(); len(got) != 1 || got[0] != a {
		t.Fatalf("asked for %v while %d was still queued", got, a)
	}
	again := r.worker(5)
	r.step(again)
	if got := r.requested(); len(got) != 1 {
		t.Fatalf("a new worker, as after a restart, asked for %v with a file still queued", got)
	}
	r.exec(`DELETE FROM media_requests`)
	r.exec(`UPDATE media SET state = 'failed' WHERE message_id = $1`, a)
	r.now = r.now.Add(-3 * time.Hour)
	w.asked = nil
	w.asked = append(w.asked, r.now)
	r.step(w)
	if _, _, code := r.document(a); code != "file_failed" {
		t.Fatalf("a file the gateway could not get: %q", code)
	}
	if got := r.requested(); len(got) != 0 {
		t.Fatalf("asked for %v past the hour's one file", got)
	}
	r.now = r.now.Add(time.Hour)
	r.step(w)
	if got := r.requested(); len(got) != 1 || got[0] != b {
		t.Fatalf("after the hour asked for %v, want %d", got, b)
	}
	none := r.worker(0)
	r.exec(`DELETE FROM media_requests`)
	r.step(none)
	if got := r.requested(); len(got) != 0 {
		t.Fatalf("a worker with no hour asked for %v", got)
	}
}

func TestWorkerLetsGoOfDeletedMessagesAndReadsOnlyNewOnesWithNoHistory(t *testing.T) {
	r := newRig(t)
	old := r.file(r.chat, "document", "application/pdf", "old.pdf", "", 2*time.Hour)
	r.arrive(old, "old")
	r.reader.texts["old"] = "An old notice"
	r.exec(`UPDATE document_reading SET started_after = (SELECT max(id) FROM messages)`)
	w := r.worker(20)
	w.o.HistoryDays = 0
	r.step(w)
	if state, _, _ := r.document(old); state != "" {
		t.Fatalf("with no history an old document was read: %s", state)
	}
	fresh := r.file(r.chat, "document", "application/pdf", "new.pdf", "", 2*time.Hour)
	r.arrive(fresh, "new")
	r.reader.texts["new"] = "A new notice that came after reading began"
	r.step(w)
	if state, _, _ := r.document(fresh); state != "done" {
		t.Fatalf("a document stored after reading began, though dated earlier: %q", state)
	}
	r.exec(`UPDATE messages SET deleted_at = now() WHERE id = $1`, fresh)
	r.step(w)
	var left int
	if err := r.admin.QueryRow(bg, `SELECT count(*) FROM documents d JOIN document_chunks c ON c.document_id = d.id`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("pieces of a deleted message's document left: %d %v", left, err)
	}
	if state, _, _ := r.document(fresh); state != "" {
		t.Fatalf("a deleted message's document was kept: %s", state)
	}
}

func TestWorkerSkipsWhatItMustNotRead(t *testing.T) {
	r := newRig(t)
	groupPhoto := r.file(r.grp, "image", "image/jpeg", "", "", time.Minute)
	video := r.file(r.chat, "document", "video/mp4", "clip.mp4", "", time.Minute)
	deleted := r.file(r.chat, "document", "application/pdf", "gone.pdf", "", time.Minute)
	r.exec(`UPDATE messages SET deleted_at = now() WHERE id = $1`, deleted)
	ancient := r.file(r.chat, "document", "application/pdf", "2019.pdf", "", 400*24*time.Hour)
	expired := r.file(r.chat, "document", "application/pdf", "lost.pdf", "", time.Minute)
	r.exec(`UPDATE media SET state = 'expired' WHERE message_id = $1`, expired)
	huge := r.file(r.chat, "document", "application/pdf", "huge.pdf", "", time.Minute)
	r.exec(`UPDATE media SET size_bytes = 90000000 WHERE message_id = $1`, huge)
	r.exec(`UPDATE document_reading SET started_after = (SELECT max(id) FROM messages)`)
	photo := r.file(r.chat, "image", "image/jpeg", "", "", time.Minute)
	w := r.worker(20)
	r.step(w)
	for _, id := range []int64{groupPhoto, video, deleted, ancient} {
		if state, _, _ := r.document(id); state != "" {
			t.Errorf("message %d was read: %s", id, state)
		}
	}
	if _, _, code := r.document(expired); code != "file_expired" {
		t.Errorf("expired: %q", code)
	}
	if _, _, code := r.document(huge); code != "too_large" {
		t.Errorf("huge: %q", code)
	}
	if got := r.requested(); len(got) != 1 || got[0] != photo {
		t.Errorf("asked for %v, want the new photo in a direct chat %d", got, photo)
	}
}

func TestWorkerWaitsOutABusyReaderAndGivesUpOnAFileThatTimesOut(t *testing.T) {
	r := newRig(t)
	id := r.file(r.chat, "document", "application/pdf", "a.pdf", "", time.Minute)
	r.arrive(id, "a")
	w := r.worker(20)
	r.reader.err = &Error{Code: "busy", Retry: true}
	for range 5 {
		r.step(w)
	}
	r.reader.err, r.reader.down = &Error{Code: "unavailable", Retry: true}, true
	for range 5 {
		if err := w.Step(bg); !errors.Is(err, errReaderAway) {
			t.Fatalf("a reader that is away must be reported, not passed over: %v", err)
		}
	}
	if state, _, _ := r.document(id); state != "" {
		t.Fatalf("a reader that was busy or away failed the file: %s", state)
	}
	r.reader.down = false
	r.step(w)
	r.step(w)
	r.step(w)
	if _, _, code := r.document(id); code != "unavailable" {
		t.Fatalf("a file a healthy reader keeps failing on must be given up on: %q", code)
	}
	id = r.file(r.chat, "document", "application/pdf", "c.pdf", "", time.Minute)
	r.arrive(id, "c")
	r.reader.err = &Error{Code: "timeout", Retry: true}
	r.step(w)
	r.step(w)
	if state, _, _ := r.document(id); state != "" {
		t.Fatalf("gave up after two timeouts: %s", state)
	}
	r.step(w)
	if state, _, code := r.document(id); state != "failed" || code != "timeout" {
		t.Fatalf("after three timeouts: %q %q", state, code)
	}
	other := r.file(r.chat, "document", "application/pdf", "b.pdf", "", time.Minute)
	r.arrive(other, "b")
	r.reader.err = &Error{Code: "unsupported"}
	r.step(w)
	if _, _, code := r.document(other); code != "unsupported" {
		t.Fatalf("a file the reader cannot read is given up on at once: %q", code)
	}
}

type flakyEmbeddings struct{ *embeddings.Stub }

func (flakyEmbeddings) Embed(context.Context, []string, embeddings.Kind) (embeddings.Result, error) {
	return embeddings.Result{}, &embeddings.Error{Provider: "stub", Code: embeddings.Auth}
}

func TestAFailingEmbeddingServiceHoldsUpOnlyEmbedding(t *testing.T) {
	r := newRig(t)
	id := r.file(r.chat, "document", "application/pdf", "a.pdf", "", time.Minute)
	r.arrive(id, "a")
	r.reader.texts["a"] = "Fee receipt"
	r.store.Embeddings = flakyEmbeddings{embeddings.NewStub()}
	if err := r.worker(20).Step(bg); err == nil {
		t.Fatal("the embedding failure was not reported")
	}
	if state, _, _ := r.document(id); state != "done" {
		t.Fatalf("the file was not read while embedding failed: %q", state)
	}
}

func readAll(t *testing.T, r *rig) {
	t.Helper()
	w := r.worker(20)
	for range 3 {
		r.step(w)
	}
}

func TestFindsADocumentByWhatItIsAndReadsTheRightPart(t *testing.T) {
	r := newRig(t)
	admit := r.file(r.grp, "document", "application/pdf", "Admit_Card_2027.pdf", "", time.Hour)
	r.arrive(admit, "admit")
	rules := strings.Repeat("General rules for the candidates sitting the exam this year. ", 120)
	r.reader.texts["admit"] = "ADMIT CARD\n\n" + rules + "\n\nVenue: Example Public School, Sector 9, Gurugram\nReporting time: 08:30 AM"
	rent := r.file(r.chat, "document", "application/pdf", "rent.pdf", "agreement", 2*time.Hour)
	r.arrive(rent, "rent")
	r.reader.texts["rent"] = "Rent agreement for flat 4B, monthly rent and deposit"
	readAll(t, r)
	found, err := r.store.Find(bg, "mera admit card", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 || found[0].Name != "Admit_Card_2027.pdf" || found[0].Chat != "Batch 2027" || found[0].From != "Rahul" {
		t.Fatalf("found %+v", found)
	}
	parts, err := r.store.Parts(bg, found[0].ID, "venue reporting time", 1500)
	if err != nil {
		t.Fatal(err)
	}
	var shown strings.Builder
	for _, p := range parts {
		shown.WriteString(p.Text)
	}
	if !strings.Contains(shown.String(), "Venue: Example Public School") || utf8.RuneCountInString(shown.String()) > 2000 {
		t.Fatalf("parts read %d characters, venue in it: %v", utf8.RuneCountInString(shown.String()), strings.Contains(shown.String(), "Venue"))
	}
	whole, err := r.store.Parts(bg, found[0].ID, "", 100000)
	if err != nil || len(whole) < 2 || whole[0].Seq != 0 {
		t.Fatalf("the whole document: %d parts, %v", len(whole), err)
	}
	r.exec(`UPDATE messages SET deleted_at = now() WHERE id = $1`, admit)
	if found, _ := r.store.Find(bg, "admit card", 5); len(found) != 0 && found[0].Name == "Admit_Card_2027.pdf" {
		t.Fatalf("a deleted message's document was still found")
	}
	if _, err := r.store.Get(bg, found[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted message's document: %v", err)
	}
}

type downEmbeddings struct{ *embeddings.Stub }

func (downEmbeddings) Embed(context.Context, []string, embeddings.Kind) (embeddings.Result, error) {
	return embeddings.Result{}, &embeddings.Error{Provider: "stub", Code: embeddings.Unavailable}
}

func TestFindsByWordsWhenTheEmbeddingServiceIsDown(t *testing.T) {
	r := newRig(t)
	id := r.file(r.chat, "document", "application/pdf", "offer.pdf", "", time.Hour)
	r.arrive(id, "offer")
	r.reader.texts["offer"] = "Offer letter. Joining date 5 January."
	readAll(t, r)
	r.store.Query = downEmbeddings{embeddings.NewStub()}
	found, err := r.store.Find(bg, "kab hai joining", 5)
	if err != nil || len(found) != 1 || !strings.Contains(found[0].Excerpt, "Joining date") {
		t.Fatalf("found %+v, %v", found, err)
	}
}

func TestMailAttachmentsAreSavedOnceAndFound(t *testing.T) {
	r := newRig(t)
	src := Source{Account: "me@example.com", MailID: "18c2f0a1b2", Part: 1, Name: "Hall/Ticket.pdf"}
	first, err := r.store.Save(bg, src, Text{Kind: "pdf", Method: "text_layer", Pages: 1, PagesRead: 1, Text: "Hall ticket. Centre: Sector 9"}, "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.store.Save(bg, src, Text{Kind: "pdf", Method: "text_layer", Pages: 1, PagesRead: 1, Text: "other"}, "")
	if err != nil || again != first {
		t.Fatalf("saved twice: %d %d %v", first, again, err)
	}
	if err := r.store.Embed(bg, first); err != nil {
		t.Fatal(err)
	}
	found, err := r.store.Find(bg, "hall ticket centre", 3)
	if err != nil || len(found) != 1 || found[0].Source != "mail" || found[0].Account != "me@example.com" || found[0].Name != "Hall Ticket.pdf" {
		t.Fatalf("found %+v %v", found, err)
	}
}
