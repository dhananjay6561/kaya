// Package server answers POST /extract: the request body is one file, the answer its text as an
// extract-result contract.
package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/dhananjay6561/kaya/contracts"
	"github.com/dhananjay6561/kaya/kit/logging"
	"github.com/dhananjay6561/kaya/services/extract/internal/extract"
)

// Reader reads one file.
type Reader interface {
	File(ctx context.Context, path string) (extract.Result, error)
}

// Options configure the handler.
type Options struct {
	Reader    Reader
	Validator *contracts.Validator
	Logger    *slog.Logger
	// MaxBytes is the largest file taken; Timeout bounds reading one; Concurrency is how many are
	// read at once, beyond which a request is answered busy at once rather than queued.
	MaxBytes    int64
	Timeout     time.Duration
	Concurrency int
	TempDir     string
}

// Handler returns the /extract handler.
func Handler(o Options) http.Handler {
	slots := make(chan struct{}, max(o.Concurrency, 1))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log := logging.FromContext(r.Context(), o.Logger)
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			answer(w, o, log, http.StatusServiceUnavailable, contracts.NewExtractError(contracts.ExtractBusy))
			return
		}
		if r.ContentLength > o.MaxBytes {
			answer(w, o, log, http.StatusRequestEntityTooLarge, contracts.NewExtractError(contracts.ExtractTooLarge))
			return
		}
		f, err := os.CreateTemp(o.TempDir, "file-")
		if err != nil {
			log.Error("could not hold the file", logging.Err(err))
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		defer func() { _ = os.Remove(f.Name()) }()
		_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, o.MaxBytes))
		_ = f.Close()
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			answer(w, o, log, http.StatusRequestEntityTooLarge, contracts.NewExtractError(contracts.ExtractTooLarge))
			return
		case err != nil:
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), o.Timeout)
		defer cancel()
		started := time.Now()
		res, err := o.Reader.File(ctx, f.Name())
		switch {
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded):
			answer(w, o, log, http.StatusGatewayTimeout, contracts.NewExtractError(contracts.ExtractTimeout))
			return
		case errors.Is(err, extract.ErrUnsupported):
			answer(w, o, log, http.StatusUnsupportedMediaType, contracts.NewExtractError(contracts.ExtractUnsupported))
			return
		case errors.Is(err, extract.ErrTooLarge):
			answer(w, o, log, http.StatusRequestEntityTooLarge, contracts.NewExtractError(contracts.ExtractTooLarge))
			return
		case errors.Is(err, extract.ErrUnreadable):
			log.Info("a file could not be read", logging.Err(err))
			answer(w, o, log, http.StatusUnprocessableEntity, contracts.NewExtractError(contracts.ExtractUnreadable))
			return
		default:
			log.Error("reading a file failed", logging.Err(err))
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		log.Info("a file was read", "kind", res.Kind, "method", res.Method, "pages", res.Pages, "pages_read", res.PagesRead,
			"chars", len([]rune(res.Text)), "truncated", res.Truncated, "ms", time.Since(started).Milliseconds())
		answer(w, o, log, http.StatusOK, contracts.NewExtractText(string(res.Kind), res.Method, res.Pages, res.PagesRead, res.Text, res.Truncated))
	})
}

func answer(w http.ResponseWriter, o Options, log *slog.Logger, status int, r contracts.ExtractResult) {
	raw, err := o.Validator.EncodeExtractResult(r)
	if err != nil {
		log.Error("an answer broke the contract", logging.Err(err))
		http.Error(w, "", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
