package evals

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/llm"
)

const (
	poolTimeout = 40 * time.Second
	poolTries   = 6
)

// Pool answers with whichever of several keys is ready, waiting out their limits, so recording
// goes on however long that takes.
type Pool struct {
	llm.Provider
	ready map[llm.Tier]chan llm.Provider
}

// NewPool shares clients, one a key; there must be at least one.
func NewPool(clients []llm.Provider) Pool {
	p := Pool{clients[0], map[llm.Tier]chan llm.Provider{}}
	// A model's limit is its own: a key that is out for one may still ask the other.
	for _, tier := range []llm.Tier{llm.Routine, llm.Heavy} {
		p.ready[tier] = make(chan llm.Provider, len(clients))
		for _, c := range clients {
			p.ready[tier] <- c
		}
	}
	return p
}

// Complete asks the next free key. The caller's deadline is for one answer, not for the wait, so
// only its values are kept.
func (p Pool) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	ready := p.ready[r.Tier]
	for try := 1; ; {
		key := <-ready
		one, cancel := context.WithTimeout(context.WithoutCancel(ctx), poolTimeout)
		c, err := key.Complete(one, r)
		cancel()
		wait := time.Duration(0)
		var failed *llm.Error
		if errors.As(err, &failed) && failed.Code == llm.RateLimited {
			wait = time.Minute
			if failed.RetryAfter != nil {
				wait = *failed.RetryAfter + 2*time.Second
			}
		} else if err != nil {
			try++
			wait = 4 * time.Second
		}
		time.AfterFunc(wait, func() { ready <- key })
		if err == nil || try > poolTries {
			return c, err
		}
	}
}

// Append adds a report to the file at path, such as a CI job's summary; "" adds it nowhere.
func Append(path, report string) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the path is the job's own
	if err != nil {
		return err
	}
	_, err = f.WriteString(report)
	return errors.Join(err, f.Close())
}
