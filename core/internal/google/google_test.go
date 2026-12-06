package google

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	email    string
	verified bool
	revoked  bool
	refused  string
	issued   int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, refresh: "refresh-1", email: "Dev@Example.com", verified: true}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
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
			out := map[string]any{"access_token": "access-" + strconv.Itoa(f.issued), "expires_in": 3600, "scope": "openid email"}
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
		_ = json.NewEncoder(w).Encode(map[string]any{"email": f.email, "email_verified": f.verified})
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
		q.Get("prompt") != "consent select_account" || q.Get("code_challenge_method") != "S256" || q.Get("include_granted_scopes") != "true" {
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
	if err != nil || acc.Email != "dev@example.com" || len(acc.Scopes) != 2 {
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
	if _, err := r.a.Finish(bg, r.link(), "good-code"); err == nil {
		t.Fatal("an unverified address was accepted")
	}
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

func TestPastedFinishesOnlyTheCallbackAddress(t *testing.T) {
	r := newRig(t)
	for _, other := range []string{
		"connect google", "https://example.com/google/callback?state=x&code=y",
		"see http://127.0.0.1:3000/google/callback?state=x&code=y", "http://127.0.0.1:3000/google/callback",
	} {
		if _, handled, err := r.a.Pasted(bg, other); handled || err != nil {
			t.Fatalf("%q was taken for a callback: %v", other, err)
		}
	}
	state := r.link()
	reply, handled, err := r.a.Pasted(bg, "  http://127.0.0.1:3000/google/callback?state="+state+"&code=good-code&scope=email+openid \n")
	if !handled || err != nil || reply != "Google connected: dev@example.com" {
		t.Fatalf("got %q, %v, %v", reply, handled, err)
	}
	reply, handled, _ = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+state+"&code=good-code")
	if !handled || reply != "Google connected: dev@example.com" {
		t.Fatalf("a second paste: %q", reply)
	}
	reply, _, _ = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+strings.Repeat("x", 52)+"&code=good-code")
	if !strings.Contains(reply, "used already or has expired") {
		t.Fatalf("an unknown link: %q", reply)
	}
	reply, _, _ = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+r.link()+"&error=access_denied")
	if !strings.Contains(reply, "not allowed") {
		t.Fatalf("denied: %q", reply)
	}
	r.google.refused = "invalid_client"
	reply, _, err = r.a.Pasted(bg, "http://127.0.0.1:3000/google/callback?state="+r.link()+"&code=good-code")
	if err != nil || !strings.Contains(reply, "invalid_client") || strings.Contains(reply, "good-code") {
		t.Fatalf("refused: %q, %v", reply, err)
	}
}

func TestHandlerFinishesTheLinkShowsAPageAndTellsDJOnce(t *testing.T) {
	r := newRig(t)
	var told []string
	h := r.a.Handler(slog.New(slog.DiscardHandler), func(_ context.Context, key, text string) error {
		told = append(told, key+" "+text)
		return nil
	})
	state := r.link()
	get := func(target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		return w
	}
	w := get("/google/callback?state=" + state + "&code=good-code")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Google connected: dev@example.com") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(told) != 1 || told[0] != "google:link:"+state+" Google connected: dev@example.com" {
		t.Fatalf("told %q", told)
	}
	if w := get("/google/callback?state=" + state + "&code=good-code"); !strings.Contains(w.Body.String(), "Google connected: dev@example.com") ||
		len(told) != 2 || told[1] != told[0] {
		t.Fatalf("a reload should say the same under the same key: %s, told %q", w.Body.String(), told)
	}
	r.google.email = `<script>alert(1)</script>@example.com`
	if w := get("/google/callback?state=" + r.link() + "&code=good-code"); strings.Contains(w.Body.String(), "<script>") {
		t.Fatalf("the page did not escape what google sent: %s", w.Body.String())
	}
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
