package xlog

import (
	"context"
	stderrors "errors"
	"io"
	"os"
	"sync"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
)

// Loggers owns service and API log lifecycles together without storing request contexts.
// Service is for startup and background logs; requests use zerolog.Ctx(ctx) or FromCtx(ctx).
// Construct it with Open; do not copy the instance or modify Service afterward. Derive component loggers with Service.With().
type Loggers struct {
	// Service handles process and background logs; derive component fields through With without modifying this field directly.
	Service zerolog.Logger
	api     zerolog.Logger
	close   func() error
}

// Open initializes service and API logs together. Nonempty Dir enables rotating files and service console output;
// empty Dir writes both JSON streams to stderr for containers, distinguished by the log field.
// The streams share a lock on stderr to keep concurrent records from interleaving.
// Instances are independent and do not change global zerolog state. Call Close after stopping log producers.
func Open(cfg LogConfig) (*Loggers, error) {
	return open(cfg, os.Stdout, os.Stderr)
}

func open(cfg LogConfig, stdout, stderr io.Writer) (*Loggers, error) {
	var service, api zerolog.Logger
	var close func() error
	if cfg.Dir == "" {
		if cfg.Prefix != "" || cfg.MaxSizeMB != 0 || cfg.MaxDays != 0 || cfg.Compress {
			return nil, errors.ErrInvalidArgument.New("xlog: file options require a log directory")
		}
		if stderr == nil {
			return nil, errors.ErrInvalidArgument.New("xlog: output writer is required")
		}
		shared := zerolog.SyncWriter(stderr)
		var err error
		service, err = New(shared, cfg.Level)
		if err != nil {
			return nil, err
		}
		api = service
		close = func() error { return nil }
	} else {
		var err error
		var closeService, closeAPI func() error
		service, closeService, err = initService(cfg, stdout, stderr)
		if err != nil {
			return nil, err
		}
		api, closeAPI, err = initAPILogger(cfg)
		if err != nil {
			return nil, stderrors.Join(err, closeService())
		}
		close = func() error { return stderrors.Join(closeAPI(), closeService()) }
	}
	return &Loggers{
		Service: service.With().Str("log", "service").Logger(),
		api:     api.With().Str("log", "api").Logger(),
		close:   sync.OnceValue(close),
	}, nil
}

// Close closes files owned by Open and returns all close errors; repeated calls return the same result.
// Stop log producers first; it does not wait for rotation compression or expired-file cleanup and does not close standard output streams.
func (l *Loggers) Close() error { return l.close() }

// WithRequest binds service logging and request correlation, generating an ID or inheriting a valid upstream ID.
// Pass an upstream correlation ID only when trusted; external entry points can pass an empty string to force a new ID.
// ctx cancellation and deadlines remain unchanged; business calls propagate the returned context.
func (l *Loggers) WithRequest(ctx context.Context, reqID string) context.Context {
	return withLogger(ctx, newRequestLogger(l.Service, reqID))
}

// API returns an access logger with the same reqID. Callers record boundary fields such as method/path/status,
// never raw query strings, authentication headers, or request bodies. No reqID is attached without a request context.
func (l *Loggers) API(ctx context.Context) *zerolog.Logger {
	logger := l.api
	if reqID := ReqID(ctx); reqID != "" {
		logger = logger.With().Str(FieldReqID, reqID).Logger()
	}
	return &logger
}
