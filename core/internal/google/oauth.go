package google

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Endpoints are the addresses of Google's OAuth service.
type Endpoints struct{ Auth, Token, Revoke, UserInfo string }

// Live is Google's own endpoints.
var Live = Endpoints{ //nolint:gosec // addresses, not credentials
	Auth:     "https://accounts.google.com/o/oauth2/v2/auth",
	Token:    "https://oauth2.googleapis.com/token",
	Revoke:   "https://oauth2.googleapis.com/revoke",
	UserInfo: "https://openidconnect.googleapis.com/v1/userinfo",
}

// OAuth talks to Google's OAuth service as the client DJ made in his Google Cloud project.
type OAuth struct {
	ClientID     string
	ClientSecret string
	// RedirectURL is where Google sends DJ's browser after he decides: core's own callback.
	RedirectURL string
	Endpoints   Endpoints
	// HTTP is the client used; nil means one with a 15 second timeout.
	HTTP *http.Client
}

// Tokens are what Google gives for a code or a refresh token.
type Tokens struct {
	Access  string
	Refresh string
	// Lifetime is how long the access token works from when it was given.
	Lifetime time.Duration
	// Scopes are what Google granted, by the names in Scope.
	Scopes []string
}

// Identity is which Google account a token belongs to.
type Identity struct {
	// Subject is Google's own id for the account, which outlives a change of address.
	Subject string
	Email   string
}

// scopeNames are the short names of scopes Google reports by their full address.
var scopeNames = map[string]string{
	"https://www.googleapis.com/auth/userinfo.email":   "email",
	"https://www.googleapis.com/auth/userinfo.profile": "profile",
}

// Scope is a scope by one name, whichever way Google wrote it.
func Scope(s string) string {
	if short, ok := scopeNames[s]; ok {
		return short
	}
	return s
}

// ErrRevoked is Google refusing a refresh token for good: DJ removed Kaya's access, or it expired.
var ErrRevoked = errors.New("google no longer accepts this account's token")

// ErrUnverified is an account whose address Google has not verified, or did not name.
var ErrUnverified = errors.New("google did not name a verified account")

// Error is a failure Google reported, by its OAuth error code. It never holds a code or a token.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return fmt.Sprintf("google refused: %s (HTTP %d)", e.Code, e.Status) }

func (o OAuth) client() *http.Client {
	if o.HTTP != nil {
		c := *o.HTTP
		c.CheckRedirect = noRedirect
		return &c
	}
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
}

// noRedirect keeps a request to Google from being sent on anywhere else: a redirect would carry
// its body, with the client secret or a token, to the new address.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Challenge is the PKCE challenge for a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthURL is the link DJ opens to pick an account and allow scopes. It always asks for consent
// and offline access, so Google gives a refresh token every time, and it asks for these scopes
// only: what an account allowed in an earlier login is not carried into the new token.
func (o OAuth) AuthURL(state, verifier string, scopes []string) string {
	q := url.Values{
		"client_id":             {o.ClientID},
		"redirect_uri":          {o.RedirectURL},
		"response_type":         {"code"},
		"scope":                 {strings.Join(scopes, " ")},
		"state":                 {state},
		"code_challenge":        {Challenge(verifier)},
		"code_challenge_method": {"S256"},
		"access_type":           {"offline"},
		"prompt":                {"consent select_account"},
	}
	return o.Endpoints.Auth + "?" + q.Encode()
}

func (o OAuth) post(ctx context.Context, endpoint string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return o.do(req, out)
}

// do sends req and reads a JSON answer into out. An error never carries the request, whose form
// holds codes and tokens.
func (o OAuth) do(req *http.Request, out any) error {
	res, err := o.client().Do(req) //nolint:gosec // the address is one of the configured endpoints
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("could not reach google: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("could not read google's answer: %w", err)
	}
	if res.StatusCode/100 != 2 {
		var failed struct {
			Error json.RawMessage `json:"error"`
		}
		code := "unknown"
		if json.Unmarshal(body, &failed) == nil {
			var s string
			if json.Unmarshal(failed.Error, &s) == nil && s != "" {
				code = s
			}
		}
		return &Error{Status: res.StatusCode, Code: code}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("google's answer was not valid JSON")
	}
	return nil
}

type tokenAnswer struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
	Scope   string `json:"scope"`
}

func (t tokenAnswer) tokens() (Tokens, error) {
	if t.Access == "" || t.Expires <= 0 {
		return Tokens{}, errors.New("google's answer held no access token")
	}
	scopes := strings.Fields(t.Scope)
	for i, s := range scopes {
		scopes[i] = Scope(s)
	}
	return Tokens{Access: t.Access, Refresh: t.Refresh, Lifetime: time.Duration(t.Expires) * time.Second, Scopes: scopes}, nil
}

// Exchange trades the code Google sent to the callback for tokens.
func (o OAuth) Exchange(ctx context.Context, code, verifier string) (Tokens, error) {
	var t tokenAnswer
	err := o.post(ctx, o.Endpoints.Token, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {o.ClientID}, "client_secret": {o.ClientSecret}, "redirect_uri": {o.RedirectURL},
	}, &t)
	if err != nil {
		return Tokens{}, err
	}
	return t.tokens()
}

// Refresh gets a new access token. It returns ErrRevoked when Google refuses the refresh token.
func (o OAuth) Refresh(ctx context.Context, refresh string) (Tokens, error) {
	var t tokenAnswer
	err := o.post(ctx, o.Endpoints.Token, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh},
		"client_id": {o.ClientID}, "client_secret": {o.ClientSecret},
	}, &t)
	var failed *Error
	if errors.As(err, &failed) && failed.Code == "invalid_grant" {
		return Tokens{}, ErrRevoked
	}
	if err != nil {
		return Tokens{}, err
	}
	return t.tokens()
}

// Revoke takes Kaya's access away at Google. A token Google no longer knows counts as revoked.
func (o OAuth) Revoke(ctx context.Context, token string) error {
	err := o.post(ctx, o.Endpoints.Revoke, url.Values{"token": {token}}, nil)
	var failed *Error
	if errors.As(err, &failed) && failed.Code == "invalid_token" {
		return nil
	}
	return err
}

// Identity is the account an access token belongs to. It returns ErrUnverified unless Google
// names the account and has verified its address.
func (o OAuth) Identity(ctx context.Context, access string) (Identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.Endpoints.UserInfo, nil)
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	var info struct {
		Subject  string `json:"sub"`
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if err := o.do(req, &info); err != nil {
		return Identity{}, err
	}
	id := Identity{Subject: strings.TrimSpace(info.Subject), Email: strings.ToLower(strings.TrimSpace(info.Email))}
	if id.Subject == "" || id.Email == "" || !info.Verified {
		return Identity{}, ErrUnverified
	}
	return id, nil
}
