//go:build live

package google

import (
	"encoding/hex"
	"os"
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
