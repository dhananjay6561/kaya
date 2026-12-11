package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
)

// Runner runs one of the reading tools and returns what it wrote to standard output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ErrToolOutput is returned when a tool writes more than a Runner keeps.
var ErrToolOutput = errors.New("the tool wrote more than is kept")

// ExecRunner runs the tools as programs, each with no environment beyond what it needs, its
// output capped at MaxOutput bytes and killed after Timeout.
type ExecRunner struct {
	MaxOutput int64
	Timeout   time.Duration
	// Env is the whole environment each tool gets.
	Env []string
}

type capped struct {
	buf   bytes.Buffer
	limit int64
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := c.limit - int64(c.buf.Len())
	if int64(len(p)) > room {
		c.over = true
		c.buf.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return c.buf.Write(p)
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = r.Env
	cmd.Stdin = nil
	out := &capped{limit: r.MaxOutput}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		return nil, fmt.Errorf("%s: %w", name, err)
	case out.over:
		return out.buf.Bytes(), ErrToolOutput
	}
	return out.buf.Bytes(), nil
}
