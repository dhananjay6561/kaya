package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/contracts"
	"github.com/dhananjay6561/kaya/services/extract/internal/extract"
)

type fakeReader struct {
	result  extract.Result
	err     error
	hold    chan struct{}
	started chan struct{}

	mu   sync.Mutex
	read string
}

func (f *fakeReader) seen() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.read
}

func (f *fakeReader) File(ctx context.Context, path string) (extract.Result, error) {
	raw, _ := os.ReadFile(path)
	f.mu.Lock()
	f.read = string(raw)
	f.mu.Unlock()
	if f.hold != nil {
		close(f.started)
		select {
		case <-f.hold:
		case <-ctx.Done():
			return extract.Result{}, ctx.Err()
		}
	}
	return f.result, f.err
}

func serve(t *testing.T, r Reader, o Options) (*httptest.Server, *contracts.Validator) {
	t.Helper()
	v, err := contracts.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	o.Reader, o.Validator, o.Logger, o.TempDir = r, v, slog.New(slog.DiscardHandler), t.TempDir()
	if o.MaxBytes == 0 {
		o.MaxBytes = 1 << 20
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Second
	}
	srv := httptest.NewServer(Handler(o))
	t.Cleanup(srv.Close)
	return srv, v
}

func post(t *testing.T, srv *httptest.Server, v *contracts.Validator, body string) (int, contracts.ExtractResult) {
	t.Helper()
	resp, err := http.Post(srv.URL, "application/octet-stream", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	r, err := v.DecodeExtractResult(raw)
	if err != nil {
		t.Fatalf("answer %s broke the contract: %v", raw, err)
	}
	return resp.StatusCode, r
}

func TestAFileIsReadAndAnsweredByTheContract(t *testing.T) {
	r := &fakeReader{result: extract.Result{Kind: extract.PDF, Method: extract.TextLayer, Pages: 2, PagesRead: 2, Text: "Venue: Hall 3"}}
	srv, v := serve(t, r, Options{})
	status, got := post(t, srv, v, "%PDF-1.7 the file")
	if status != http.StatusOK || got.Kind != "pdf" || got.Text == nil || *got.Text != "Venue: Hall 3" || *got.Pages != 2 {
		t.Errorf("status %d result %+v", status, got)
	}
	if r.seen() != "%PDF-1.7 the file" {
		t.Errorf("the reader got %q", r.seen())
	}
	if left, _ := os.ReadDir(os.TempDir()); len(left) > 0 {
		for _, e := range left {
			if strings.HasPrefix(e.Name(), "file-") {
				t.Errorf("a file was kept: %s", e.Name())
			}
		}
	}
}

func TestFailuresAreAnsweredWithTheirCode(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{extract.ErrUnsupported, http.StatusUnsupportedMediaType, contracts.ExtractUnsupported},
		{extract.ErrUnreadable, http.StatusUnprocessableEntity, contracts.ExtractUnreadable},
		{extract.ErrTooLarge, http.StatusRequestEntityTooLarge, contracts.ExtractTooLarge},
		{context.DeadlineExceeded, http.StatusGatewayTimeout, contracts.ExtractTimeout},
	} {
		srv, v := serve(t, &fakeReader{err: c.err}, Options{})
		status, got := post(t, srv, v, "x")
		if status != c.status || got.Error != c.code {
			t.Errorf("%v: status %d result %+v", c.err, status, got)
		}
	}
}

func TestATooLargeFileIsRefusedUnread(t *testing.T) {
	r := &fakeReader{}
	srv, v := serve(t, r, Options{MaxBytes: 10})
	status, got := post(t, srv, v, strings.Repeat("x", 11))
	if status != http.StatusRequestEntityTooLarge || got.Error != contracts.ExtractTooLarge || r.seen() != "" {
		t.Errorf("status %d result %+v seen %q", status, got, r.seen())
	}
}

func TestASecondFileWhileOneIsReadIsBusy(t *testing.T) {
	r := &fakeReader{hold: make(chan struct{}), started: make(chan struct{}), result: extract.Result{Kind: extract.Text, Method: extract.Plain, Pages: 1, PagesRead: 1, Text: "a"}}
	srv, v := serve(t, r, Options{Concurrency: 1})
	done := make(chan int)
	go func() {
		resp, err := http.Post(srv.URL, "", strings.NewReader("first"))
		if err != nil {
			done <- 0
			return
		}
		_ = resp.Body.Close()
		done <- resp.StatusCode
	}()
	<-r.started
	status, got := post(t, srv, v, "second")
	if status != http.StatusServiceUnavailable || got.Error != contracts.ExtractBusy {
		t.Errorf("second: status %d result %+v", status, got)
	}
	close(r.hold)
	if s := <-done; s != http.StatusOK {
		t.Errorf("first: status %d", s)
	}
}

func TestAnUnexpectedFailureSaysNothingOfIt(t *testing.T) {
	srv, _ := serve(t, &fakeReader{err: errors.New("open /secret/path: permission denied")}, Options{})
	resp, err := http.Post(srv.URL, "", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusInternalServerError || strings.Contains(string(raw), "secret") {
		t.Errorf("status %d body %q", resp.StatusCode, raw)
	}
}
