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

const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Kaya</title><style>body{font-family:system-ui,sans-serif;margin:15vh auto;max-width:28rem;padding:0 1.5rem;line-height:1.5}</style></head>
<body><h1>Kaya</h1><p>%s</p><p>You can close this tab.</p></body></html>`

// Handler answers Google's redirect: it finishes the link, shows DJ how it went, and tells him in
// his own chat through notify, keyed by the link so a reload says it once.
func (a *Accounts) Handler(logger *slog.Logger, notify func(ctx context.Context, key, text string) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		reply, err := a.Callback(ctx, q)
		if err != nil {
			logger.Error("could not finish a google link", logging.Err(err))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(pageWith("Something went wrong on my side. Try the link again in a minute.")))
			return
		}
		if notify != nil && q.Get("state") != "" {
			if err := notify(ctx, "google:link:"+q.Get("state"), reply); err != nil {
				logger.Warn("could not tell DJ how a google link went", logging.Err(err))
			}
		}
		_, _ = w.Write([]byte(pageWith(reply))) //nolint:gosec // pageWith escapes the message
	})
}

func pageWith(message string) string {
	return strings.Replace(page, "%s", html.EscapeString(message), 1)
}
