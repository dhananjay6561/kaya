// Package evals scores what the models answer. Answers are recorded once from the real model and
// played back, so a score changes only when a prompt, the code or the cases do.
package evals

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/dhananjay6561/kaya/core/internal/llm"
)

// ErrMissing says a request has no recorded answer.
var ErrMissing = errors.New("no recorded answer for this request")

// Recording is one answer a model gave to one exact request.
type Recording struct {
	Key    string         `json:"key"`
	Sample int            `json:"sample"`
	Case   string         `json:"case"`
	Model  string         `json:"model"`
	Text   string         `json:"text"`
	Finish string         `json:"finish"`
	Calls  []llm.ToolCall `json:"calls,omitempty"`
}

type slot struct {
	key    string
	sample int
}

// Recordings are the answers in a file, one JSON object a line.
type Recordings struct {
	path string

	mu   sync.Mutex
	have map[slot]Recording
	used map[slot]bool
}

// Open reads the recordings at path; a file that is not there yet holds none.
func Open(path string) (*Recordings, error) {
	r := &Recordings{path: path, have: map[slot]Recording{}, used: map[slot]bool{}}
	raw, err := os.ReadFile(path) //nolint:gosec // the path is the test's own
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var rec Recording
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			return nil, err
		}
		r.have[slot{rec.Key, rec.Sample}] = rec
	}
	return r, lines.Err()
}

// Save writes the recordings in a fixed order. With prune, those nothing asked for since Open,
// left from an older prompt or a case that is gone, are dropped.
func (r *Recordings) Save(prune bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.save(prune)
}

func (r *Recordings) save(prune bool) error {
	var all []Recording
	for at, rec := range r.have {
		if !prune || r.used[at] {
			all = append(all, rec)
		}
	}
	slices.SortFunc(all, func(a, b Recording) int {
		if c := strings.Compare(a.Case, b.Case); c != 0 {
			return c
		}
		if c := strings.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		return a.Sample - b.Sample
	})
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, rec := range all {
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	return os.WriteFile(r.path, out.Bytes(), 0o644) //nolint:gosec // committed with the code
}

// Player is a model that answers from recordings.
type Player struct {
	// Provider counts tokens and says how much fits; it is never asked to answer.
	llm.Provider
	Recordings *Recordings
	// Case and Sample say which answer is wanted: the same request is recorded once a sample.
	Case   string
	Sample int
	// Live answers what has no recording, and the answer is kept; nil fails with ErrMissing.
	Live llm.Provider

	missing int
}

// Missing is how many requests had no recorded answer.
func (p *Player) Missing() int { return p.missing }

// Complete plays the recorded answer to exactly this request.
func (p *Player) Complete(ctx context.Context, r llm.Request) (llm.Completion, error) {
	key, err := Key(r)
	if err != nil {
		return llm.Completion{}, err
	}
	at := slot{key, p.Sample}
	recs := p.Recordings
	recs.mu.Lock()
	rec, ok := recs.have[at]
	recs.used[at] = true
	recs.mu.Unlock()
	if ok {
		return llm.Completion{Text: rec.Text, ToolCalls: rec.Calls, Model: rec.Model, FinishReason: rec.Finish}, nil
	}
	if p.Live == nil {
		p.missing++
		return llm.Completion{}, ErrMissing
	}
	c, err := p.Live.Complete(ctx, r)
	if err != nil {
		p.missing++
		return c, err
	}
	recs.mu.Lock()
	defer recs.mu.Unlock()
	recs.have[at] = Recording{Key: key, Sample: p.Sample, Case: p.Case, Model: c.Model, Text: c.Text, Finish: c.FinishReason, Calls: c.ToolCalls}
	// Kept at once: a day's requests run out long before every case is recorded.
	return c, recs.save(false)
}

// Key names a request: any change to a prompt, a schema, a tool or a setting gives another.
func Key(r llm.Request) (string, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12]), nil
}
