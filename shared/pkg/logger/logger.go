package logger

import (
	"bufio"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"shared/pkg/logger/slogpretty"
)

type debugRingWriter struct {
	mu   sync.Mutex
	buf  *bufio.Writer
	ring [][]byte
	pos  int
}

func newDebugRingWriter(w io.Writer, capEntries int) *debugRingWriter {
	return &debugRingWriter{
		buf:  bufio.NewWriterSize(w, 256*1024),
		ring: make([][]byte, capEntries),
	}
}

func (d *debugRingWriter) Write(p []byte) (int, error) {
	cp := make([]byte, len(p))
	copy(cp, p)
	d.mu.Lock()
	d.ring[d.pos] = cp
	d.pos = (d.pos + 1) % len(d.ring)
	n, err := d.buf.Write(p)
	if d.buf.Buffered() >= 64*1024 {
		_ = d.buf.Flush()
	}
	d.mu.Unlock()
	return n, err
}

func New(env string, level string, output string, file string) *slog.Logger {
	var logLevel slog.Level
	switch level {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		logLevel = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{
		Level:     logLevel,
		AddSource: true,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				t := a.Value.Time()
				a.Value = slog.StringValue(
					t.Format(time.RFC3339),
				)
			}
			return a
		},
	}

	var writer io.Writer

	switch output {
	case "file":
		if file == "" {
			panic("log file path is required when output is file")
		}
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			panic("failed to create log dir: " + err.Error())
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			panic("failed to open log file: " + err.Error())
		}
		writer = f
	default:
		writer = os.Stdout
	}
	if logLevel == slog.LevelDebug {
		writer = newDebugRingWriter(writer, 16384)
	}

	switch env {
	case "local":
		return newLocal(opts, writer)
	case "dev":
		return newDev(opts, writer)
	default:
		return newProd(opts, writer)
	}
}

func newLocal(opts *slog.HandlerOptions, writer io.Writer) *slog.Logger {
	prettyHandler := slogpretty.PrettyHandlerOptions{SlogOpts: opts}.
		NewPrettyHandler(writer)
	return slog.New(prettyHandler)
}

func newDev(opts *slog.HandlerOptions, writer io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(writer, opts))
}

func newProd(opts *slog.HandlerOptions, writer io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(writer, opts))
}
