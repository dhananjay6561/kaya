package google

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Scopes the mail tools ask for, the narrowest that do the job: reading mail, and sending it.
// Sending cannot read, change or delete anything.
const (
	ScopeMailRead = "https://www.googleapis.com/auth/gmail.readonly"
	ScopeMailSend = "https://www.googleapis.com/auth/gmail.send"
)

// GmailURL is Gmail's API.
const GmailURL = "https://gmail.googleapis.com/gmail/v1"

// Mail reads and sends DJ's mail.
type Mail struct {
	Tokens TokenSource
	// BaseURL is the API's address; empty means GmailURL.
	BaseURL string
	// HTTP is the client used; nil means one with a 15 second timeout.
	HTTP *http.Client
}

// MailSummary is a mail as a search shows it.
type MailSummary struct {
	ID      string
	Thread  string
	From    string
	To      string
	Subject string
	At      time.Time
	// Snippet is the start of the mail as Gmail shows it in a list.
	Snippet string
	Unread  bool
	// Unconfirmed says Google's own check did not confirm the mail came from the address in its
	// From (anything but a DMARC pass for that address's domain in Google's own verdict), so it
	// may be forged. It is never set for a mail DJ sent himself.
	Unconfirmed bool
	// Sent says DJ sent the mail himself.
	Sent bool
}

// MailMessage is a whole mail.
type MailMessage struct {
	MailSummary
	// ReplyTo is where the sender asks answers to go, when that is not From.
	ReplyTo string
	// MessageID and References are the headers a reply is threaded by.
	MessageID  string
	References string
	// Text is the mail's words: its plain part, or its HTML with the tags taken out.
	Text string
	// Attachments are the names of the files it carries; their contents are never read.
	Attachments []string
}

// Outgoing is a mail to send.
type Outgoing struct {
	To      string
	Subject string
	Body    string
	// Thread, InReplyTo and References make it a reply in a conversation; empty for a new mail.
	Thread     string
	InReplyTo  string
	References string
}

const (
	// maxMailText is the most of a mail's words that are kept.
	maxMailText = 20_000
	summaryPart = "id,threadId,labelIds,snippet,internalDate,payload/headers"
)

// mailIDRe is what a mail's or a thread's id looks like.
var mailIDRe = regexp.MustCompile(`^[0-9a-fA-F]{6,32}$`)

// ValidMailID says whether id looks like one of Gmail's.
func ValidMailID(id string) bool { return mailIDRe.MatchString(id) }

func (m *Mail) call(ctx context.Context, email, method, path string, query url.Values, body, out any) error {
	base := cmp.Or(strings.TrimRight(m.BaseURL, "/"), GmailURL)
	return api{tokens: m.Tokens, http: m.HTTP, name: "gmail"}.call(ctx, email, method, base+path, query, body, out)
}

type mailPart struct {
	MimeType string `json:"mimeType"`
	Filename string `json:"filename"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		Data         string `json:"data"`
		AttachmentID string `json:"attachmentId"`
		Size         int64  `json:"size"`
	} `json:"body"`
	Parts []mailPart `json:"parts"`
}

type mailJSON struct {
	ID       string   `json:"id"`
	Thread   string   `json:"threadId"`
	Labels   []string `json:"labelIds"`
	Snippet  string   `json:"snippet"`
	Internal string   `json:"internalDate"`
	Payload  mailPart `json:"payload"`
}

func (p mailPart) header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return strings.TrimSpace(h.Value)
		}
	}
	return ""
}

func (j mailJSON) summary() MailSummary {
	s := MailSummary{
		ID: j.ID, Thread: j.Thread, From: j.Payload.header("From"), To: j.Payload.header("To"),
		Subject: j.Payload.header("Subject"), Snippet: html.UnescapeString(j.Snippet),
	}
	if ms, err := strconv.ParseInt(j.Internal, 10, 64); err == nil {
		s.At = time.UnixMilli(ms)
	}
	for _, l := range j.Labels {
		s.Unread = s.Unread || l == "UNREAD"
		s.Sent = s.Sent || l == "SENT"
	}
	// Google's own verdict is the first Authentication-Results header, which it writes on top;
	// one a sender added below it is never read. A mail Gmail fetched from another mailbox never
	// passed Google's check, so whatever verdict it carries is not Google's.
	s.Unconfirmed = !s.Sent && (j.Payload.header("X-Gmail-Fetch-Info") != "" ||
		!confirmed(j.Payload.header("Authentication-Results"), Address(s.From)))
	return s
}

// confirmed says whether Google's verdict on a mail says it passed DMARC for the domain of from,
// the address in its From. The verdict is read as fields and never searched: what sits in a
// comment or in quotes is the sender's to choose (the address a mail was handed over from, the
// name on a signature) and is left out, so neither can pass for Google's word. Anything odd, a
// bracket or a quote left open, a backslash in the open, more than one DMARC result, counts as
// not confirmed.
func confirmed(verdict, from string) bool {
	at := strings.LastIndex(from, "@")
	if at < 0 {
		return false
	}
	var b strings.Builder
	depth, quoted, escaped := 0, false, false
	for _, r := range verdict {
		switch {
		case escaped:
			escaped = false
		case r == '\\' && !quoted && depth == 0, r == ')' && !quoted && depth == 0:
			return false
		case r == '\\':
			escaped = true
		case quoted:
			quoted = r != '"'
		case r == '"':
			quoted = true
		case r == '(':
			depth++
		case r == ')':
			depth--
			b.WriteByte(' ')
		case depth == 0:
			b.WriteRune(r)
		}
	}
	parts := strings.Split(strings.ToLower(b.String()), ";")
	if quoted || depth > 0 || strings.TrimSpace(parts[0]) != "mx.google.com" {
		return false
	}
	var dmarc [][]string
	for _, part := range parts[1:] {
		if fields := strings.Fields(part); len(fields) > 0 && strings.HasPrefix(fields[0], "dmarc=") {
			dmarc = append(dmarc, fields)
		}
	}
	return len(dmarc) == 1 && dmarc[0][0] == "dmarc=pass" && slices.Equal(dmarc[0][1:], []string{"header.from=" + from[at+1:]})
}

// Search returns the newest mails that match a Gmail search, at most limit, and whether there
// were more.
func (m *Mail) Search(ctx context.Context, email, query string, limit int) ([]MailSummary, bool, error) {
	var list struct {
		Next     string `json:"nextPageToken"`
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	q := url.Values{"maxResults": {strconv.Itoa(limit)}, "fields": {"nextPageToken,messages/id"}}
	if query = strings.TrimSpace(query); query != "" {
		q.Set("q", query)
	}
	if err := m.call(ctx, email, http.MethodGet, "/users/me/messages", q, nil, &list); err != nil {
		return nil, false, err
	}
	out := make([]MailSummary, 0, len(list.Messages))
	for _, found := range list.Messages {
		if !ValidMailID(found.ID) || len(out) >= limit {
			continue
		}
		var j mailJSON
		err := m.call(ctx, email, http.MethodGet, "/users/me/messages/"+found.ID, url.Values{
			"format": {"metadata"}, "metadataHeaders": {"From", "To", "Subject", "Authentication-Results", "X-Gmail-Fetch-Info"}, "fields": {summaryPart},
		}, nil, &j)
		var refused *Error
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		out = append(out, j.summary())
	}
	return out, list.Next != "", nil
}

var (
	// tagRe is what of a page is no words at all: scripts, styles and the head, closed or not, and
	// comments.
	tagRe    = regexp.MustCompile(`(?is)<script\b.*?(?:</script\s*>|\z)|<style\b.*?(?:</style\s*>|\z)|<head\b.*?(?:</head\s*>|\z)|<!--.*?(?:-->|\z)`)
	breakRe  = regexp.MustCompile(`(?i)<(?:br|/p|/div|/tr|/li|/h[1-6])\b[^>]*>`)
	anyTagRe = regexp.MustCompile(`(?s)</?[a-zA-Z][^>]*>`)
	blankRe  = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]+`)
	linesRe  = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)
	refRe    = regexp.MustCompile(`^<[\x21-\x3b\x3d\x3f-\x7e]{1,200}>$`)
	// addressRe is an address Kaya will write to: plain letters, digits and the usual marks, with
	// a dotted host name that ends in a name, not a number. Anything rarer is refused rather than
	// guessed at.
	addressRe = regexp.MustCompile(`^[a-z0-9._%+-]{1,64}@(?:[a-z0-9-]{1,63}\.){1,8}[a-z][a-z0-9-]{1,62}$`)
)

// textOf is the words of HTML: scripts, styles and tags gone, entities read, one break a line. A
// tag inside a word leaves no gap, so no link can be split in two by one.
func textOf(page string) string {
	page = tagRe.ReplaceAllString(page, " ")
	page = breakRe.ReplaceAllString(page, "\n")
	return html.UnescapeString(anyTagRe.ReplaceAllString(page, ""))
}

func decoded(data string) string {
	raw, err := base64.URLEncoding.DecodeString(data)
	if err != nil {
		if raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(data, "=")); err != nil {
			return ""
		}
	}
	return strings.ToValidUTF8(string(raw), "�")
}

// walk gathers a mail's plain text, its HTML and the names of its attachments.
func walk(p mailPart, plain, page *strings.Builder, files *[]string, depth int) {
	if depth > 20 {
		return
	}
	switch {
	case p.Filename != "":
		// A file's own parts, such as a mail attached to a mail, are never read.
		*files = append(*files, p.Filename)
		return
	case strings.HasPrefix(p.MimeType, "text/plain"):
		plain.WriteString(decoded(p.Body.Data))
	case strings.HasPrefix(p.MimeType, "text/html"):
		page.WriteString(decoded(p.Body.Data))
	}
	for _, child := range p.Parts {
		walk(child, plain, page, files, depth+1)
	}
}

// Read returns one mail whole. Attachments are named, never read.
func (m *Mail) Read(ctx context.Context, email, id string) (MailMessage, error) {
	if !ValidMailID(id) {
		return MailMessage{}, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	var j mailJSON
	err := m.call(ctx, email, http.MethodGet, "/users/me/messages/"+id, url.Values{
		"format": {"full"}, "fields": {"id,threadId,labelIds,snippet,internalDate,payload"},
	}, nil, &j)
	if err != nil {
		return MailMessage{}, err
	}
	out := MailMessage{
		MailSummary: j.summary(), ReplyTo: j.Payload.header("Reply-To"),
		MessageID: j.Payload.header("Message-ID"), References: j.Payload.header("References"),
	}
	var plain, page strings.Builder
	walk(j.Payload, &plain, &page, &out.Attachments, 0)
	words := plain.String()
	if strings.TrimSpace(words) == "" {
		words = textOf(page.String())
	}
	words = linesRe.ReplaceAllString(blankRe.ReplaceAllString(strings.ReplaceAll(words, "\r\n", "\n"), " "), "\n\n")
	if r := []rune(strings.TrimSpace(words)); len(r) > maxMailText {
		words = string(r[:maxMailText]) + "…"
	}
	out.Text = strings.TrimSpace(words)
	return out, nil
}

// MailFile is one file attached to a mail.
type MailFile struct {
	// Part is its place among the mail's attachments, from 0, in the order Read names them.
	Part int
	Name string
	MIME string
	Size int64
}

// ErrNoAttachment is a mail with no attachment at that place.
var ErrNoAttachment = errors.New("the mail has no such attachment")

// attachmentLimit is the most of an attachment's answer read: a 25 MB file grows by a third as
// base64, and the answer wraps it in a little JSON.
const attachmentLimit = 36 << 20

type attached struct {
	MailFile
	id, data string
}

// attachments gathers a mail's files in the order walk names them.
func attachments(p mailPart, out *[]attached, depth int) {
	if depth > 20 {
		return
	}
	if p.Filename != "" {
		*out = append(*out, attached{
			MailFile: MailFile{Part: len(*out), Name: p.Filename, MIME: p.MimeType, Size: p.Body.Size},
			id:       p.Body.AttachmentID, data: p.Body.Data,
		})
		return
	}
	for _, child := range p.Parts {
		attachments(child, out, depth+1)
	}
}

var attachmentIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Attachment returns the file at place part among a mail's attachments, with its bytes, when it
// is no bigger than limit bytes. It is ErrNoAttachment when the mail has none there, and
// ErrTooLarge for a bigger one, which is never fetched.
func (m *Mail) Attachment(ctx context.Context, email, id string, part int, limit int64) (MailFile, []byte, error) {
	if !ValidMailID(id) {
		return MailFile{}, nil, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	base := cmp.Or(strings.TrimRight(m.BaseURL, "/"), GmailURL)
	client := m.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	// A small file comes inside the mail itself, so the mail is read with the same room as a file.
	gmail := api{tokens: m.Tokens, http: client, name: "gmail", limit: attachmentLimit}
	var j mailJSON
	if err := gmail.call(ctx, email, http.MethodGet, base+"/users/me/messages/"+id, url.Values{
		"format": {"full"}, "fields": {"id,payload"},
	}, nil, &j); err != nil {
		return MailFile{}, nil, err
	}
	var files []attached
	attachments(j.Payload, &files, 0)
	if part < 0 || part >= len(files) {
		return MailFile{}, nil, ErrNoAttachment
	}
	f := files[part]
	if f.Size > limit {
		return f.MailFile, nil, ErrTooLarge
	}
	data := f.data
	if f.id != "" {
		if len(f.id) > 2048 || !attachmentIDRe.MatchString(f.id) {
			return f.MailFile, nil, ErrNoAttachment
		}
		var body struct {
			Data string `json:"data"`
		}
		err := gmail.call(ctx, email, http.MethodGet, base+"/users/me/messages/"+id+"/attachments/"+f.id, nil, nil, &body)
		var refused *Error
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			return f.MailFile, nil, ErrNoAttachment
		}
		if err != nil {
			return f.MailFile, nil, err
		}
		data = body.Data
	}
	raw, err := base64.URLEncoding.DecodeString(data)
	if err != nil {
		if raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(data, "=")); err != nil {
			return f.MailFile, nil, errors.New("gmail sent an attachment that could not be decoded")
		}
	}
	if int64(len(raw)) > limit {
		return f.MailFile, nil, ErrTooLarge
	}
	f.Size = int64(len(raw))
	return f.MailFile, raw, nil
}

// Address is the bare address in a From, To or Reply-To header, lower case; "" when there is
// not exactly one, or it is not a plain address Kaya would write to (one with letters outside
// ASCII, a quoted name or a numeric host is refused, never guessed at).
func Address(header string) string {
	list, err := mail.ParseAddressList(strings.Join(strings.Fields(header), " "))
	if err != nil || len(list) != 1 {
		return ""
	}
	address := strings.ToLower(list[0].Address)
	if !addressRe.MatchString(address) {
		return ""
	}
	return address
}

// Name is the name a From header shows, which the sender chose freely; "" when it has none.
func Name(header string) string {
	list, err := mail.ParseAddressList(strings.Join(strings.Fields(header), " "))
	if err != nil || len(list) != 1 {
		return ""
	}
	return strings.TrimSpace(list[0].Name)
}

// refs keeps of a References or Message-ID header only what looks like message ids, at most ten,
// so nothing the sender wrote there can add a header of its own to a reply.
func refs(header string) string {
	var kept []string
	length := 0
	for _, f := range strings.Fields(header) {
		if refRe.MatchString(f) && len(kept) < 10 && length+len(f) < 800 {
			kept = append(kept, f)
			length += len(f) + 1
		}
	}
	return strings.Join(kept, " ")
}

// ErrUnsendable is a mail that cannot be built as asked, so nothing was sent.
var ErrUnsendable = errors.New("the mail cannot be sent as written")

// raw is the mail as it goes on the wire: one recipient, a subject, plain text in UTF-8. Every
// header value is built here from checked parts, so no line break in what the model or a sender
// wrote can start a header of its own.
func (o Outgoing) raw() (string, error) {
	to := Address(o.To)
	if to == "" {
		return "", fmt.Errorf("%w: it needs exactly one plain address to go to", ErrUnsendable)
	}
	subject := strings.Join(strings.Fields(o.Subject), " ")
	if r := []rune(subject); len(r) > 200 {
		subject = string(r[:200])
	}
	encoded := subject
	// A subject that looks like an encoded word is encoded once more, so the reader sees the
	// characters DJ approved and not what they would decode to. Encoded words are short and one
	// to a line, so no header line grows past what a mail server takes.
	if strings.Contains(subject, "=?") || strings.IndexFunc(subject, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
		var words []string
		chunk := ""
		flush := func() {
			words = append(words, "=?UTF-8?b?"+base64.StdEncoding.EncodeToString([]byte(chunk))+"?=")
			chunk = ""
		}
		for _, r := range subject {
			if len(chunk)+utf8.RuneLen(r) > 30 {
				flush()
			}
			chunk += string(r)
		}
		flush()
		encoded = strings.Join(words, "\r\n ")
	}
	var b strings.Builder
	b.WriteString("To: <" + to + ">\r\n")
	b.WriteString("Subject: " + encoded + "\r\n")
	if id := refs(o.InReplyTo); id != "" && !strings.Contains(id, " ") {
		b.WriteString("In-Reply-To: " + id + "\r\n")
		b.WriteString("References: " + strings.TrimSpace(refs(o.References)+" "+id) + "\r\n")
	}
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	body := base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(strings.ReplaceAll(o.Body, "\r\n", "\n"), "\n", "\r\n")))
	for len(body) > 76 {
		b.WriteString(body[:76] + "\r\n")
		body = body[76:]
	}
	b.WriteString(body + "\r\n")
	return b.String(), nil
}

// Send sends a mail as the account and returns its id.
func (m *Mail) Send(ctx context.Context, email string, o Outgoing) (string, error) {
	raw, err := o.raw()
	if err != nil {
		return "", err
	}
	body := map[string]string{"raw": base64.URLEncoding.EncodeToString([]byte(raw))}
	if ValidMailID(o.Thread) && o.InReplyTo != "" {
		body["threadId"] = o.Thread
	}
	var sent struct {
		ID string `json:"id"`
	}
	if err := m.call(ctx, email, http.MethodPost, "/users/me/messages/send", url.Values{"fields": {"id"}}, body, &sent); err != nil {
		return "", err
	}
	return sent.ID, nil
}
