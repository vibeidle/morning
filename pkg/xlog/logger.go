package xlog

import (
	"io"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
)

// New creates a timestamped JSON logger, defaulting an empty level to info.
// Applications typically supply os.Stderr as out; this function neither creates files nor closes the caller's writer.
// Writes by an instance and its derived loggers are serialized; when multiple instances share a writer,
// the caller should wrap it once with zerolog.SyncWriter before passing it to each instance.
// Request fields and context propagation use zerolog's With / WithContext / Ctx directly.
func New(out io.Writer, level string) (zerolog.Logger, error) {
	if out == nil {
		return zerolog.Nop(), errors.ErrInvalidArgument.New("xlog: output writer is required")
	}
	if level == "" {
		level = "info"
	}
	parsed, err := zerolog.ParseLevel(level)
	if err != nil {
		return zerolog.Nop(), errors.ErrInvalidArgument.New("xlog: invalid log level")
	}
	return zerolog.New(zerolog.SyncWriter(out)).Level(parsed).With().Timestamp().Logger(), nil
}
