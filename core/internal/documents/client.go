// Package documents keeps the text of files DJ received or sent: documents and photos in his
// chats, and mail attachments he asks about. The extract service reads each file on this machine;
// the text is stored, cut into pieces that are embedded, and found again by what it is about.
package documents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/dhananjay6561/kaya/contracts"
	"github.com/dhananjay6561/kaya/kit/httpapi"
)

// Text is what one file gave.
type Text struct {
	Kind      string
	Method    string
	Pages     int
	PagesRead int
	Text      string
	Truncated bool
}

// Error is why a file gave no text. Retry is true when the reader was busy or away, so the same
// file may give text later; otherwise the file itself is the reason.
type Error struct {
	Code  string
	Retry bool
}

func (e *Error) Error() string { return "documents: " + e.Code }

// Codes a file can fail with, beyond the extract service's own.
const (
	Unavailable = "unavailable"
)

// Reader reads the text in a file.
type Reader interface {
	Read(ctx context.Context, body io.Reader, size int64) (Text, error)
}

// Client reads files through the extract service.
type Client struct {
	BaseURL   string
	HTTP      *http.Client
	Validator *contracts.Validator
}

// NewClient returns a Client for the extract service at baseURL.
func NewClient(baseURL string, v *contracts.Validator) *Client {
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: 3 * time.Minute}, Validator: v}
}

// Healthy says whether the extract service answers its health check.
func (c *Client) Healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return httpapi.Check(ctx, c.BaseURL+"/health") == nil
}

// Read implements Reader.
func (c *Client) Read(ctx context.Context, body io.Reader, size int64) (Text, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/extract", body)
	if err != nil {
		return Text{}, err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.HTTP.Do(req)
	var netErr net.Error
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return Text{}, ctx.Err()
	case errors.As(err, &netErr) && netErr.Timeout():
		// The file took longer than this client waits, which the service's own deadline should
		// have stopped first: it counts as the file being slow, not the service being away.
		return Text{}, &Error{Code: contracts.ExtractTimeout, Retry: true}
	default:
		return Text{}, &Error{Code: Unavailable, Retry: true}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Text{}, &Error{Code: Unavailable, Retry: true}
	}
	r, err := c.Validator.DecodeExtractResult(raw)
	if err != nil {
		if resp.StatusCode >= 500 {
			return Text{}, &Error{Code: Unavailable, Retry: true}
		}
		return Text{}, fmt.Errorf("the extract service answered %d off the contract: %w", resp.StatusCode, err)
	}
	if r.Error != "" {
		retry := r.Error == contracts.ExtractBusy || r.Error == contracts.ExtractTimeout
		return Text{}, &Error{Code: r.Error, Retry: retry}
	}
	if r.Text == nil || r.Pages == nil || r.PagesRead == nil || r.Truncated == nil {
		return Text{}, errors.New("the extract service answered text without its parts")
	}
	// A NUL is valid in the contract's JSON but not in Postgres text.
	text := strings.ReplaceAll(*r.Text, "\x00", "")
	return Text{Kind: r.Kind, Method: r.Method, Pages: *r.Pages, PagesRead: *r.PagesRead, Text: text, Truncated: *r.Truncated}, nil
}
