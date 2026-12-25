package file

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestRangeCacheScopeIsolationAndBoundedGenMap(t *testing.T) {
	t.Parallel()
	rc := newRangeCache(4 << 20)
	sharedID := base.NewFileID()

	fetchScope := func(payload []byte, etag string) func(context.Context, http.Header) (*http.Response, error) {
		return func(_ context.Context, _ http.Header) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header: http.Header{
					"Content-Type":  {"video/mp4"},
					"Content-Range": {fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload))},
					"ETag":          {etag},
				},
				ContentLength: int64(len(payload)),
				Body:          io.NopCloser(bytes.NewReader(payload)),
			}, nil
		}
	}

	respA, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:alpha", sharedID, http.MethodGet, http.Header{"Range": {"bytes=0-3"}}, fetchScope([]byte("AAAA"), `"a"`))
	if err != nil || !ok || respA.StatusCode != http.StatusPartialContent {
		t.Fatalf("scope alpha: ok=%v err=%v resp=%v", ok, err, respA)
	}
	bodyA, _ := io.ReadAll(respA.Body)
	_ = respA.Body.Close()
	if string(bodyA) != "AAAA" {
		t.Fatalf("scope alpha body=%q, want AAAA", string(bodyA))
	}

	respB, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:beta", sharedID, http.MethodGet, http.Header{"Range": {"bytes=0-3"}}, fetchScope([]byte("BBBB"), `"b"`))
	if err != nil || !ok || respB.StatusCode != http.StatusPartialContent {
		t.Fatalf("scope beta: ok=%v err=%v resp=%v", ok, err, respB)
	}
	bodyB, _ := io.ReadAll(respB.Body)
	_ = respB.Body.Close()
	if string(bodyB) != "BBBB" {
		t.Fatalf("scope beta body=%q, want BBBB", string(bodyB))
	}

	rc.evictScope("ch:alpha")
	respBAgain, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:beta", sharedID, http.MethodGet, http.Header{"Range": {"bytes=0-3"}}, func(context.Context, http.Header) (*http.Response, error) {
		t.Fatal("scope beta should remain cached when alpha is evicted")
		return nil, nil
	})
	if err != nil || !ok {
		t.Fatalf("scope beta cached read: ok=%v err=%v", ok, err)
	}
	bodyBAgain, _ := io.ReadAll(respBAgain.Body)
	_ = respBAgain.Body.Close()
	if string(bodyBAgain) != "BBBB" {
		t.Fatalf("scope beta cached body=%q, want BBBB", string(bodyBAgain))
	}

	for i := range 1500 {
		fid := base.NewFileID()
		r, hit, err := rc.tryRead(t.Context(), t.Context(), "ch:churn", fid, http.MethodGet, http.Header{"Range": {"bytes=0-0"}}, fetchScope([]byte("x"), fmt.Sprintf(`"%d"`, i)))
		if err != nil || !hit {
			t.Fatalf("churn %d: hit=%v err=%v", i, hit, err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}

	rc.mu.Lock()
	genLen := len(rc.fileGen)
	activeLen := len(rc.active)
	metaLen := len(rc.metaMap)
	rc.mu.Unlock()
	if activeLen != 0 {
		t.Fatalf("active flights leaked: %d", activeLen)
	}
	if metaLen > rc.metaCap || genLen > rc.metaCap {
		t.Fatalf("unbounded map growth: metaLen=%d genLen=%d cap=%d", metaLen, genLen, rc.metaCap)
	}
}

func TestRangeCacheCrossChunkGenerationMismatch(t *testing.T) {
	t.Parallel()
	const size = 600 << 10
	dataA := bytes.Repeat([]byte("A"), size)
	dataB := bytes.Repeat([]byte("B"), size)

	rc := newRangeCache(4 << 20)
	baseTime := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	nowCalls := 0
	armed := false
	curData := dataA
	rc.now = func() time.Time {
		if !armed {
			return baseTime
		}
		nowCalls++
		if nowCalls >= 3 {
			curData = dataB
			return baseTime.Add(defaultRangeCacheTTL + time.Second)
		}
		return baseTime
	}

	fileID := base.NewFileID()
	fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
		spec, ok := parseSingleByteRange(h.Get("Range"))
		if !ok || spec.kind != rangeBounded {
			t.Fatalf("unexpected chunk range %q", h.Get("Range"))
		}
		end := min(spec.end, int64(len(curData))-1)
		slice := curData[spec.start : end+1]
		return &http.Response{
			StatusCode: http.StatusPartialContent,
			Header: http.Header{
				"Content-Type":  {"video/mp4"},
				"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", spec.start, end, len(curData))},
			},
			ContentLength: int64(len(slice)),
			Body:          io.NopCloser(bytes.NewReader(slice)),
		}, nil
	}

	warm, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:takeover", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-1"}}, fetch)
	if err != nil || !ok || warm.StatusCode != http.StatusPartialContent {
		t.Fatalf("warm chunk 0: ok=%v err=%v resp=%v", ok, err, warm)
	}
	warmBody, _ := io.ReadAll(warm.Body)
	_ = warm.Body.Close()
	if string(warmBody) != "AA" {
		t.Fatalf("warm chunk 0 body=%q, want AA", string(warmBody))
	}

	armed = true
	resp, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:takeover", fileID, http.MethodGet, http.Header{"Range": {"bytes=262140-262150"}}, fetch)
	if err != nil || !ok || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("cross-chunk read: ok=%v err=%v resp=%v", ok, err, resp)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(got) != "BBBBBBBBBBB" {
		t.Fatalf("cross-chunk stitched across generation boundary: got %q, want BBBBBBBBBBB", string(got))
	}
}
