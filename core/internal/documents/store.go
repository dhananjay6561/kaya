package documents

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/core/internal/embeddings"
	"github.com/dhananjay6561/kaya/core/internal/masking"
	"github.com/dhananjay6561/kaya/core/internal/search"
	"github.com/dhananjay6561/kaya/kit/store"
)

// Store keeps documents and finds them.
type Store struct {
	DB         *store.DB
	Embeddings embeddings.Provider
	// Query embeds what DJ is looking for; nil uses Embeddings.
	Query  embeddings.Provider
	Logger *slog.Logger
}

// ErrNotFound is a document that is not there, or no longer: its message was deleted.
var ErrNotFound = errors.New("documents: no such document")

// Source says where a file came from.
type Source struct {
	MessageID int64
	// A mail attachment is its account, the mail's id and which attachment it is, from 0.
	Account string
	MailID  string
	Part    int
	Name    string
}

func (s Source) mail() bool { return s.MessageID == 0 }

// Save stores what reading a file gave: its text, or the code of why there is none. A file that
// was saved before keeps what it had.
func (st *Store) Save(ctx context.Context, src Source, t Text, failure string) (int64, error) {
	name := clipName(src.Name)
	var id int64
	err := st.DB.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		switch {
		case failure != "" && src.mail():
			err = tx.QueryRow(ctx, `INSERT INTO documents (source, mail_account, mail_id, part, name, state, error)
				VALUES ('mail', $1, $2, $3, $4, 'failed', $5) ON CONFLICT (mail_account, mail_id, part) DO NOTHING RETURNING id`,
				src.Account, src.MailID, src.Part, name, failure).Scan(&id)
		case failure != "":
			err = tx.QueryRow(ctx, `INSERT INTO documents (source, message_id, name, state, error)
				VALUES ('chat', $1, $2, 'failed', $3) ON CONFLICT (message_id) DO NOTHING RETURNING id`,
				src.MessageID, name, failure).Scan(&id)
		case src.mail():
			err = tx.QueryRow(ctx, `INSERT INTO documents (source, mail_account, mail_id, part, name, state, kind, method, pages, pages_read, truncated, text)
				VALUES ('mail', $1, $2, $3, $4, 'done', $5, $6, $7, $8, $9, $10) ON CONFLICT (mail_account, mail_id, part) DO NOTHING RETURNING id`,
				src.Account, src.MailID, src.Part, name, t.Kind, t.Method, t.Pages, t.PagesRead, t.Truncated, t.Text).Scan(&id)
		default:
			err = tx.QueryRow(ctx, `INSERT INTO documents (source, message_id, name, state, kind, method, pages, pages_read, truncated, text)
				VALUES ('chat', $1, $2, 'done', $3, $4, $5, $6, $7, $8) ON CONFLICT (message_id) DO NOTHING RETURNING id`,
				src.MessageID, name, t.Kind, t.Method, t.Pages, t.PagesRead, t.Truncated, t.Text).Scan(&id)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return st.existing(ctx, tx, src, &id)
		}
		return err
	})
	return id, err
}

func (st *Store) existing(ctx context.Context, tx pgx.Tx, src Source, id *int64) error {
	if src.mail() {
		return tx.QueryRow(ctx, `SELECT id FROM documents WHERE mail_account = $1 AND mail_id = $2 AND part = $3`, src.Account, src.MailID, src.Part).Scan(id)
	}
	return tx.QueryRow(ctx, `SELECT id FROM documents WHERE message_id = $1`, src.MessageID).Scan(id)
}

func clipName(name string) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return ' '
		}
		return r
	}, name)), " ")
	if utf8.RuneCountInString(name) > 300 {
		name = string([]rune(name)[:300])
	}
	return name
}

// unembedded are documents with text and no pieces yet, oldest first, never one of a message
// that was deleted.
func (st *Store) unembedded(ctx context.Context, limit int) ([]int64, error) {
	return collect(ctx, st.DB, `SELECT d.id FROM documents d
		WHERE d.state = 'done' AND btrim(d.text) <> '' AND NOT EXISTS (SELECT 1 FROM document_chunks c WHERE c.document_id = d.id)
		  AND (d.source = 'mail' OR EXISTS (SELECT 1 FROM messages m WHERE m.id = d.message_id AND m.deleted_at IS NULL))
		ORDER BY d.id LIMIT $1`, []any{limit}, pgx.RowTo[int64])
}

// forgetDeleted deletes the documents of chat messages that were deleted or are gone, and their
// pieces with them, as the search index lets go of the chunks of deleted messages.
func (st *Store) forgetDeleted(ctx context.Context) error {
	_, err := st.DB.Exec(ctx, `DELETE FROM documents d WHERE d.source = 'chat'
		AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.id = d.message_id AND m.deleted_at IS NULL)`)
	return err
}

// Embed cuts one document into pieces and stores each with its vector. The pieces are masked
// before they go to the embedding service, as chat text is. A piece the service refuses is kept
// without a vector, to be found by its words.
func (st *Store) Embed(ctx context.Context, id int64) error {
	var text string
	if err := st.DB.QueryRow(ctx, `SELECT text FROM documents WHERE id = $1 AND state = 'done'`, id).Scan(&text); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	pieces := Pieces(text)
	if len(pieces) == 0 {
		return nil
	}
	vectors := make([][]float32, len(pieces))
	skipped := make([]string, len(pieces))
	batch := max(1, st.Embeddings.MaxBatch())
	for at := 0; at < len(pieces); at += batch {
		part := pieces[at:min(at+batch, len(pieces))]
		masked := make([]string, len(part))
		for i, p := range part {
			masked[i] = masking.NewSession().Mask(p, "")
		}
		result, err := st.Embeddings.Embed(ctx, masked, embeddings.Document)
		var failed *embeddings.Error
		switch {
		case err == nil:
			copy(vectors[at:], result.Vectors)
		case errors.As(err, &failed) && failed.Code == embeddings.Rejected && len(part) == 1:
			skipped[at] = failed.Code
		case errors.As(err, &failed) && failed.Code == embeddings.Rejected:
			for i, m := range masked {
				one, err := st.Embeddings.Embed(ctx, []string{m}, embeddings.Document)
				switch {
				case err == nil:
					vectors[at+i] = one.Vectors[0]
				case errors.As(err, &failed) && failed.Code == embeddings.Rejected:
					skipped[at+i] = failed.Code
				default:
					return err
				}
			}
		default:
			return err
		}
	}
	model := st.Embeddings.Model()
	return st.DB.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM document_chunks WHERE document_id = $1`, id); err != nil {
			return err
		}
		for i, p := range pieces {
			var vector *string
			var skip *string
			if skipped[i] != "" {
				skip = &skipped[i]
			} else {
				v := vectorText(vectors[i])
				vector = &v
			}
			if _, err := tx.Exec(ctx, `INSERT INTO document_chunks (document_id, seq, text, model, embedding, skipped)
				VALUES ($1, $2, $3, $4, $5::halfvec(1024), $6)`, id, i, p, model, vector, skip); err != nil {
				return err
			}
		}
		return nil
	})
}

// collect runs a query and gathers its rows, the way core reads many rows: inside a transaction.
func collect[T any](ctx context.Context, db *store.DB, sql string, args []any, scan pgx.RowToFunc[T]) ([]T, error) {
	var out []T
	err := db.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scan)
		return err
	})
	return out, err
}

func vectorText(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 8)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// Document is a stored document as it is shown: where it came from and what it is.
type Document struct {
	ID int64
	// Source is "chat" or "mail".
	Source string
	Name   string
	Kind   string
	Method string
	Pages  int
	Read   int
	Cut    bool
	// Chat and From say where a chat file was sent and who sent it; FromMe is true for one DJ sent.
	Chat   string
	From   string
	FromMe bool
	// Caption is what was written with a chat file.
	Caption string
	// Account is the mail account of a mail attachment.
	Account string
	At      time.Time
	Chars   int
	// Excerpt is the piece of it that best matches what was looked for.
	Excerpt string
}

const shownSQL = `
SELECT d.id, d.source, d.name, d.kind, d.method, d.pages, d.pages_read, d.truncated, char_length(d.text),
       coalesce(CASE WHEN ch.kind = 'direct' AND ch.contact_id = m.sender_id AND m.from_me THEN 'your own chat'
                ELSE ` + search.ChatTitleSQL + ` END, ''),
       coalesce(CASE WHEN m.from_me THEN 'Me'
                ELSE coalesce(nullif(s.saved_name, ''), nullif(s.first_name, ''), '~' || nullif(s.push_name, ''),
                              '~' || nullif(s.business_name, ''), '+' || nullif(split_part(s.pn, '@', 1), ''), 'Someone') END, ''),
       coalesce(m.from_me, false), coalesce(m.body, ''), coalesce(d.mail_account, ''), coalesce(m.sent_at, d.created_at)
FROM documents d
LEFT JOIN messages m ON m.id = d.message_id
LEFT JOIN chats ch ON ch.id = m.chat_id
LEFT JOIN contacts cc ON cc.id = ch.contact_id
LEFT JOIN contacts s ON s.id = m.sender_id
WHERE d.state = 'done' AND (d.source = 'mail' OR m.id IS NOT NULL AND m.deleted_at IS NULL)`

func scanDocument(row pgx.Row) (Document, error) {
	var d Document
	err := row.Scan(&d.ID, &d.Source, &d.Name, &d.Kind, &d.Method, &d.Pages, &d.Read, &d.Cut, &d.Chars,
		&d.Chat, &d.From, &d.FromMe, &d.Caption, &d.Account, &d.At)
	return d, err
}

// Get returns one document as it is shown, or ErrNotFound.
func (st *Store) Get(ctx context.Context, id int64) (Document, error) {
	d, err := scanDocument(st.DB.QueryRow(ctx, shownSQL+` AND d.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, ErrNotFound
	}
	return d, err
}

const (
	candidates = 40
	fusion     = 60
)

type ranked struct {
	id    int64
	score float64
	piece string
}

// Find returns up to limit documents that match about, best first: by meaning, from the pieces'
// vectors, and by words, in their text, their names and what was written with them.
func (st *Store) Find(ctx context.Context, about string, limit int) ([]Document, error) {
	about = strings.TrimSpace(about)
	if about == "" {
		return nil, search.ErrEmptyQuery
	}
	scores := map[int64]*ranked{}
	add := func(id int64, rank int, piece string) {
		r, ok := scores[id]
		if !ok {
			r = &ranked{id: id}
			scores[id] = r
		}
		r.score += 1 / float64(fusion+rank+1)
		if r.piece == "" {
			r.piece = piece
		}
	}
	near, err := st.nearest(ctx, about)
	if err != nil {
		return nil, err
	}
	for i, n := range near {
		add(n.id, i, n.piece)
	}
	words, err := st.words(ctx, about)
	if err != nil {
		return nil, err
	}
	for i, w := range words {
		add(w.id, i, w.piece)
	}
	order := make([]*ranked, 0, len(scores))
	for _, r := range scores {
		order = append(order, r)
	}
	slices.SortFunc(order, func(a, b *ranked) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return int(b.id - a.id)
	})
	var out []Document
	for _, r := range order {
		if len(out) >= limit {
			break
		}
		d, err := st.Get(ctx, r.id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		d.Excerpt = r.piece
		out = append(out, d)
	}
	return out, nil
}

func (st *Store) query() embeddings.Provider {
	if st.Query != nil {
		return st.Query
	}
	return st.Embeddings
}

// nearest are the documents whose pieces are nearest about in meaning, each by its nearest piece,
// nearest first. A failing embedding service leaves only the words to go by.
func (st *Store) nearest(ctx context.Context, about string) ([]ranked, error) {
	result, err := st.query().Embed(ctx, []string{about}, embeddings.Query)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		st.Logger.Warn("documents are found by their words only: the embedding service failed", "error", err.Error())
		return nil, nil
	}
	return collect(ctx, st.DB, `SELECT document_id, text FROM (
			SELECT DISTINCT ON (k.document_id) k.document_id, k.text, k.distance
			FROM (SELECT document_id, text, embedding <=> $1::halfvec(1024) AS distance FROM document_chunks
			      WHERE embedding IS NOT NULL AND model = $2 ORDER BY embedding <=> $1::halfvec(1024) LIMIT $3) k
			ORDER BY k.document_id, k.distance) best
		ORDER BY distance, document_id DESC`, []any{vectorText(result.Vectors[0]), st.query().Model(), candidates}, scanRanked)
}

func scanRanked(row pgx.CollectableRow) (ranked, error) {
	var r ranked
	err := row.Scan(&r.id, &r.piece)
	return r, err
}

// anyWord is the words of the query in $n as a full text search that any of them matches.
func anyWord(n int) string {
	q := "websearch_to_tsquery('simple', $" + strconv.Itoa(n) + ")"
	return "coalesce(nullif(replace(" + q + "::text, ' & ', ' | '), '')::tsquery, " + q + ")"
}

// words are the documents whose text, name or caption has any of the words of about, those with
// more of them first, each with the piece that has them most. Any word counts, since DJ asks in
// his own words ("mera admit card") and only some of them are in the file.
func (st *Store) words(ctx context.Context, about string) ([]ranked, error) {
	return collect(ctx, st.DB, `
		WITH q AS (SELECT `+anyWord(1)+` AS q),
		named AS (
			SELECT d.id, ts_rank(to_tsvector('simple', d.name || ' ' || coalesce(m.body, '')), q.q) * 2 AS rank
			FROM documents d CROSS JOIN q LEFT JOIN messages m ON m.id = d.message_id
			WHERE d.state = 'done' AND to_tsvector('simple', d.name || ' ' || coalesce(m.body, '')) @@ q.q
		),
		inside AS (
			SELECT DISTINCT ON (c.document_id) c.document_id AS id, c.text, ts_rank(to_tsvector('simple', c.text), q.q) AS rank
			FROM document_chunks c CROSS JOIN q
			WHERE to_tsvector('simple', c.text) @@ q.q
			ORDER BY c.document_id, ts_rank(to_tsvector('simple', c.text), q.q) DESC, c.seq
		)
		SELECT coalesce(i.id, n.id), coalesce(i.text, '')
		FROM inside i FULL JOIN named n ON n.id = i.id
		ORDER BY coalesce(i.rank, 0) + coalesce(n.rank, 0) DESC, 1 DESC LIMIT $2`, []any{about, candidates}, scanRanked)
}

// Part is a piece of a document, by its place in it.
type Part struct {
	Seq  int
	Text string
}

// Parts returns the pieces of a document that bear most on lookingFor, in the order they come in
// the document, as many as fit in chars characters. An empty lookingFor, or a document that fits
// whole, gives it from the start.
func (st *Store) Parts(ctx context.Context, id int64, lookingFor string, chars int) ([]Part, error) {
	var text string
	if err := st.DB.QueryRow(ctx, `SELECT text FROM documents WHERE id = $1 AND state = 'done'`, id).Scan(&text); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	pieces := Pieces(text)
	total := 0
	for _, p := range pieces {
		total += utf8.RuneCountInString(p)
	}
	order := make([]int, len(pieces))
	for i := range order {
		order[i] = i
	}
	if total > chars && strings.TrimSpace(lookingFor) != "" {
		rank, err := st.rankParts(ctx, id, lookingFor, len(pieces))
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(order, func(a, b int) int {
			ra, oka := rank[a]
			rb, okb := rank[b]
			switch {
			case oka && !okb:
				return -1
			case !oka && okb:
				return 1
			case oka && okb && ra > rb:
				return -1
			case oka && okb && ra < rb:
				return 1
			}
			return a - b
		})
	}
	var keep []int
	used := 0
	for _, i := range order {
		n := utf8.RuneCountInString(pieces[i])
		if used+n > chars {
			if len(keep) == 0 {
				keep = append(keep, i)
				used += n
			}
			continue
		}
		keep = append(keep, i)
		used += n
	}
	slices.Sort(keep)
	out := make([]Part, len(keep))
	for j, i := range keep {
		out[j] = Part{Seq: i, Text: pieces[i]}
	}
	return out, nil
}

// rankParts scores a document's pieces against lookingFor, by meaning and by words fused.
func (st *Store) rankParts(ctx context.Context, id int64, lookingFor string, n int) (map[int]float64, error) {
	rank := map[int]float64{}
	add := func(seq, place int) { rank[seq] += 1 / float64(fusion+place+1) }
	if result, err := st.query().Embed(ctx, []string{lookingFor}, embeddings.Query); err == nil {
		seqs, err := collect(ctx, st.DB, `SELECT seq FROM document_chunks WHERE document_id = $1 AND embedding IS NOT NULL AND model = $3
			ORDER BY embedding <=> $2::halfvec(1024) LIMIT $4`, []any{id, vectorText(result.Vectors[0]), st.query().Model(), n}, pgx.RowTo[int])
		if err != nil {
			return nil, err
		}
		for place, seq := range seqs {
			add(seq, place)
		}
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	seqs, err := collect(ctx, st.DB, `SELECT seq FROM document_chunks, `+anyWord(2)+` q
		WHERE document_id = $1 AND to_tsvector('simple', text) @@ q
		ORDER BY ts_rank(to_tsvector('simple', text), q) DESC, seq LIMIT $3`, []any{id, lookingFor, n}, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	for place, seq := range seqs {
		add(seq, place)
	}
	return rank, nil
}

// Mailed returns the document read from a mail's attachment at place part, or ErrNotFound.
func (st *Store) Mailed(ctx context.Context, account, mailID string, part int) (int64, error) {
	var id int64
	err := st.DB.QueryRow(ctx, `SELECT id FROM documents WHERE mail_account = $1 AND mail_id = $2 AND part = $3 AND state = 'done'`,
		account, mailID, part).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}
