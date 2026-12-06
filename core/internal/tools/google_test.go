package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/google"
)

type googleBook struct {
	accounts []google.Account
	links    int
	revoked  bool
}

func (b *googleBook) Begin(context.Context) (string, error) {
	b.links++
	return "https://accounts.example/auth?state=abc", nil
}
func (b *googleBook) List(context.Context) ([]google.Account, error) { return b.accounts, nil }
func (b *googleBook) LinkTTL() time.Duration                         { return 10 * time.Minute }
func (b *googleBook) Disconnect(_ context.Context, email string) (google.Account, bool, error) {
	i := slices.IndexFunc(b.accounts, func(a google.Account) bool { return a.Email == email })
	if i < 0 {
		return google.Account{}, false, google.ErrNotConnected
	}
	acc := b.accounts[i]
	b.accounts = slices.Delete(b.accounts, i, i+1)
	return acc, b.revoked, nil
}

// googleOutbox records what a tool sent DJ as messages of their own.
type googleOutbox struct {
	sent []string
	err  error
}

func (o *googleOutbox) send(_ context.Context, key, text string) error {
	if o.err == nil {
		o.sent = append(o.sent, key+" | "+text)
	}
	return o.err
}

func TestGoogleAccountSendsTheLinkAsItsOwnMessageNeverInItsResultOrANote(t *testing.T) {
	b, out := &googleBook{}, &googleOutbox{}
	tool := GoogleAccount(b, kolkata(t), out.send)
	if _, err := agent.NewRegistry(tool); err != nil {
		t.Fatal(err)
	}
	ctx, notes := agent.CollectNotes(bg)
	got, err := tool.Run(ctx, json.RawMessage(`{"action":"connect"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.sent) != 1 || !strings.HasPrefix(out.sent[0], "google:login:") ||
		!strings.HasSuffix(out.sent[0], " | Google login link (works once, for 10 minutes):\nhttps://accounts.example/auth?state=abc") ||
		strings.Contains(strings.SplitN(out.sent[0], " | ", 2)[0], "abc") {
		t.Fatalf("sent %q", out.sent)
	}
	if len(notes()) != 0 {
		t.Fatalf("the link must not be a note, which is remembered: %q", notes())
	}
	if strings.Contains(got, "https://") || !strings.Contains(got, "10 minutes") || !strings.Contains(got, "No Google account is connected yet.") {
		t.Fatalf("result %q", got)
	}
	out.err = errors.New("whatsapp is away")
	if _, err := tool.Run(ctx, json.RawMessage(`{"action":"connect"}`)); err == nil {
		t.Fatal("a link that could not be sent was reported as sent")
	}
}

func TestGoogleAccountStatusNamesAccountsAndMakesNoLink(t *testing.T) {
	b := &googleBook{accounts: []google.Account{
		{Email: "a@example.com", ConnectedAt: time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)},
		{Email: "b@example.com", Broken: true},
	}}
	ctx, notes := agent.CollectNotes(bg)
	out := &googleOutbox{}
	got, err := GoogleAccount(b, kolkata(t), out.send).Run(ctx, json.RawMessage(`{"action":"status"}`))
	if err != nil || b.links != 0 || len(notes()) != 0 || len(out.sent) != 0 {
		t.Fatalf("links %d, notes %q, sent %q, err %v", b.links, notes(), out.sent, err)
	}
	if got != "Connected Google accounts: a@example.com (since 7 Dec 2026); b@example.com (Google took the access away: it must be connected again)." {
		t.Fatalf("got %q", got)
	}
}

func TestGoogleDisconnectOnlyProposesAndSettlesOnOneAccount(t *testing.T) {
	b := &googleBook{}
	own := func(context.Context) (string, error) { return "919999999999@s.whatsapp.net", nil }
	tool := GoogleDisconnect(b, own)
	if _, err := agent.NewRegistry(tool); err != nil {
		t.Fatal(err)
	}
	var problem *agent.Problem
	if _, err := tool.Propose(bg, json.RawMessage(`{}`)); !errors.As(err, &problem) || !strings.Contains(problem.Message, "no Google account") {
		t.Fatalf("err %v", err)
	}
	b.accounts = []google.Account{{Email: "a@example.com"}, {Email: "b@example.com"}}
	if _, err := tool.Propose(bg, json.RawMessage(`{}`)); !errors.As(err, &problem) || !strings.Contains(problem.Message, "a@example.com, b@example.com") {
		t.Fatalf("err %v", err)
	}
	p, err := tool.Propose(bg, json.RawMessage(`{"account":"B@example.com"}`))
	if err != nil || p.Kind != GoogleDisconnectKind || p.TargetJID != "919999999999@s.whatsapp.net" ||
		p.Summary != "Disconnect the Google account b@example.com from me" || string(p.Payload) != `{"email":"b@example.com"}` {
		t.Fatalf("got %+v, %v", p, err)
	}
	if len(b.accounts) != 2 {
		t.Fatal("proposing disconnected an account")
	}
}

func TestGoogleDisconnectExecutorSaysHowItWent(t *testing.T) {
	b := &googleBook{accounts: []google.Account{{Email: "a@example.com"}, {Email: "b@example.com"}}, revoked: true}
	run := GoogleDisconnectExecutor(b)
	action := func(email string) actions.Action {
		return actions.Action{Proposal: actions.Proposal{Kind: GoogleDisconnectKind, Payload: json.RawMessage(`{"email":"` + email + `"}`)}}
	}
	if got, err := run(bg, action("a@example.com")); err != nil || got != "Disconnected a@example.com. I no longer have access to it." {
		t.Fatalf("got %q, %v", got, err)
	}
	b.revoked = false
	if got, err := run(bg, action("b@example.com")); err != nil || !strings.Contains(got, "myaccount.google.com/permissions") {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := run(bg, action("b@example.com")); err != nil || got != "b@example.com was not connected any more." {
		t.Fatalf("got %q, %v", got, err)
	}
}
