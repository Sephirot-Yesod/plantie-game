package main

import (
	"io"
	"log/slog"
	"os"
)

// onGoogleCloud reports whether the process runs as a Cloud Run service or job.
func onGoogleCloud() bool {
	return os.Getenv("K_SERVICE") != "" || os.Getenv("CLOUD_RUN_JOB") != ""
}

// newLogger writes one JSON object per line. Google Cloud's log collector reads the level
// from "severity" and the text from "message"; with slog's own names ("level", "msg")
// every line would arrive without a level, and a search for errors would find nothing.
func newLogger(w io.Writer, level slog.Leveler, googleCloud bool) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	if googleCloud {
		opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) > 0 {
				return a
			}
			switch a.Key {
			case slog.LevelKey:
				// Only the record's own level, which is the one attribute of this type: an
				// attribute that happens to be called "level" stays what it is.
				if l, ok := a.Value.Any().(slog.Level); ok {
					a.Key = "severity"
					if l == slog.LevelWarn {
						a.Value = slog.StringValue("WARNING") // "WARN" is not a severity there
					}
				}
			case slog.MessageKey:
				a.Key = "message"
			}
			return a
		}
	}
	return slog.New(slog.NewJSONHandler(w, opts))
}
