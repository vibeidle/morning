package xlog

import (
	"bytes"
	"compress/gzip"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestServiceOutputsAndIndependentAPI(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	cfg := LogConfig{Dir: filepath.Join(t.TempDir(), "logs"), Prefix: "instance-", Level: "trace"}
	globalLevel := log.Logger.GetLevel()
	logger, closeService, err := initService(cfg, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closeService(); err != nil {
			t.Error(err)
		}
	})
	for _, level := range []zerolog.Level{zerolog.TraceLevel, zerolog.DebugLevel, zerolog.InfoLevel, zerolog.WarnLevel, zerolog.ErrorLevel} {
		logger.WithLevel(level).Msg(level.String() + "-record")
	}
	for _, name := range []string{"trace", "debug", "info"} {
		if !strings.Contains(stdout.String(), name+"-record") || strings.Contains(stderr.String(), name+"-record") {
			t.Fatal("low level routing")
		}
	}
	if !strings.Contains(stderr.String(), "error-record") || strings.Contains(stdout.String(), "error-record") || !strings.Contains(stderr.String(), "warn-record") || strings.Contains(stdout.String(), "warn-record") {
		t.Fatal("high level routing")
	}
	api, closeAPI, err := initAPILogger(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closeAPI(); err != nil {
			t.Error(err)
		}
	})
	api.Info().Msg("api-only")
	if err := closeAPI(); err != nil {
		t.Fatal(err)
	}
	logger.Info().Msg("service-after-api-close")
	if err := closeService(); err != nil {
		t.Fatal(err)
	}
	if err := closeService(); err != nil {
		t.Fatal(err)
	}
	serviceData, err := os.ReadFile(filepath.Join(cfg.Dir, "instance-service.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serviceData), "api-only") || !strings.Contains(string(serviceData), "service-after-api-close") {
		t.Fatal("log destinations mixed")
	}
	for line := range bytes.SplitSeq(bytes.TrimSpace(serviceData), []byte("\n")) {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil || record["time"] == nil {
			t.Fatal("invalid JSON record", err)
		}
	}
	apiData, err := os.ReadFile(filepath.Join(cfg.Dir, "instance-api.log"))
	if err != nil || !strings.Contains(string(apiData), "api-only") || strings.Contains(string(apiData), "service-after-api-close") {
		t.Fatal("API file", err)
	}
	if log.Logger.GetLevel() != globalLevel {
		t.Fatal("global logger changed")
	}
}

func TestFileRotationCompressionAndRetention(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "service-2000-01-01T00-00-00.000.log")
	if err := os.WriteFile(oldPath, []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	w, _, err := openLog(LogConfig{Dir: dir, MaxSizeMB: 1, MaxDays: 1, Compress: true}, "service.log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	payload := bytes.Repeat([]byte("a"), 700000)
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.Repeat([]byte("b"), 700000)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var archived bool
	for time.Now().Before(deadline) {
		paths, err := filepath.Glob(filepath.Join(dir, "service-*.log.gz"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			gz, err := gzip.NewReader(f)
			if err == nil {
				data, readErr := io.ReadAll(gz)
				closeErr := gz.Close()
				archived = readErr == nil && closeErr == nil && bytes.Equal(data, payload)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		_, err = os.Stat(oldPath)
		if archived && stderrors.Is(err, os.ErrNotExist) {
			break
		}
		<-time.After(10 * time.Millisecond)
	}
	if !archived {
		t.Fatal("compressed rotation not completed")
	}
	if _, err := os.Stat(oldPath); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatal("expired backup retained")
	}
	if _, err := w.Write([]byte("after-close")); !stderrors.Is(err, os.ErrClosed) {
		t.Fatal("closed file reopened")
	}
	data, err := os.ReadFile(filepath.Join(dir, "service.log"))
	if err != nil || !bytes.Equal(data, bytes.Repeat([]byte("b"), 700000)) {
		t.Fatal("current file corrupted", err)
	}
}

func TestLogInitializationFailureAndDefaults(t *testing.T) {
	t.Parallel()
	for _, cfg := range []LogConfig{{}, {Dir: t.TempDir(), Prefix: "../escape"}, {Dir: t.TempDir(), Level: "invalid"}, {Dir: t.TempDir(), MaxSizeMB: -1}, {Dir: t.TempDir(), MaxDays: -1}} {
		if _, close, err := initService(cfg, io.Discard, io.Discard); err == nil || close != nil {
			t.Fatal("invalid config accepted")
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "service.log"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, close, err := initService(LogConfig{Dir: dir}, io.Discard, io.Discard); err == nil || close != nil {
		t.Fatal("invalid destination accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, close, err := initAPILogger(LogConfig{Dir: file}); err == nil || close != nil {
		t.Fatal("file accepted as log directory")
	}
	defaultsDir := t.TempDir()
	log, closeLog, err := initAPILogger(LogConfig{Dir: defaultsDir})
	if err != nil {
		t.Fatal(err)
	}
	log.Debug().Msg("hidden-debug")
	log.Info().Msg("visible-info")
	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(defaultsDir, "api.log")); err != nil || !bytes.Contains(data, []byte("visible-info")) || bytes.Contains(data, []byte("hidden-debug")) {
		t.Fatalf("default log level: %s, %v", data, err)
	}
	var stdout, stderr bytes.Buffer
	console := &consoleWriter{stdout: zerolog.ConsoleWriter{Out: &stdout}, stderr: zerolog.ConsoleWriter{Out: &stderr}}
	if _, err := console.Write([]byte(`{"message":"unleveled"}`)); err != nil || stdout.Len() == 0 || stderr.Len() != 0 {
		t.Fatal("unleveled output", err)
	}
}
