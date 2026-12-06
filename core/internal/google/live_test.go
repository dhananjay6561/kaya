//go:build live

package google

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/dhananjay6561/kaya/kit/store"
)

// TestLiveToken opens the sealed refresh token of every account connected in the real database
// from a fresh process, as after a restart, trades it at Google for an access token, and checks
// Google says that token belongs to the same account. It needs KAYA_LIVE_DB and the GOOGLE_
// settings core runs with: go test -tags live -run TestLiveToken -v ./internal/google/
func TestLiveToken(t *testing.T) {
	dsn, id, secret, rawKey := os.Getenv("KAYA_LIVE_DB"), os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET"), os.Getenv("GOOGLE_TOKEN_KEY")
	if dsn == "" || id == "" || secret == "" || rawKey == "" {
		t.Skip("KAYA_LIVE_DB and the GOOGLE_ settings are needed")
	}
	key, err := hex.DecodeString(rawKey)
	if err != nil {
		t.Fatal("GOOGLE_TOKEN_KEY is not hex")
	}
	sealer, err := NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dsn, store.WithAppName("kaya-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	oauth := OAuth{ClientID: id, ClientSecret: secret, RedirectURL: "http://127.0.0.1:3000" + CallbackPath, Endpoints: Live}
	a, err := New(Options{DB: db, Sealer: sealer, OAuth: oauth, Scopes: []string{"openid", "email"}})
	if err != nil {
		t.Fatal(err)
	}
	all, err := a.List(bg)
	if err != nil || len(all) == 0 {
		t.Fatalf("no account is connected: %v", err)
	}
	for i, acc := range all {
		token, err := a.Token(bg, acc.Email)
		if err != nil {
			t.Fatalf("account %d: %v", i+1, err)
		}
		who, err := oauth.Identity(bg, token)
		if err != nil || who.Email != acc.Email {
			t.Fatalf("account %d: google names another account for its token: %v", i+1, err)
		}
		again, err := a.Token(bg, acc.Email)
		if err != nil || again != token {
			t.Fatalf("account %d: a second call asked google again: %v", i+1, err)
		}
		t.Logf("account %d: refreshed from the sealed token, google confirms the account, has email scope: %v", i+1, acc.Has("email"))
	}
}

// TestLiveDrive adds a small text file to the Drive of the first connected account that allowed
// it, twice under one key (the second must add nothing), reads it back, opens it to its link and
// logs the link to try in a browser. It writes to a real Drive, so it runs only with
// KAYA_LIVE_DRIVE=1 beside what TestLiveToken needs: go test -tags live -run TestLiveDrive -v ./internal/google/
func TestLiveDrive(t *testing.T) {
	dsn, id, secret, rawKey := os.Getenv("KAYA_LIVE_DB"), os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET"), os.Getenv("GOOGLE_TOKEN_KEY")
	if dsn == "" || id == "" || secret == "" || rawKey == "" || os.Getenv("KAYA_LIVE_DRIVE") != "1" {
		t.Skip("KAYA_LIVE_DRIVE=1, KAYA_LIVE_DB and the GOOGLE_ settings are needed")
	}
	key, err := hex.DecodeString(rawKey)
	if err != nil {
		t.Fatal("GOOGLE_TOKEN_KEY is not hex")
	}
	sealer, err := NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dsn, store.WithAppName("kaya-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	oauth := OAuth{ClientID: id, ClientSecret: secret, RedirectURL: "http://127.0.0.1:3000" + CallbackPath, Endpoints: Live}
	a, err := New(Options{DB: db, Sealer: sealer, OAuth: oauth, Scopes: []string{"openid", "email"}})
	if err != nil {
		t.Fatal(err)
	}
	all, err := a.List(bg)
	if err != nil {
		t.Fatal(err)
	}
	email := ""
	for _, acc := range all {
		if acc.Has(ScopeDriveFile) && !acc.Broken {
			email = acc.Email
		}
	}
	if email == "" {
		t.Skip("no connected account has allowed Drive yet: connect Google again first")
	}
	d := &Drive{Tokens: a}
	words := "A test file from Kaya. It is safe to delete.\n"
	runKey := "live-" + strings.ToLower(rand.Text()[:12])
	first, err := d.Upload(bg, email, NewFile{Key: runKey, Name: "kaya live test.txt", MIME: "text/plain", Size: int64(len(words)), Content: strings.NewReader(words)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Upload(bg, email, NewFile{Key: runKey, Name: "kaya live test.txt", MIME: "text/plain", Size: int64(len(words)), Content: strings.NewReader(words)})
	if err != nil || second.ID != first.ID {
		t.Fatalf("a second upload under the same key made another file: %v", err)
	}
	got, err := d.File(bg, email, first.ID)
	if err != nil || got.Name != "kaya live test.txt" || got.Size != int64(len(words)) || got.Open {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if err := d.Share(bg, email, first.ID); err != nil {
		t.Fatal(err)
	}
	shared, err := d.File(bg, email, first.ID)
	if err != nil || !shared.Open {
		t.Fatalf("after sharing, the file does not read as open: %+v, %v", shared, err)
	}
	listed, _, err := d.Files(bg, email, 5)
	if err != nil || len(listed) == 0 || listed[0].ID != first.ID {
		t.Fatalf("the new file is not first in the list: %v", err)
	}
	t.Logf("uploaded once, read back, opened to its link. Try it signed out, then delete the file: %s", FileLink(first.ID))
}
