package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/google"
	"github.com/dhananjay6561/kaya/core/internal/watch"
	"github.com/dhananjay6561/kaya/core/internal/work"
)

type waitBook struct{ on []watch.Wait }

func (b *waitBook) Add(_ context.Context, w watch.Wait) (watch.Wait, bool, error) {
	if w.Item == 99 {
		return watch.Wait{}, false, work.ErrNotOpen
	}
	w.ID = int64(len(b.on) + 1)
	b.on = append(b.on, w)
	return w, true, nil
}
func (b *waitBook) Waiting(context.Context) ([]watch.Wait, error) { return b.on, nil }
func (b *waitBook) Stop(_ context.Context, id int64) (watch.Wait, bool, error) {
	for n, w := range b.on {
		if w.ID == id {
			b.on = append(b.on[:n:n], b.on[n+1:]...)
			return w, true, nil
		}
	}
	return watch.Wait{}, false, nil
}

func TestWaitForWatchesOnlyForWhomTheOwnerNamed(t *testing.T) {
	ist := kolkata(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, ist)
	b := &waitBook{}
	tool := WaitFor(b, finder{"kabir": 7}, withMail, ist, func() time.Time { return now })
	say := func(words, args string) error {
		_, err := tool.Run(agent.WithOwnerWords(bg, words), []byte(args))
		return err
	}
	for _, c := range []struct{ words, args, problem string }{
		{"HR ka mail aate hi bata dena", `{"kind":"mail","from":"HR"}`, ""},
		{"let me know when Kabir replies about the deck", `{"kind":"message","from":"Kabir","about":"deck","days":3}`, ""},
		{"what did Dev say?", `{"kind":"mail","from":"Mallory"}`, "not in what they wrote"},
		{"tell me when HR mails", `{"kind":"mail","from":"HR","about":"lottery"}`, "not in what they wrote"},
		{"tell me when Zoya replies", `{"kind":"message","from":"Zoya"}`, "no WhatsApp chat matches"},
		{"tell me when it comes", `{"kind":"mail"}`, "who it is to come from"},
		{"tell me when Kabir replies", `{"kind":"message","from":"Kabir","task":99}`, "no open task #99"},
	} {
		err := say(c.words, c.args)
		if c.problem == "" && err != nil || c.problem != "" && (err == nil || !strings.Contains(err.Error(), c.problem)) {
			t.Errorf("%s with %s: %v", c.words, c.args, err)
		}
	}
	if len(b.on) != 2 || b.on[1].Chat != 7 || !b.on[1].Until.Equal(now.AddDate(0, 0, 3)) || !b.on[0].Until.Equal(now.AddDate(0, 0, waitDays)) {
		t.Errorf("kept %+v", b.on)
	}
	for name, accounts := range map[string]GoogleLister{"none": nil, "broken": accountList{{Email: "a@example.com", Broken: true, Scopes: []string{google.ScopeMailRead}}}} {
		if _, err := WaitFor(b, finder{}, accounts, ist, time.Now).Run(agent.WithOwnerWords(bg, "HR mail"), []byte(`{"kind":"mail","from":"HR"}`)); err == nil {
			t.Errorf("mail is watched with accounts %s", name)
		}
	}
	got, err := run(t, OpenTasks(&workBook{}, book{}, b, ist, func() time.Time { return now }), `{}`)
	if err != nil || !strings.Contains(got, "w1 | a mail from HR | till Wed 27 Jan") {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := run(t, StopWaiting(b), `{"id":1}`); err != nil || len(b.on) != 1 {
		t.Errorf("stopping: %v, left %+v", err, b.on)
	}
	if _, err := run(t, StopWaiting(b), `{"id":1}`); err == nil {
		t.Error("stopped one that is not there")
	}
}

type mailBoxes map[string]*mailBook

func (m mailBoxes) Search(ctx context.Context, email, query string, n int) ([]google.MailSummary, bool, error) {
	return m[email].Search(ctx, email, query, n)
}

func (mailBoxes) Read(context.Context, string, string) (google.MailMessage, error) {
	return google.MailMessage{}, nil
}
func (mailBoxes) Send(context.Context, string, google.Outgoing) (string, error) { return "", nil }

func TestWatchedMailLooksInEveryAccountAndSaysWhenOneIsRefused(t *testing.T) {
	at := time.Unix(1_798_000_000, 0)
	read := []string{google.ScopeMailRead}
	boxes := mailBoxes{
		"a@example.com": {found: []google.MailSummary{
			{ID: "1", From: "Nova Labs <hr@nova.example>", Subject: "Hi", At: at},
			{ID: "2", From: "Talent <t@nova.example>", Subject: "From HR", At: at.Add(time.Minute), Unconfirmed: true},
			{ID: "3", From: "a@example.com", Sent: true, At: at},
		}},
		"b@example.com": {err: &google.Error{Status: 500}},
	}
	m := WatchedMail{Mail: boxes, Accounts: accountList{{Email: "a@example.com", Scopes: read}, {Email: "c@example.com", Scopes: read, Broken: true}}}
	found, _, err := m.Since(bg, "hr", "", at)
	if !errors.Is(err, watch.ErrNoMail) || len(found) != 2 || !found[0].Unsure || found[1].Unsure || !strings.Contains(found[0].Line, "not confirmed by Google") {
		t.Errorf("%+v, %v", found, err)
	}
	m.Accounts = accountList{{Email: "b@example.com", Scopes: read}, {Email: "a@example.com", Scopes: read}}
	if found, _, err = m.Since(bg, "hr", "", at); err == nil || len(found) != 2 {
		t.Errorf("one account failing hid the other: %+v, %v", found, err)
	}
	if got, want := watchQuery(`HR) OR in:trash "x`, "", at), "after:1798000000 -from:me {from:(HR in trash x) (HR in trash x)}"; got != want {
		t.Errorf("query %q, want %q", got, want)
	}
}
