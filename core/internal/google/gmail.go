package google

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"html"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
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
	// Failed says Google found the mail did not pass the sender's own checks (DMARC), so its
	// From may be forged.
	Failed bool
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
		Data string `json:"data"`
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
	}
	return s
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
			"format": {"metadata"}, "metadataHeaders": {"From", "To", "Subject"}, "fields": {summaryPart},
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
	tagRe     = regexp.MustCompile(`(?is)<(script|style|head)\b.*?</(script|style|head)\s*>|<!--.*?-->`)
	breakRe   = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6])\b[^>]*>`)
	anyTagRe  = regexp.MustCompile(`(?s)<[^>]*>`)
	blankRe   = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]+`)
	linesRe   = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)
	dmarcFail = regexp.MustCompile(`(?i)\bdmarc\s*=\s*fail\b`)
	refRe     = regexp.MustCompile(`^<[^<>\s]{1,300}>$`)
)

// textOf is the words of HTML: scripts, styles and tags gone, entities read, one break a line.
func textOf(page string) string {
	page = tagRe.ReplaceAllString(page, " ")
	page = breakRe.ReplaceAllString(page, "\n")
	return html.UnescapeString(anyTagRe.ReplaceAllString(page, " "))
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
		*files = append(*files, p.Filename)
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
		Failed: dmarcFail.MatchString(j.Payload.header("Authentication-Results")),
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

// Address is the bare address in a From, To or Reply-To header, lower case; "" when there is
// not exactly one that can be read.
func Address(header string) string {
	list, err := mail.ParseAddressList(header)
	if err != nil || len(list) != 1 || strings.ContainsAny(list[0].Address, " \r\n<>,;") {
		return ""
	}
	return strings.ToLower(list[0].Address)
}

// refs keeps of a References or Message-ID header only what looks like message ids, at most ten,
// so nothing the sender wrote there can add a header of its own to a reply.
func refs(header string) string {
	var kept []string
	for _, f := range strings.Fields(header) {
		if refRe.MatchString(f) && len(kept) < 10 {
			kept = append(kept, f)
		}
	}
	return strings.Join(kept, " ")
}

// raw is the mail as it goes on the wire: one recipient, a subject, plain text in UTF-8. Every
// header value is built here from checked parts, so no line break in what the model or a sender
// wrote can start a header of its own.
func (o Outgoing) raw() (string, error) {
	to := Address(o.To)
	if to == "" {
		return "", errors.New("the mail needs exactly one address to go to")
	}
	subject := strings.Join(strings.Fields(o.Subject), " ")
	var b strings.Builder
	b.WriteString("To: <" + to + ">\r\n")
	b.WriteString("Subject: " + mime.BEncoding.Encode("UTF-8", subject) + "\r\n")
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
