package google

import (
	"bytes"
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

// api calls one of Google's APIs as a connected account.
type api struct {
	tokens TokenSource
	// http is the client used; nil means one with a 15 second timeout.
	http *http.Client
	// name is the API in words, for errors.
	name string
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
	for attempt := 0; ; attempt++ {
		token, err := a.tokens.Token(ctx, email)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(sent))
		if err != nil {
			return errors.New("could not build the request to " + a.name)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := a.client().Do(req)
		if err != nil {
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				err = urlErr.Err
			}
			return fmt.Errorf("could not reach %s: %w", a.name, err)
		}
		answer, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
		_ = res.Body.Close()
		if err != nil {
			return fmt.Errorf("could not read the answer of %s: %w", a.name, err)
		}
		switch {
		case res.StatusCode == http.StatusUnauthorized && attempt == 0:
			a.tokens.Refused(email)
			continue
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden && scopeRefused(answer):
			return ErrNoAccess
		case res.StatusCode/100 != 2:
			return &Error{Status: res.StatusCode, Code: apiReason(answer)}
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(answer, out); err != nil {
			return errors.New("the answer of " + a.name + " was not valid JSON")
		}
		return nil
	}
}
