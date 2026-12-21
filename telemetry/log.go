package telemetry

import (
	"io"
	"log"
	"log/slog"
)

// Keep driver errors, request addresses and attempt IDs out of service logs.
// Only fixed application messages go through this logger.
func Logger(role string, out io.Writer) *slog.Logger {
	handler := slog.NewJSONHandler(out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "attempt" {
			return slog.Attr{}
		}
		if err, ok := a.Value.Any().(error); ok {
			return slog.String("reason", Reason(err))
		}
		return a
	}})
	return slog.New(handler).With("service", role)
}

type diagnosticWriter struct{ logger *slog.Logger }

func (w diagnosticWriter) Write(p []byte) (int, error) {
	// net/http and third-party diagnostics may contain credential-bearing URLs.
	w.logger.Warn("library diagnostic withheld")
	return len(p), nil
}

func InstallLogger(role string, out io.Writer) {
	logger := Logger(role, out)
	slog.SetDefault(logger)
	log.SetOutput(diagnosticWriter{logger})
}
