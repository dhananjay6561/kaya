package google

import (
	"context"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/dhananjay6561/kaya/kit/logging"
)

// CallbackPath is where Google sends DJ's browser on core's own address.
const CallbackPath = "/google/callback"

const (
	// callbackTimeout bounds finishing a link: two calls to Google and the database.
	callbackTimeout = 40 * time.Second
	// notifyTimeout bounds telling DJ in his chat, which waits for WhatsApp.
	notifyTimeout = time.Minute
)

const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Kaya</title><style>body{font-family:system-ui,sans-serif;margin:15vh auto;max-width:28rem;padding:0 1.5rem;line-height:1.5}</style></head>
<body><h1>Kaya</h1><p>%s</p><p>You can close this tab.</p></body></html>`

// Handler answers Google's redirect: it finishes the link and shows DJ how it went. When the
// callback decided one of Kaya's links he is also told in his own chat through notify, after the
// page is written and apart from it, under a key of the link and its outcome, so a reload says it
// once and a slow WhatsApp never costs him the page. A state that names no link tells him nothing.
func (a *Accounts) Handler(logger *slog.Logger, notify func(ctx context.Context, key, text string) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Google can take longer than the server's own write deadline allows.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(callbackTimeout + 5*time.Second))
		ctx, cancel := context.WithTimeout(r.Context(), callbackTimeout)
		defer cancel()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		out, err := a.Callback(ctx, r.URL.Query())
		if err != nil {
			logger.Error("could not finish a google link", logging.Err(err))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(pageWith("Something went wrong on my side. Ask me for a new link in a minute.")))
			return
		}
		_, _ = w.Write([]byte(pageWith(out.Text)))
		if notify == nil || out.Key == "" {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notifyTimeout)
			defer cancel()
			if err := notify(ctx, out.Key, out.Text); err != nil {
				logger.Warn("could not tell DJ how a google link went", logging.Err(err))
			}
		}()
	})
}

func pageWith(message string) string {
	return strings.Replace(page, "%s", html.EscapeString(message), 1)
}
