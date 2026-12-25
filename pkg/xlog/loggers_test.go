package xlog

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/id"
)

func readRecords(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if _, ok := record["reqId"]; ok {
			t.Fatal("legacy field emitted")
		}
		records = append(records, record)
	}
	return records
}

func TestOpenCorrelatesFilesAcrossConcurrentRequests(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	logs, err := open(LogConfig{Dir: dir}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
	})
	logs.Service.Info().Msg("startup")
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			ctx := logs.WithRequest(t.Context(), "")
			zerolog.Ctx(ctx).Info().Msg("business")
			FromCtx(ctx).Info().Msg("wrapper")
			logs.API(ctx).Info().Int("status", 200).Msg("request completed")
		})
	}
	wg.Wait()
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	serviceData, err := os.ReadFile(filepath.Join(dir, "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	apiData, err := os.ReadFile(filepath.Join(dir, "api.log"))
	if err != nil {
		t.Fatal(err)
	}
	service := readRecords(t, serviceData)
	api := readRecords(t, apiData)
	if len(service) != 65 || len(api) != 32 {
		t.Fatalf("records lost: service=%d api=%d", len(service), len(api))
	}
	if _, ok := service[0][FieldReqID]; ok {
		t.Fatal("startup has invented request ID")
	}
	counts := make(map[string]int)
	for _, record := range service[1:] {
		reqID, ok := record[FieldReqID].(string)
		if !ok || !id.ValidTypeID(reqID, "req") || record["log"] != "service" {
			t.Fatalf("service correlation lost: %v", record)
		}
		counts[reqID]++
	}
	for _, record := range api {
		reqID, ok := record[FieldReqID].(string)
		if !ok || counts[reqID] != 2 || record["log"] != "api" {
			t.Fatalf("API correlation differs: %v", record)
		}
		delete(counts, reqID)
	}
	if len(counts) != 0 {
		t.Fatal("requests leaked across API and service logs")
	}
}

func TestOpenContainerContextAndUpstream(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	logs, err := open(LogConfig{}, nil, &output)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	parent, cancel := context.WithTimeout(t.Context(), time.Hour)
	deadline, _ := parent.Deadline()
	ctx := logs.WithRequest(parent, "external-request-1")
	cancel()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
		t.Fatalf("request deadline = %v, want %v", got, deadline)
	}
	if ctx.Err() != context.Canceled || ReqID(ctx) != "external-request-1" {
		t.Fatal("upstream ID or cancellation lost")
	}
	zerolog.Ctx(ctx).Info().Msg("service")
	logs.API(ctx).Info().Msg("api")
	logs.API(t.Context()).Info().Msg("outside request")
	records := readRecords(t, output.Bytes())
	if len(records) != 3 || records[0][FieldReqID] != "external-request-1" || records[1][FieldReqID] != records[0][FieldReqID] {
		t.Fatal(records)
	}
	if _, ok := records[2][FieldReqID]; ok {
		t.Fatal("request scope leaked")
	}
	if ReqID(t.Context()) != "" {
		t.Fatal("unbound context has request")
	}
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := output.WriteString("still owned by caller"); err != nil {
		t.Fatal(err)
	}
}

func TestOpenPartialFailureAndRetry(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	dir := t.TempDir()
	blocked := filepath.Join(dir, "api.log")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if logs, err := open(LogConfig{Dir: dir}, &output, &output); err == nil || logs != nil {
		t.Fatal("partial initialization returned live instance")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	logs, err := open(LogConfig{Dir: dir}, &output, &output)
	if err != nil {
		t.Fatal(err)
	}
	logs.API(logs.WithRequest(t.Context(), "")).Info().Msg("retry")
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(blocked)
	if err != nil || !strings.Contains(string(data), "retry") {
		t.Fatal("retry failed", err)
	}
	for _, cfg := range []LogConfig{{Level: "invalid"}, {Prefix: "ignored-"}, {MaxSizeMB: 1}, {MaxDays: 1}, {Compress: true}, {Dir: dir, Prefix: "../escape"}} {
		if logs, err := open(cfg, &output, &output); err == nil || logs != nil {
			t.Fatal("invalid configuration accepted", cfg)
		}
	}
}

func TestOpenContainerConcurrentStreams(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	logs, err := open(LogConfig{}, nil, &output)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			ctx := logs.WithRequest(t.Context(), "")
			zerolog.Ctx(ctx).Info().Msg("service")
			logs.API(ctx).Info().Msg("api")
		})
	}
	wg.Wait()
	if len(readRecords(t, output.Bytes())) != 200 {
		t.Fatal("shared writer interleaved records")
	}
}

func TestDisabledRequestDoesNotFallBackToGlobalLogger(t *testing.T) {
	// test:serial writes process-wide zerolog.DefaultContextLogger
	var local, global bytes.Buffer
	previous := zerolog.DefaultContextLogger
	fallback := zerolog.New(&global)
	zerolog.DefaultContextLogger = &fallback
	t.Cleanup(func() { zerolog.DefaultContextLogger = previous })
	logs, err := open(LogConfig{Level: "disabled"}, nil, &local)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	ctx := logs.WithRequest(t.Context(), "disabled-request")
	zerolog.Ctx(ctx).Info().Msg("must be disabled")
	FromCtx(ctx).Info().Msg("also disabled")
	logs.API(ctx).Info().Msg("access disabled")
	if local.Len() != 0 || global.Len() != 0 || zerolog.Ctx(ctx).GetLevel() != zerolog.Disabled {
		t.Fatal("disabled request used fallback logger")
	}
	zerolog.Ctx(t.Context()).Info().Msg("fallback active")
	if !strings.Contains(global.String(), "fallback active") {
		t.Fatal("fallback control not exercised")
	}
}
