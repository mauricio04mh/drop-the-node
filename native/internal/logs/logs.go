// Package logs writes the structured log every process shares (principle P7):
// one JSON object per line, with the kind of event under "event".
package logs

import (
	"io"
	"log/slog"
)

// New returns a logger that writes to w.
func New(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.MessageKey {
				a.Key = "event"
			}
			return a
		},
	}))
}
