package google

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhananjay6561/kaya/kit/store"
)

// Account is a Google account DJ connected.
type Account struct {
	Email       string
	Scopes      []string
	ConnectedAt time.Time
	// Broken says Google refused the account's token: it must be connected again.
	Broken bool
}

// Has says whether Google granted the account a scope, by either of the names Google uses.
func (a Account) Has(scope string) bool {
	return slices.ContainsFunc(a.Scopes, func(s string) bool { return Scope(s) == Scope(scope) })
}

// Errors the accounts report.
var (
	// ErrUnknownLink is a link that was never made, was used already, or expired.
	ErrUnknownLink = errors.New("this link was used already or has expired")
	// ErrNotConnected is an account that is not connected.
	ErrNotConnected = errors.New("this google account is not connected")
	// ErrBroken is an account whose token Google refuses; it must be connected again.
	ErrBroken = errors.New("this google account must be connected again")
	// ErrNoRefresh is Google giving no refresh token, so the connection would last an hour.
	ErrNoRefresh = errors.New("google gave no lasting access")
	// errGoogle marks a failure talking to Google while finishing a link, as against one of the
	// database.
	errGoogle = errors.New("google could not finish the link")
)

// Options configure Accounts.
type Options struct {
	DB     *store.DB
	OAuth  OAuth
	Sealer *Sealer
	// Scopes are what a link asks for: who the account is, and what the Google tools in use need.
	Scopes []string
	// LinkTTL is how long a link works; zero means 10 minutes.
	LinkTTL time.Duration
	// Now reads the clock; nil means time.Now.
	Now func() time.Time
}

// access is an access token and when it stops working.
type access struct {
	token   string
	expires time.Time
}

// Accounts keeps DJ's connected Google accounts and hands out access tokens for them.
type Accounts struct {
	o Options

	// mu guards the maps only; each account's own lock is held while its token is read, refreshed
	// or replaced, so a slow answer from Google for one account never holds up another.
	mu     sync.Mutex
	cached map[string]access
	locks  map[string]*sync.Mutex
}

// early is how long before an access token expires it is replaced.
const early = time.Minute

// New checks the options and returns Accounts.
func New(o Options) (*Accounts, error) {
	switch {
	case o.DB == nil || o.Sealer == nil:
		return nil, errors.New("google accounts need a database and a token key")
	case o.OAuth.ClientID == "" || o.OAuth.ClientSecret == "" || o.OAuth.RedirectURL == "":
		return nil, errors.New("google accounts need the OAuth client's id, secret and redirect address")
	case len(o.Scopes) == 0:
		return nil, errors.New("google accounts need scopes to ask for")
	}
	if o.LinkTTL == 0 {
		o.LinkTTL = 10 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Accounts{o: o, cached: map[string]access{}, locks: map[string]*sync.Mutex{}}, nil
}

// LinkTTL is how long a link from Begin works.
func (a *Accounts) LinkTTL() time.Duration { return a.o.LinkTTL }

// lock takes the lock of one account and returns its release.
func (a *Accounts) lock(email string) func() {
	a.mu.Lock()
	l, ok := a.locks[email]
	if !ok {
		l = &sync.Mutex{}
		a.locks[email] = l
	}
	a.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (a *Accounts) remember(email string, t Tokens) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cached[email] = access{token: t.Access, expires: a.o.Now().Add(t.Lifetime)}
}

func (a *Accounts) forget(email string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.cached, email)
}

// Refused drops the access token kept for an account after Google refused it, so the next call to
// Token asks for a fresh one, and finds out then if the account's access is gone.
func (a *Accounts) Refused(email string) { a.forget(strings.ToLower(strings.TrimSpace(email))) }

// Begin makes a link for DJ to open: Google asks him which account to connect and what to allow,
// then sends his browser to the callback. Links that expired or were used are cleared first.
func (a *Accounts) Begin(ctx context.Context) (string, error) {
	state, verifier := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	err := a.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM google_links WHERE expires_at < now() OR used_at IS NOT NULL"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO google_links (state, verifier, expires_at) VALUES ($1, $2, now() + make_interval(secs => $3))",
			state, verifier, a.o.LinkTTL.Seconds())
		return err
	})
	if err != nil {
		return "", err
	}
	return a.o.OAuth.AuthURL(state, verifier, a.o.Scopes), nil
}

// spend marks a live link used and returns its verifier, or false when the state names no link
// that can still be used.
func (a *Accounts) spend(ctx context.Context, state string) (string, bool, error) {
	if state == "" {
		return "", false, nil
	}
	var verifier string
	err := a.o.DB.QueryRow(ctx, `UPDATE google_links SET used_at = now()
		WHERE state = $1 AND used_at IS NULL AND expires_at > now() RETURNING verifier`, state).Scan(&verifier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return verifier, err == nil, err
}

// Finish completes a link with the code Google sent: the link is spent, the code is traded for
// tokens, and the account Google names is kept with its refresh token sealed. Connecting an
// account again replaces what was kept for it. The same callback coming again returns the account
// it connected, and nothing is asked of Google.
func (a *Accounts) Finish(ctx context.Context, state, code string) (Account, error) {
	if code == "" {
		return a.finished(ctx, state)
	}
	verifier, live, err := a.spend(ctx, state)
	if err != nil {
		return Account{}, err
	}
	if !live {
		return a.finished(ctx, state)
	}
	tokens, err := a.o.OAuth.Exchange(ctx, code, verifier)
	if err != nil {
		return Account{}, fmt.Errorf("%w: %w", errGoogle, err)
	}
	if tokens.Refresh == "" {
		return Account{}, ErrNoRefresh
	}
	who, err := a.o.OAuth.Identity(ctx, tokens.Access)
	if errors.Is(err, ErrUnverified) {
		return Account{}, err
	}
	if err != nil {
		return Account{}, fmt.Errorf("%w: %w", errGoogle, err)
	}
	sealed, err := a.o.Sealer.Seal(tokens.Refresh, who.Email)
	if err != nil {
		return Account{}, err
	}
	scopes := tokens.Scopes
	if len(scopes) == 0 {
		scopes = a.o.Scopes
	}
	acc := Account{Email: who.Email, Scopes: scopes}
	defer a.lock(who.Email)()
	err = a.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ($1, $2, $3, $4)
			ON CONFLICT (subject) DO UPDATE SET email = EXCLUDED.email, refresh_token = EXCLUDED.refresh_token,
				scopes = EXCLUDED.scopes, updated_at = now(), connected_at = now(), broken_at = NULL
			RETURNING connected_at`, who.Subject, who.Email, sealed, scopes).Scan(&acc.ConnectedAt)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE google_links SET email = $2 WHERE state = $1", state, who.Email)
		return err
	})
	if err != nil {
		return Account{}, err
	}
	a.remember(who.Email, tokens)
	return acc, nil
}

// finished is the account a spent link connected, so the same callback opened or pasted again, or
// run again after a crash, says what happened the first time. Any other spent, expired or unknown
// link gives ErrUnknownLink.
func (a *Accounts) finished(ctx context.Context, state string) (Account, error) {
	acc := Account{}
	err := a.o.DB.QueryRow(ctx, `SELECT g.email, g.scopes, g.connected_at FROM google_links l
		JOIN google_accounts g ON g.email = l.email WHERE l.state = $1`, state).Scan(&acc.Email, &acc.Scopes, &acc.ConnectedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrUnknownLink
	}
	return acc, err
}

// List returns the connected accounts, oldest first.
func (a *Accounts) List(ctx context.Context) ([]Account, error) {
	var out []Account
	err := a.o.DB.InTx(ctx, func(tx pgx.Tx) error {
		// A spent or expired link has no use an hour on, so none lingers until the next login.
		if _, err := tx.Exec(ctx, "DELETE FROM google_links WHERE expires_at < now() - interval '1 hour'"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT email, scopes, connected_at, broken_at IS NOT NULL FROM google_accounts ORDER BY connected_at, id")
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Account, error) {
			var acc Account
			err := row.Scan(&acc.Email, &acc.Scopes, &acc.ConnectedAt, &acc.Broken)
			return acc, err
		})
		return err
	})
	return out, err
}

// Token returns an access token for an account, a fresh one when the last is about to expire.
// When Google refuses the account's refresh token it is marked broken and ErrBroken is returned,
// unless the account was connected again in the meantime.
func (a *Accounts) Token(ctx context.Context, email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	fresh := func() (string, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		t, ok := a.cached[email]
		return t.token, ok && a.o.Now().Before(t.expires.Add(-early))
	}
	if token, ok := fresh(); ok {
		return token, nil
	}
	defer a.lock(email)()
	if token, ok := fresh(); ok {
		return token, nil
	}
	var sealed []byte
	var broken bool
	err := a.o.DB.QueryRow(ctx, "SELECT refresh_token, broken_at IS NOT NULL FROM google_accounts WHERE email = $1", email).Scan(&sealed, &broken)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.forget(email)
		return "", ErrNotConnected
	case err != nil:
		return "", err
	case broken:
		return "", ErrBroken
	}
	refresh, err := a.o.Sealer.Open(sealed, email)
	if err != nil {
		return "", err
	}
	tokens, err := a.o.OAuth.Refresh(ctx, refresh)
	if errors.Is(err, ErrRevoked) {
		a.forget(email)
		// Only the token that was refused is marked: one stored since belongs to a new connection.
		if _, err := a.o.DB.Exec(ctx, `UPDATE google_accounts SET broken_at = now(), updated_at = now()
			WHERE email = $1 AND refresh_token = $2`, email, sealed); err != nil {
			return "", err
		}
		return "", ErrBroken
	}
	if err != nil {
		return "", err
	}
	if tokens.Refresh != "" && tokens.Refresh != refresh {
		resealed, err := a.o.Sealer.Seal(tokens.Refresh, email)
		if err != nil {
			return "", err
		}
		if _, err := a.o.DB.Exec(ctx, `UPDATE google_accounts SET refresh_token = $2, updated_at = now()
			WHERE email = $1 AND refresh_token = $3`, email, resealed, sealed); err != nil {
			return "", err
		}
	}
	a.remember(email, tokens)
	return tokens.Access, nil
}

// Disconnect forgets an account and takes Kaya's access away at Google. It reports whether Google
// confirmed that; when it could not be reached the account is forgotten here all the same, and DJ
// can remove the access in his Google account himself.
func (a *Accounts) Disconnect(ctx context.Context, email string) (Account, bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	defer a.lock(email)()
	acc := Account{Email: email}
	var sealed []byte
	err := a.o.DB.QueryRow(ctx, "DELETE FROM google_accounts WHERE email = $1 RETURNING refresh_token, scopes, connected_at", email).
		Scan(&sealed, &acc.Scopes, &acc.ConnectedAt)
	a.forget(email)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, false, ErrNotConnected
	}
	if err != nil {
		return Account{}, false, err
	}
	refresh, err := a.o.Sealer.Open(sealed, email)
	if err != nil {
		return acc, false, nil
	}
	return acc, a.o.OAuth.Revoke(ctx, refresh) == nil, nil
}

// Find picks the connected account DJ means: the one named, or the only one when none is named.
// It reports false when that does not settle on one.
func Find(all []Account, name string) (Account, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		if len(all) == 1 {
			return all[0], true
		}
		return Account{}, false
	}
	i := slices.IndexFunc(all, func(acc Account) bool { return acc.Email == name })
	if i < 0 {
		return Account{}, false
	}
	return all[i], true
}

// Outcome is how a callback went, in words for DJ.
type Outcome struct {
	Text string
	// Key is set when the callback decided a link, so DJ is told in his chat, once per link and
	// outcome; it is empty for a state that names no link of Kaya's, which tells him nothing.
	Key string
}

// Pasted completes a link from the callback address DJ sent in his chat, for when he opened the
// link on another device and its last page could not load. The address is found anywhere in his
// message. It reports false for a message without one.
func (a *Accounts) Pasted(ctx context.Context, text string) (string, bool, error) {
	fields := strings.Fields(text)
	i := slices.IndexFunc(fields, func(f string) bool { return strings.HasPrefix(f, a.o.OAuth.RedirectURL+"?") })
	if i < 0 {
		return "", false, nil
	}
	u, err := url.Parse(fields[i])
	if err != nil || !u.Query().Has("state") {
		return "", false, nil
	}
	out, err := a.Callback(ctx, u.Query())
	return out.Text, true, err
}

const (
	replyUnknown = "That link was used already or has expired. Ask me for a new one."
	replyDenied  = "Not connected: access was not allowed on Google's screen. Ask me again whenever you want to connect."
)

// Callback finishes a link from what Google sent back. Saying no on Google's screen spends the
// link too. Only a database failure is returned as an error; by then the link may be spent.
func (a *Accounts) Callback(ctx context.Context, q url.Values) (Outcome, error) {
	state := q.Get("state")
	if q.Get("error") != "" {
		_, live, err := a.spend(ctx, state)
		switch {
		case err != nil:
			return Outcome{}, err
		case !live:
			return Outcome{Text: replyUnknown}, nil
		}
		return Outcome{Text: replyDenied, Key: "google:link:" + state + ":denied"}, nil
	}
	acc, err := a.Finish(ctx, state, q.Get("code"))
	failed := func(text string) (Outcome, error) {
		return Outcome{Text: text, Key: "google:link:" + state + ":failed"}, nil
	}
	var refused *Error
	switch {
	case err == nil:
		return Outcome{Text: "Google connected: " + acc.Email, Key: "google:link:" + state + ":connected"}, nil
	case errors.Is(err, ErrUnknownLink):
		return Outcome{Text: replyUnknown}, nil
	case errors.Is(err, ErrNoRefresh):
		return failed("Google gave no lasting access, so nothing was connected. Ask me for a new link and try again.")
	case errors.Is(err, ErrUnverified):
		return failed("Google has not verified that account's address, so I did not connect it.")
	case errors.As(err, &refused):
		return failed(fmt.Sprintf("Google refused to finish connecting (%s). Ask me for a new link and try again.", refused.Code))
	case errors.Is(err, errGoogle) && ctx.Err() == nil:
		return failed("I could not reach Google to finish connecting. Ask me for a new link and try again.")
	default:
		return Outcome{}, err
	}
}
