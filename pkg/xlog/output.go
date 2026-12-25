package xlog

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/vibeidle/morning/pkg/errors"
)

// LogConfig configures file rotation; applications set Dir and Prefix from HOME and instance identity.
// Zero MaxSizeMB and MaxDays default to 100 MB and 7 days respectively; negative values are errors.
type LogConfig struct {
	// Dir selects the rotating file directory; empty in Open sends both JSON streams to stderr.
	Dir string `json:"dir" mapstructure:"dir"`
	// Prefix is prepended directly to service.log and api.log and must not contain path separators.
	Prefix string `json:"prefix" mapstructure:"prefix"`
	// Level uses zerolog level names, defaulting to info; both streams use the same level.
	Level string `json:"level" mapstructure:"level"`
	// MaxSizeMB sets the per-file rotation size, defaulting to 100 MB when zero.
	MaxSizeMB int `json:"maxSizeMB" mapstructure:"max_size_mb"`
	// MaxDays sets retention days for rotated files, defaulting to 7 when zero; backup count is unlimited.
	MaxDays int `json:"maxDays" mapstructure:"max_days"`
	// Compress enables asynchronous compression of rotated backups, disabled by default.
	Compress bool `json:"compress" mapstructure:"compress"`
}

func initService(cfg LogConfig, stdout, stderr io.Writer) (zerolog.Logger, func() error, error) {
	if stdout == nil || stderr == nil {
		return zerolog.Nop(), nil, errors.ErrInvalidArgument.New("xlog: console writers are required")
	}
	file, level, err := openLog(cfg, "service.log")
	if err != nil {
		return zerolog.Nop(), nil, err
	}
	console := &consoleWriter{
		stdout: zerolog.ConsoleWriter{Out: stdout, TimeFormat: time.RFC3339},
		stderr: zerolog.ConsoleWriter{Out: stderr, TimeFormat: time.RFC3339},
	}
	logger := zerolog.New(zerolog.MultiLevelWriter(file, console)).Level(level).With().Timestamp().Logger()
	return logger, file.Close, nil
}

// initAPILogger constructs an independent api.log JSON logger and close function without replacing service or global loggers.
func initAPILogger(cfg LogConfig) (zerolog.Logger, func() error, error) {
	file, level, err := openLog(cfg, "api.log")
	if err != nil {
		return zerolog.Nop(), nil, err
	}
	return zerolog.New(file).Level(level).With().Timestamp().Logger(), file.Close, nil
}

// openLog checks file writability at startup so a bad path fails initialization before the first log entry.
func openLog(cfg LogConfig, name string) (*rotatingWriter, zerolog.Level, error) {
	if cfg.Dir == "" || strings.ContainsAny(cfg.Prefix, `/\`) || cfg.MaxSizeMB < 0 || cfg.MaxDays < 0 {
		return nil, 0, errors.ErrInvalidArgument.New("xlog: invalid file configuration")
	}
	level := cfg.Level
	if level == "" {
		level = "info"
	}
	parsed, err := zerolog.ParseLevel(level)
	if err != nil {
		return nil, 0, errors.ErrInvalidArgument.New("xlog: invalid log level")
	}
	if cfg.MaxSizeMB == 0 {
		cfg.MaxSizeMB = 100
	}
	if cfg.MaxDays == 0 {
		cfg.MaxDays = 7
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, 0, errors.ErrInternal.Wrap(err, "xlog: create log directory")
	}
	path := filepath.Join(cfg.Dir, cfg.Prefix+name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, 0, errors.ErrInternal.Wrap(err, "xlog: open log file")
	}
	if err := f.Close(); err != nil {
		return nil, 0, errors.ErrInternal.Wrap(err, "xlog: close initial log file")
	}
	return &rotatingWriter{writer: &lumberjack.Logger{
		Filename: path, MaxSize: cfg.MaxSizeMB, MaxAge: cfg.MaxDays, Compress: cfg.Compress, LocalTime: true,
	}}, parsed, nil
}

// rotatingWriter prevents logs from reopening files after closure and retains close errors for repeated Close calls.
type rotatingWriter struct {
	mu       sync.Mutex
	writer   *lumberjack.Logger
	closed   bool
	closeErr error
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	return w.writer.Write(p)
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		w.closeErr = w.writer.Close()
	}
	return w.closeErr
}

type consoleWriter struct {
	mu     sync.Mutex
	stdout zerolog.ConsoleWriter
	stderr zerolog.ConsoleWriter
}

func (w *consoleWriter) Write(p []byte) (int, error) { return w.WriteLevel(zerolog.NoLevel, p) }

func (w *consoleWriter) WriteLevel(level zerolog.Level, p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if level >= zerolog.WarnLevel && level <= zerolog.PanicLevel {
		return w.stderr.Write(p)
	}
	return w.stdout.Write(p)
}
