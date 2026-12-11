// Command extract reads the text in files core sends it. It has no database and no internet, and
// keeps nothing: each file lives in its temporary folder only while it is read.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dhananjay6561/kaya/contracts"
	"github.com/dhananjay6561/kaya/kit/httpapi"
	"github.com/dhananjay6561/kaya/kit/logging"
	"github.com/dhananjay6561/kaya/services/extract/internal/extract"
	"github.com/dhananjay6561/kaya/services/extract/internal/server"
)

var version = "dev"

type config struct {
	ListenHost  string
	Port        int
	LogLevel    string
	Languages   string
	MaxBytes    int64
	MaxPages    int
	OCRPages    int
	Timeout     time.Duration
	Concurrency int
	TempDir     string
	// Names are the host names core reaches the service by, such as "extract".
	Names []string
}

func number(name string, fallback, low, high int) (int, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < low || n > high {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d", name, low, high)
	}
	return n, nil
}

func loadConfig() (config, error) {
	c := config{ListenHost: os.Getenv("LISTEN_HOST"), LogLevel: os.Getenv("LOG_LEVEL"), Languages: cmp.Or(os.Getenv("EXTRACT_LANGUAGES"), "eng+hin"), TempDir: os.TempDir()}
	if c.ListenHost == "" {
		c.ListenHost = "127.0.0.1"
	}
	var errs []error
	var mb, seconds int
	var err error
	if c.Port, err = number("EXTRACT_PORT", 3002, 1, 65535); err != nil {
		errs = append(errs, err)
	}
	if mb, err = number("EXTRACT_MAX_MB", 25, 1, 200); err != nil {
		errs = append(errs, err)
	}
	if c.MaxPages, err = number("EXTRACT_MAX_PAGES", 50, 1, 1000); err != nil {
		errs = append(errs, err)
	}
	if c.OCRPages, err = number("EXTRACT_OCR_PAGES", 10, 1, 200); err != nil {
		errs = append(errs, err)
	}
	// Core waits three minutes for a file, so the service must give up on one well before that.
	if seconds, err = number("EXTRACT_TIMEOUT_SECONDS", 120, 5, 150); err != nil {
		errs = append(errs, err)
	}
	if c.Concurrency, err = number("EXTRACT_CONCURRENCY", 1, 1, 16); err != nil {
		errs = append(errs, err)
	}
	for _, n := range strings.Split(os.Getenv("EXTRACT_NAMES"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			c.Names = append(c.Names, n)
		}
	}
	c.MaxBytes, c.Timeout = int64(mb)<<20, time.Duration(seconds)*time.Second
	return c, errors.Join(errs...)
}

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] != "healthcheck" {
			fmt.Fprintf(os.Stderr, "unknown command %q; the one command is healthcheck\n", os.Args[1])
			os.Exit(1)
		}
		if err := healthcheck(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logger := logging.New(os.Stdout, cfg.LogLevel, "service", "extract", "version", version)
	if err := run(cfg, logger); err != nil {
		logger.Log(context.Background(), logging.LevelFatal, "extract failed", logging.Err(err))
		os.Exit(1)
	}
}

type tools []string

func (t tools) Check(context.Context) error {
	for _, name := range t {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("%s is missing", name)
		}
	}
	return nil
}

func run(cfg config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	validator, err := contracts.NewValidator()
	if err != nil {
		return err
	}
	reader, err := extract.New(extract.Options{
		Runner: extract.ExecRunner{
			MaxOutput: 8 << 20,
			Timeout:   cfg.Timeout,
			Env:       []string{"PATH=/usr/bin:/bin", "OMP_THREAD_LIMIT=1", "HOME=" + cfg.TempDir, "TMPDIR=" + cfg.TempDir},
		},
		Languages: cfg.Languages,
		MaxPages:  cfg.MaxPages,
		OCRPages:  cfg.OCRPages,
		TempDir:   cfg.TempDir,
	})
	if err != nil {
		return err
	}
	hosts := httpapi.LocalHosts(cfg.Port)
	for _, n := range cfg.Names {
		hosts = append(hosts, net.JoinHostPort(n, strconv.Itoa(cfg.Port)))
	}
	handler := httpapi.NewHandler(httpapi.Options{
		Logger:  logger,
		Service: "extract",
		Version: version,
		Checks:  map[string]httpapi.Checker{"tools": tools{"pdfinfo", "pdftotext", "pdftoppm", "tesseract"}},
		Routes: map[string]http.Handler{"POST /extract": server.Handler(server.Options{
			Reader: reader, Validator: validator, Logger: logger, MaxBytes: cfg.MaxBytes,
			Timeout: cfg.Timeout, Concurrency: cfg.Concurrency, TempDir: cfg.TempDir,
		})},
		Hosts: hosts,
	})
	addr := net.JoinHostPort(cfg.ListenHost, strconv.Itoa(cfg.Port))
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	srv := httpapi.NewServer(handler, logger)
	srv.ReadTimeout = time.Minute
	srv.WriteTimeout = cfg.Timeout + 30*time.Second
	logger.Info("extract started", "addr", ln.Addr().String(), "languages", cfg.Languages, "max_mb", cfg.MaxBytes>>20,
		"max_pages", cfg.MaxPages, "ocr_pages", cfg.OCRPages, "timeout_s", cfg.Timeout.Seconds())
	return httpapi.Serve(ctx, srv, ln, 15*time.Second)
}

func healthcheck() error {
	port := os.Getenv("EXTRACT_PORT")
	if port == "" {
		port = "3002"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return httpapi.Check(ctx, "http://"+net.JoinHostPort("127.0.0.1", port)+"/health")
}
