package google

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// maxAnswer is the most of an answer from a Google API that is read.
const maxAnswer = 4 << 20

// ErrTooLarge is an answer longer than is read.
var ErrTooLarge = errors.New("the answer from Google was too large to read")

// api calls one of Google's APIs as a connected account.
type api struct {
	tokens TokenSource
	// http is the client used; nil means one with a 15 second timeout.
	http *http.Client
	// name is the API in words, for errors.
	name string
	// limit is the most of an answer read; 0 means maxAnswer.
	limit int64
}

// client is the HTTP client, which never follows a redirect: one would carry the request, with
// its token, to another address.
func (a api) client() *http.Client {
	if a.http != nil {
		given := *a.http
		given.CheckRedirect = noRedirect
		return &given
	}
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
}

// call sends one request as the account and reads a JSON answer into out. A token Google refuses
// is replaced once; a refusal for want of permission is ErrNoAccess. An error never carries the
// address asked, whose query can hold what was searched for.
func (a api) call(ctx context.Context, email, method, target string, query url.Values, body, out any) error {
	var sent []byte
	if body != nil {
		var err error
		if sent, err = json.Marshal(body); err != nil {
			return err
		}
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var header http.Header
	if body != nil {
		header = http.Header{"Content-Type": {"application/json"}}
	}
	_, answer, err := a.send(ctx, email, method, target, header, sent)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return errors.New("the answer of " + a.name + " was not valid JSON")
	}
	return nil
}

// send sends one request as the account and returns the headers and the body of a good answer.
func (a api) send(ctx context.Context, email, method, target string, header http.Header, body []byte) (http.Header, []byte, error) {
	for attempt := 0; ; attempt++ {
		token, err := a.tokens.Token(ctx, email)
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			return nil, nil, errors.New("could not build the request to " + a.name)
		}
		for name, values := range header {
			req.Header[name] = values
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := a.client().Do(req)
		if err != nil {
			return nil, nil, a.unreached(err)
		}
		limit := cmp.Or(a.limit, maxAnswer)
		answer, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		_ = res.Body.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("could not read the answer of %s: %w", a.name, err)
		}
		if int64(len(answer)) > limit {
			return nil, nil, ErrTooLarge
		}
		if res.StatusCode == http.StatusUnauthorized && attempt == 0 {
			a.tokens.Refused(email)
			continue
		}
		if err := refusal(res.StatusCode, answer); err != nil {
			return nil, nil, err
		}
		return res.Header, answer, nil
	}
}

// unreached is a request that got no answer, without the address asked.
func (a api) unreached(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("could not reach %s: %w", a.name, err)
}

// refusal is the error an answer's status stands for; nil for a good one.
func refusal(status int, answer []byte) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden && scopeRefused(answer):
		return ErrNoAccess
	case status/100 != 2:
		return &Error{Status: status, Code: apiReason(answer)}
	}
	return nil
}
