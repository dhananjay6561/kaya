package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/google"
)

// GoogleDisconnectKind is the kind of action that disconnects a Google account.
const GoogleDisconnectKind = "google_disconnect"

// GoogleAccounts is what the Google account tools need of the connected accounts.
type GoogleAccounts interface {
	Begin(ctx context.Context) (string, error)
	List(ctx context.Context) ([]google.Account, error)
	Disconnect(ctx context.Context, email string) (google.Account, bool, error)
	LinkTTL() time.Duration
}

// GoogleAccount connects a Google account or says which are connected. The login link goes to DJ
// through send as a message of its own, written by code, so it is never in the model's context,
// in the answer or in the conversation Kaya remembers. Google asks him which account, so none is
// named here.
func GoogleAccount(g GoogleAccounts, zone *time.Location, send func(ctx context.Context, key, text string) error) agent.Tool {
	return agent.Tool{
		Name:   "google_account",
		Groups: googleGroups,
		Description: "Connect one of the owner's Google accounts (Gmail, Calendar, Drive) to you, or see which are connected. " +
			"Use action connect when they ask to connect, link or log in to Google, or when a Google tool says an account must be " +
			"connected: a login link is sent to them by itself as its own message, so never write a link, and Google asks " +
			"them which account. Use action status for which accounts are connected.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {"action": {"type": "string", "enum": ["connect", "status"]}},
			"required": ["action"],
			"additionalProperties": false
		}`),
		MaxCalls: 2,
		Outbound: true,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			all, err := g.List(ctx)
			if err != nil {
				return "", err
			}
			status := googleStatus(all, zone)
			if args.Action != "connect" {
				return status, nil
			}
			link, err := g.Begin(ctx)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256([]byte(link))
			text := fmt.Sprintf("Google login link (works once, for %d minutes):\n%s", int(g.LinkTTL().Minutes()), link)
			if err := send(ctx, "google:login:"+hex.EncodeToString(sum[:8]), text); err != nil {
				return "", err
			}
			return fmt.Sprintf("A login link was just sent to them as its own message; do not write one. Tell them in a line or two: open it on the "+
				"computer you run on, pick the Google account and allow access; it works once, for %d minutes. If they open it on "+
				"their phone the last page will not load: they should copy that page's address and send it to you. %s",
				int(g.LinkTTL().Minutes()), status), nil
		},
	}
}

func googleStatus(all []google.Account, zone *time.Location) string {
	if len(all) == 0 {
		return "No Google account is connected yet."
	}
	parts := make([]string, len(all))
	for i, acc := range all {
		parts[i] = acc.Email + " (since " + acc.ConnectedAt.In(zone).Format("2 Jan 2006") + ")"
		if acc.Broken {
			parts[i] = acc.Email + " (Google took the access away: it must be connected again)"
		}
	}
	return "Connected Google accounts: " + strings.Join(parts, "; ") + "."
}

type googleDisconnectPayload struct {
	Email string `json:"email"`
}

// GoogleDisconnect proposes disconnecting a Google account; it happens only after DJ's yes. ownJID
// is DJ's own WhatsApp address, which the action is filed under.
func GoogleDisconnect(g GoogleAccounts, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    GoogleDisconnectKind,
		Groups:  []agent.Group{googleGroup},
		Outward: true,
		Description: "Disconnect one of the owner's Google accounts from you and give up your access to it at Google. It does " +
			"nothing by itself: they are asked, and it happens only if they reply yes. Use it only when they themselves ask to " +
			"disconnect, unlink or remove a Google account, and then straight away, without asking which account first: with " +
			"no account given it takes the only one connected, and tells you when there are several.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {"account": {"type": "string", "description": "The account's email address, only when they named one."}},
			"additionalProperties": false
		}`),
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct {
				Account string `json:"account"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			all, err := g.List(ctx)
			if err != nil {
				return actions.Proposal{}, err
			}
			if len(all) == 0 {
				return actions.Proposal{}, agent.Problemf("no Google account is connected")
			}
			acc, ok := google.Find(all, args.Account)
			if !ok {
				emails := make([]string, len(all))
				for i, a := range all {
					emails[i] = a.Email
				}
				return actions.Proposal{}, agent.Problemf("connected accounts are %s; ask them which one they mean", strings.Join(emails, ", "))
			}
			jid, err := ownJID(ctx)
			if err != nil {
				return actions.Proposal{}, err
			}
			if jid == "" {
				return actions.Proposal{}, agent.Problemf("WhatsApp is not linked yet, so they cannot be asked")
			}
			payload, err := json.Marshal(googleDisconnectPayload{Email: acc.Email})
			if err != nil {
				return actions.Proposal{}, err
			}
			return actions.Proposal{
				Kind: GoogleDisconnectKind, TargetJID: jid, Payload: payload,
				Summary: "Disconnect the Google account " + acc.Email + " from me",
			}, nil
		},
	}
}

// GoogleDisconnectExecutor disconnects the account of a confirmed action and says how it went.
func GoogleDisconnectExecutor(g GoogleAccounts) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p googleDisconnectPayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		acc, revoked, err := g.Disconnect(ctx, p.Email)
		switch {
		case errors.Is(err, google.ErrNotConnected):
			return p.Email + " was not connected any more.", nil
		case err != nil:
			return "", err
		case !revoked:
			return "Disconnected " + acc.Email + " here, but I could not reach Google to give up the access. " +
				"Remove me at myaccount.google.com/permissions to be sure.", nil
		}
		return "Disconnected " + acc.Email + ". I no longer have access to it.", nil
	}
}
