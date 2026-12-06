package google

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/kit/store"
	"github.com/dhananjay6561/kaya/kit/testdb"
)

var bg = context.Background()

// fake is Google's OAuth service: it hands out tokens for the code "good-code", and records what
// it was sent.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	forms    []url.Values
	refresh  string
	subject  string
	email    string
	verified bool
	// onRefresh runs while a refresh is being answered.
	onRefresh func()
	revoked   bool
	refused   string
	issued    int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, refresh: "refresh-1", subject: "sub-1", email: "Dev@Example.com", verified: true}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") == "refresh_token" && f.onRefresh != nil {
			f.onRefresh()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.forms = append(f.forms, r.PostForm)
		fail := func(code string) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
		}
		switch {
		case f.refused != "":
			fail(f.refused)
		case r.PostForm.Get("grant_type") == "authorization_code" && r.PostForm.Get("code") != "good-code":
			fail("invalid_grant")
		case r.PostForm.Get("grant_type") == "refresh_token" && (f.revoked || r.PostForm.Get("refresh_token") != f.refresh):
			fail("invalid_grant")
		default:
			f.issued++
			out := map[string]any{"access_token": "access-" + strconv.Itoa(f.issued), "expires_in": 3600, "scope": "openid https://www.googleapis.com/auth/userinfo.email"}
			if r.PostForm.Get("grant_type") == "authorization_code" && f.refresh != "" {
				out["refresh_token"] = f.refresh
			}
			_ = json.NewEncoder(w).Encode(out)
		}
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer access-") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": f.subject, "email": f.email, "email_verified": f.verified})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.forms = append(f.forms, r.PostForm)
		f.revoked = true
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) last() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forms[len(f.forms)-1]
}

type rig struct {
	t      *testing.T
	admin  *store.DB
	google *fake
	a      *Accounts
	now    time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	core, admin := testdb.MigratedPair(t, "kaya_core")
	f := newFake(t)
	sealer, err := NewSealer([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, admin: admin, google: f, now: time.Now()}
	r.a, err = New(Options{
		DB: core, Sealer: sealer, Scopes: []string{"openid", "email"}, Now: func() time.Time { return r.now },
		OAuth: OAuth{
			ClientID: "client-id", ClientSecret: "client-secret", RedirectURL: "http://127.0.0.1:3000/google/callback",
			Endpoints: Endpoints{Auth: "https://accounts.example/auth", Token: f.srv.URL + "/token", Revoke: f.srv.URL + "/revoke", UserInfo: f.srv.URL + "/userinfo"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// link makes a link and returns its state.
func (r *rig) link() string {
	r.t.Helper()
	raw, err := r.a.Begin(bg)
	if err != nil {
		r.t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		r.t.Fatal(err)
	}
	return u.Query().Get("state")
}

func (r *rig) count(sql string) int {
	r.t.Helper()
	var n int
	if err := r.admin.QueryRow(bg, sql).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestBeginMakesALinkThatAsksGoogleForConsentWithPKCE(t *testing.T) {
	r := newRig(t)
	raw, err := r.a.Begin(bg)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	q := u.Query()
	if u.Host != "accounts.example" || q.Get("client_id") != "client-id" || q.Get("redirect_uri") != "http://127.0.0.1:3000/google/callback" ||
		q.Get("response_type") != "code" || q.Get("scope") != "openid email" || q.Get("access_type") != "offline" ||
		q.Get("prompt") != "consent select_account" || q.Get("code_challenge_method") != "S256" || q.Has("include_granted_scopes") {
		t.Fatalf("link %s", raw)
	}
	var verifier string
	if err := r.admin.QueryRow(bg, "SELECT verifier FROM google_links WHERE state = $1", q.Get("state")).Scan(&verifier); err != nil {
		t.Fatal(err)
	}
	if q.Get("code_challenge") != Challenge(verifier) || strings.Contains(raw, verifier) || strings.Contains(raw, "client-secret") {
		t.Fatalf("the link must carry the challenge and never the verifier or the secret: %s", raw)
	}
}

func TestFinishKeepsTheAccountGoogleNamesWithItsTokenSealed(t *testing.T) {
	r := newRig(t)
	state := r.link()
	acc, err := r.a.Finish(bg, state, "good-code")
	if err != nil || acc.Email != "dev@example.com" || len(acc.Scopes) != 2 || !acc.Has("email") ||
		!acc.Has("https://www.googleapis.com/auth/userinfo.email") || acc.Has("https://www.googleapis.com/auth/calendar.readonly") {
		t.Fatalf("got %+v, %v", acc, err)
	}
	sent := r.google.forms[0]
	if sent.Get("code_verifier") == "" || sent.Get("client_secret") != "client-secret" || sent.Get("redirect_uri") == "" {
		t.Fatalf("exchange sent %v", sent)
	}
	var sealed []byte
	if err := r.admin.QueryRow(bg, "SELECT refresh_token FROM google_accounts WHERE email = 'dev@example.com'").Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "refresh-1") {
		t.Fatal("the refresh token is stored in the clear")
	}
	if plain, err := r.a.o.Sealer.Open(sealed, "dev@example.com"); err != nil || plain != "refresh-1" {
		t.Fatalf("open: %q, %v", plain, err)
	}
	if _, err := r.a.o.Sealer.Open(sealed, "other@example.com"); err == nil {
		t.Fatal("a sealed token opened for another account")
	}
	asked := len(r.google.forms)
	if again, err := r.a.Finish(bg, state, "another-code"); err != nil || again.Email != "dev@example.com" || len(r.google.forms) != asked {
		t.Fatalf("the same callback again should say what it connected and ask google nothing: %+v, %v", again, err)
	}
	if _, _, err := r.a.Disconnect(bg, "dev@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.Finish(bg, state, "good-code"); !errors.Is(err, ErrUnknownLink) {
		t.Fatalf("a spent link connected the account again after it was disconnected: %v", err)
	}
}

func TestFinishRefusesLinksThatExpiredOrWereNeverMade(t *testing.T) {
	r := newRig(t)
	state := r.link()
	if _, err := r.admin.Exec(bg, "UPDATE google_links SET created_at = now() - interval '20 minutes', expires_at = now() - interval '10 minutes'"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{state, strings.Repeat("x", 52), ""} {
		if _, err := r.a.Finish(bg, s, "good-code"); !errors.Is(err, ErrUnknownLink) {
			t.Fatalf("state %q: %v", s, err)
		}
	}
	r.link()
	if n := r.count("SELECT count(*) FROM google_links"); n != 1 {
		t.Fatalf("%d links kept; the expired one should be cleared", n)
	}
	if n := r.count("SELECT count(*) FROM google_accounts"); n != 0 {
		t.Fatalf("%d accounts", n)
	}
}

func TestFinishKeepsNothingWithoutARefreshTokenOrAVerifiedAddress(t *testing.T) {
	r := newRig(t)
	r.google.refresh = ""
	if _, err := r.a.Finish(bg, r.link(), "good-code"); !errors.Is(err, ErrNoRefresh) {
		t.Fatalf("no refresh token: %v", err)
	}
	r.google.refresh, r.google.verified = "refresh-1", false
	if _, err := r.a.Finish(bg, r.link(), "good-code"); !errors.Is(err, ErrUnverified) {
		t.Fatalf("an unverified address: %v", err)
	}
	r.google.verified = true
	if _, err := r.a.Finish(bg, r.link(), "bad-code"); err == nil {
		t.Fatal("a bad code was accepted")
	}
	if n := r.count("SELECT count(*) FROM google_accounts"); n != 0 {
		t.Fatalf("%d accounts", n)
	}
}

func TestTokenIsReusedUntilItIsAboutToExpireThenRefreshed(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	first, err := r.a.Token(bg, "Dev@Example.com ")
	if err != nil || first != "access-1" {
		t.Fatalf("got %q, %v", first, err)
	}
	r.now = r.now.Add(58 * time.Minute)
	if again, _ := r.a.Token(bg, "dev@example.com"); again != "access-1" {
		t.Fatalf("refreshed too early: %q", again)
	}
	r.now = r.now.Add(90 * time.Second)
	fresh, err := r.a.Token(bg, "dev@example.com")
	if err != nil || fresh != "access-2" || r.google.last().Get("refresh_token") != "refresh-1" {
		t.Fatalf("got %q, %v, sent %v", fresh, err, r.google.last())
	}
}

func TestTokenSurvivesARestart(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(r.a.o)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := restarted.Token(bg, "dev@example.com"); err != nil || token != "access-2" {
		t.Fatalf("got %q, %v", token, err)
	}
}

func TestTokenMarksAnAccountBrokenWhenGoogleRefusesItAndConnectingAgainMendsIt(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	r.google.revoked = true
	r.now = r.now.Add(2 * time.Hour)
	if _, err := r.a.Token(bg, "dev@example.com"); !errors.Is(err, ErrBroken) {
		t.Fatalf("err %v", err)
	}
	asked := len(r.google.forms)
	if _, err := r.a.Token(bg, "dev@example.com"); !errors.Is(err, ErrBroken) || len(r.google.forms) != asked {
		t.Fatalf("a broken account asked google again: %v", err)
	}
	if all, _ := r.a.List(bg); len(all) != 1 || !all[0].Broken {
		t.Fatalf("list %+v", all)
	}
	r.google.revoked = false
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	if all, _ := r.a.List(bg); len(all) != 1 || all[0].Broken {
		t.Fatalf("list after connecting again %+v", all)
	}
	if _, err := r.a.Token(bg, "nobody@example.com"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err %v", err)
	}
}

func TestTokenKeepsTheAccountWhenGoogleIsOnlyUnreachable(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	r.google.refused = "temporarily_unavailable"
	r.now = r.now.Add(2 * time.Hour)
	if _, err := r.a.Token(bg, "dev@example.com"); err == nil || errors.Is(err, ErrBroken) {
		t.Fatalf("err %v", err)
	}
	if all, _ := r.a.List(bg); all[0].Broken {
		t.Fatal("an outage marked the account broken")
	}
}

func TestDisconnectForgetsTheAccountAndRevokesItAtGoogle(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	acc, revoked, err := r.a.Disconnect(bg, "dev@example.com")
	if err != nil || !revoked || acc.Email != "dev@example.com" || r.google.last().Get("token") != "refresh-1" {
		t.Fatalf("got %+v, %v, %v", acc, revoked, err)
	}
	if _, err := r.a.Token(bg, "dev@example.com"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("a token after disconnecting: %v", err)
	}
	if _, _, err := r.a.Disconnect(bg, "dev@example.com"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err %v", err)
	}
}

func TestAnAccountKeepsItsRowWhenItsAddressChanges(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	r.google.email = "renamed@example.com"
	acc, err := r.a.Finish(bg, r.link(), "good-code")
	if err != nil || acc.Email != "renamed@example.com" {
		t.Fatalf("got %+v, %v", acc, err)
	}
	if all, _ := r.a.List(bg); len(all) != 1 || all[0].Email != "renamed@example.com" {
		t.Fatalf("list %+v", all)
	}
	if _, err := r.a.Token(bg, "renamed@example.com"); err != nil {
		t.Fatalf("the token did not open under the new address: %v", err)
	}
}

func TestARefusedRefreshNeverBreaksAConnectionMadeMeanwhile(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	other, err := r.a.o.Sealer.Seal("refresh-2", "dev@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r.google.revoked = true
	r.google.onRefresh = func() {
		if _, err := r.admin.Exec(bg, "UPDATE google_accounts SET refresh_token = $1", other); err != nil {
			t.Error(err)
		}
	}
	r.now = r.now.Add(2 * time.Hour)
	if _, err := r.a.Token(bg, "dev@example.com"); !errors.Is(err, ErrBroken) {
		t.Fatalf("err %v", err)
	}
	if all, _ := r.a.List(bg); len(all) != 1 || all[0].Broken {
		t.Fatalf("the token another process stored meanwhile was marked broken: %+v", all)
	}
}

func TestOneAccountsSlowRefreshNeverHoldsUpAnother(t *testing.T) {
	r := newRig(t)
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	r.google.subject, r.google.email = "sub-2", "second@example.com"
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err != nil {
		t.Fatal(err)
	}
	hold, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.google.onRefresh = func() {
		once.Do(func() {
			close(entered)
			<-hold
		})
	}
	r.a.forget("dev@example.com")
	done := make(chan error, 1)
	go func() {
		_, err := r.a.Token(bg, "dev@example.com")
		done <- err
	}()
	<-entered
	if token, err := r.a.Token(bg, "second@example.com"); err != nil || token == "" {
		t.Fatalf("the second account waited on the first: %q, %v", token, err)
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPastedFindsTheCallbackAddressAnywhereInAMessage(t *testing.T) {
	r := newRig(t)
	for _, other := range []string{
		"connect google", "https://example.com/google/callback?state=x&code=y",
		"http://127.0.0.1:3000/google/callback", "http://127.0.0.1:3000/google/callbackx?state=x&code=y",
	} {
		if _, handled, err := r.a.Pasted(bg, other); handled || err != nil {
			t.Fatalf("%q was taken for a callback: %v", other, err)
		}
	}
	state := r.link()
	reply, handled, err := r.a.Pasted(bg, "ye lo\nhttp://127.0.0.1:3000/google/callback?state="+state+"&code=good-code&scope=email+openid  ho gaya?")
	if !handled || err != nil || reply != "Google connected: dev@example.com" {
		t.Fatalf("got %q, %v, %v", reply, handled, err)
	}
	reply, handled, _ = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+state+"&code=good-code")
	if !handled || reply != "Google connected: dev@example.com" {
		t.Fatalf("a second paste: %q", reply)
	}
	reply, handled, _ = r.a.Pasted(bg, "see http://127.0.0.1:3000/google/callback?state="+strings.Repeat("x", 52)+"&code=good-code")
	if !handled || !strings.Contains(reply, "used already or has expired") {
		t.Fatalf("an unknown link must be answered in code too: %q, %v", reply, handled)
	}
	r.google.refused = "invalid_client"
	reply, _, err = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+r.link()+"&code=good-code")
	if err != nil || !strings.Contains(reply, "invalid_client") || strings.Contains(reply, "good-code") {
		t.Fatalf("refused: %q, %v", reply, err)
	}
}

func TestCallbackTellsDJOnlyAboutLinksItDecidedAndByOutcome(t *testing.T) {
	r := newRig(t)
	q := func(pairs ...string) url.Values {
		v := url.Values{}
		for pair := range slices.Chunk(pairs, 2) {
			v.Set(pair[0], pair[1])
		}
		return v
	}
	for _, made := range []url.Values{q("state", strings.Repeat("x", 52), "code", "c"), q("state", strings.Repeat("y", 52), "error", "access_denied"), q("error", "x"), q()} {
		if out, err := r.a.Callback(bg, made); err != nil || out.Key != "" || !strings.Contains(out.Text, "used already or has expired") {
			t.Fatalf("a made-up callback %v: %+v, %v", made, out, err)
		}
	}
	state := r.link()
	denied, err := r.a.Callback(bg, q("state", state, "error", "access_denied"))
	if err != nil || denied.Key != "google:link:"+state+":denied" || !strings.Contains(denied.Text, "not allowed") {
		t.Fatalf("denied: %+v, %v", denied, err)
	}
	if out, _ := r.a.Callback(bg, q("state", state, "code", "good-code")); out.Key != "" || r.count("SELECT count(*) FROM google_accounts") != 0 {
		t.Fatalf("a link he said no to still connected: %+v", out)
	}
	state = r.link()
	ok, err := r.a.Callback(bg, q("state", state, "code", "good-code"))
	if err != nil || ok.Key != "google:link:"+state+":connected" || ok.Text != "Google connected: dev@example.com" {
		t.Fatalf("connected: %+v, %v", ok, err)
	}
	if again, _ := r.a.Callback(bg, q("state", state, "code", "good-code")); again != ok {
		t.Fatalf("the same callback again should say the same under the same key: %+v", again)
	}
	r.google.verified = false
	state = r.link()
	if out, _ := r.a.Callback(bg, q("state", state, "code", "good-code")); out.Key != "google:link:"+state+":failed" || !strings.Contains(out.Text, "not verified") {
		t.Fatalf("unverified: %+v", out)
	}
}

func TestTwoCallbacksForOneLinkConnectOnceAndNeverSayItFailed(t *testing.T) {
	r := newRig(t)
	state := r.link()
	outs := make(chan Outcome, 2)
	for range 2 {
		go func() {
			out, err := r.a.Callback(bg, url.Values{"state": {state}, "code": {"good-code"}})
			if err != nil {
				t.Error(err)
			}
			outs <- out
		}()
	}
	connected := 0
	for range 2 {
		out := <-outs
		switch out.Key {
		case "google:link:" + state + ":connected":
			connected++
		case "":
		default:
			t.Fatalf("the loser told DJ something: %+v", out)
		}
	}
	exchanges := 0
	for _, f := range r.google.forms {
		if f.Get("grant_type") == "authorization_code" {
			exchanges++
		}
	}
	if connected < 1 || exchanges != 1 {
		t.Fatalf("connected said %d times, google asked %d times", connected, exchanges)
	}
}

// told collects what the handler tells DJ, refusing a key used before with other words as the
// channel does.
type told struct {
	mu   sync.Mutex
	seen map[string]string
	got  chan string
	wait time.Duration
}

func (n *told) notify(_ context.Context, key, text string) error {
	time.Sleep(n.wait)
	n.mu.Lock()
	defer n.mu.Unlock()
	if was, ok := n.seen[key]; ok && was != text {
		return errors.New("the key was used for another message")
	}
	n.seen[key] = text
	n.got <- key + " " + text
	return nil
}

func (n *told) next(t *testing.T) string {
	t.Helper()
	select {
	case s := <-n.got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("DJ was not told")
		return ""
	}
}

func (n *told) nothing(t *testing.T) {
	t.Helper()
	select {
	case s := <-n.got:
		t.Fatalf("DJ was told %q", s)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestHandlerShowsThePageFirstAndTellsDJApart(t *testing.T) {
	r := newRig(t)
	n := &told{seen: map[string]string{}, got: make(chan string, 8), wait: 300 * time.Millisecond}
	h := r.a.Handler(slog.New(slog.DiscardHandler), n.notify)
	get := func(target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		return w
	}
	state := r.link()
	if w := get("/google/callback?error=access_denied&state=" + state); !strings.Contains(w.Body.String(), "not allowed") {
		t.Fatalf("denied page: %s", w.Body.String())
	}
	if got := n.next(t); got != "google:link:"+state+":denied "+replyDenied {
		t.Fatalf("told %q", got)
	}
	state = r.link()
	start := time.Now()
	w := get("/google/callback?state=" + state + "&code=good-code")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Google connected: dev@example.com") || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("the page waited %s for the chat message", time.Since(start))
	}
	if got := n.next(t); got != "google:link:"+state+":connected Google connected: dev@example.com" {
		t.Fatalf("told %q", got)
	}
	if w := get("/google/callback?state=" + state + "&code=good-code"); !strings.Contains(w.Body.String(), "Google connected: dev@example.com") {
		t.Fatalf("reload: %s", w.Body.String())
	}
	if got := n.next(t); got != "google:link:"+state+":connected Google connected: dev@example.com" {
		t.Fatalf("a reload told %q", got)
	}
	get("/google/callback?state=" + strings.Repeat("z", 52) + "&code=whatever")
	get("/google/callback?error=x&state=" + strings.Repeat("z", 52))
	n.nothing(t)
	r.google.email = `<script>alert(1)</script>@example.com`
	r.google.subject = "sub-9"
	if w := get("/google/callback?state=" + r.link() + "&code=good-code"); strings.Contains(w.Body.String(), "<script>") {
		t.Fatalf("the page did not escape what google sent: %s", w.Body.String())
	}
	n.next(t)
	post := httptest.NewRecorder()
	h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/google/callback", nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST got %d", post.Code)
	}
}

func TestFindSettlesOnOneAccount(t *testing.T) {
	all := []Account{{Email: "a@example.com"}, {Email: "b@example.com"}}
	if acc, ok := Find(all, " B@example.com"); !ok || acc.Email != "b@example.com" {
		t.Fatalf("got %+v, %v", acc, ok)
	}
	if _, ok := Find(all, ""); ok {
		t.Fatal("two accounts and no name settled on one")
	}
	if acc, ok := Find(all[:1], ""); !ok || acc.Email != "a@example.com" {
		t.Fatalf("got %+v, %v", acc, ok)
	}
	if _, ok := Find(all, "c@example.com"); ok {
		t.Fatal("found an account that is not connected")
	}
}

func TestSealerNeedsA32ByteKeyAndNeverRepeatsANonce(t *testing.T) {
	if _, err := NewSealer([]byte("short")); err == nil {
		t.Fatal("a short key was accepted")
	}
	s, _ := NewSealer([]byte(strings.Repeat("k", 32)))
	one, _ := s.Seal("secret", "a@example.com")
	two, _ := s.Seal("secret", "a@example.com")
	if string(one) == string(two) {
		t.Fatal("two seals of the same token are equal")
	}
	if _, err := s.Open(one[:5], "a@example.com"); err == nil {
		t.Fatal("a cut token opened")
	}
}

func TestGoogleIsNeverFollowedToAnotherAddress(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request with the client secret was sent on to %s", r.URL.Path)
	}))
	defer elsewhere.Close()
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer moved.Close()
	o := OAuth{ClientID: "id", ClientSecret: "secret", RedirectURL: "http://127.0.0.1:3000/google/callback", Endpoints: Endpoints{Token: moved.URL, Revoke: moved.URL, UserInfo: moved.URL}}
	if _, err := o.Exchange(bg, "code", "verifier"); err == nil {
		t.Fatal("a redirected exchange was taken for an answer")
	}
	if _, err := o.Refresh(bg, "refresh"); err == nil || errors.Is(err, ErrRevoked) {
		t.Fatalf("a redirected refresh: %v", err)
	}
}

func TestOldLinksAreClearedWithoutWaitingForTheNextLogin(t *testing.T) {
	r := newRig(t)
	spent := r.link()
	if _, err := r.a.Finish(bg, spent, "good-code"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.List(bg); err != nil || r.count("SELECT count(*) FROM google_links") != 1 {
		t.Fatalf("a link spent a moment ago must stay, so its callback can come again: %v", err)
	}
	if _, err := r.admin.Exec(bg, "UPDATE google_links SET created_at = now() - interval '3 hours', expires_at = now() - interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.List(bg); err != nil || r.count("SELECT count(*) FROM google_links") != 0 {
		t.Fatalf("an old link was kept: %v", err)
	}
}
