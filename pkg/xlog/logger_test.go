package xlog_test

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vibeidle/morning/pkg/xlog"
)

type record struct {
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Time      time.Time `json:"time"`
	RequestID string    `json:"requestID"`
	Index     int       `json:"index"`
}

func TestLevelsAndStructuredContext(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	globalLevel, globalLoggerLevel := zerolog.GlobalLevel(), log.Logger.GetLevel()
	logger, err := xlog.New(&output, "")
	if err != nil {
		t.Fatal(err)
	}
	request := logger.With().Str("requestID", "synthetic-request").Logger()
	ctx := request.WithContext(t.Context())
	zerolog.Ctx(ctx).Debug().Msg("hidden")
	zerolog.Ctx(ctx).Info().Msg("accepted")
	zerolog.Ctx(ctx).Warn().Msg("warning")
	zerolog.Ctx(ctx).Error().Msg("failed")
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("unexpected output: %s", output.String())
	}
	for i, want := range []string{"info", "warn", "error"} {
		var got record
		if err := json.Unmarshal([]byte(lines[i]), &got); err != nil {
			t.Fatal(err)
		}
		if got.Level != want || got.RequestID != "synthetic-request" || got.Time.IsZero() {
			t.Fatalf("unexpected record: %+v", got)
		}
	}
	if zerolog.GlobalLevel() != globalLevel || log.Logger.GetLevel() != globalLoggerLevel {
		t.Fatal("global logging configuration changed")
	}
}

func TestIndependentLevels(t *testing.T) {
	t.Parallel()
	var first, second bytes.Buffer
	debug, err := xlog.New(&first, "debug")
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := xlog.New(&second, "disabled")
	if err != nil {
		t.Fatal(err)
	}
	debug.Debug().Msg("visible")
	disabled.Error().Msg("hidden")
	if first.Len() == 0 || second.Len() != 0 {
		t.Fatalf("logger levels interfered: %q / %q", first.String(), second.String())
	}
	for _, level := range []string{"trace", "info", "warn", "error", "fatal", "panic", "INFO"} {
		if _, err := xlog.New(io.Discard, level); err != nil {
			t.Errorf("level %q rejected: %v", level, err)
		}
	}
	if _, err := xlog.New(io.Discard, "synthetic-invalid-secret"); err == nil || strings.Contains(err.Error(), "synthetic-invalid-secret") {
		t.Fatalf("expected safe failure for invalid level: %v", err)
	}
	if _, err := xlog.New(nil, "info"); err == nil {
		t.Fatal("nil writer accepted")
	}
}

func TestConcurrentWrites(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	logger, err := xlog.New(&output, "info")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			child := logger.With().Int("index", i).Logger()
			child.Info().Msg("record")
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 100 {
		t.Fatalf("wrote %d records, want 100", len(lines))
	}
	seen := make(map[int]bool)
	for _, line := range lines {
		var got record
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("interleaved JSON: %v", err)
		}
		if got.Index < 0 || got.Index >= 100 || seen[got.Index] {
			t.Fatalf("duplicate or invalid record: %+v", got)
		}
		seen[got.Index] = true
	}
}
