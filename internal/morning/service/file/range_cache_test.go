package file

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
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
	resp, ok, err := rc.tryRead(t.Context(), t.Context(), "ch:takeover", fileID, http.MethodGet, http.Header{"Range": {"bytes=524284-524294"}}, fetch)
	if err != nil || !ok || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("cross-chunk read: ok=%v err=%v resp=%v", ok, err, resp)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(got) != "BBBBBBBBBBB" {
		t.Fatalf("cross-chunk stitched across generation boundary: got %q, want BBBBBBBBBBB", string(got))
	}
}

func TestRangeCacheOpenZeroSmallFileCoalesced(t *testing.T) {
	t.Parallel()
	const size = 300 << 10
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte((i*19 + 7) & 0xff)
	}
	rc := newRangeCache(4 << 20)
	fileID := base.NewFileID()
	var calls atomic.Int64
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
		if h.Get("Range") != "bytes=0-524287" {
			t.Errorf("unexpected Range header %q, want bytes=0-524287", h.Get("Range"))
		}
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return &http.Response{
			StatusCode: http.StatusPartialContent,
			Header: http.Header{
				"Content-Type":  {"video/mp4"},
				"Content-Range": {fmt.Sprintf("bytes 0-%d/%d", size-1, size)},
				"Etag":          {`"small-v1"`},
			},
			ContentLength: size,
			Body:          io.NopCloser(bytes.NewReader(payload)),
		}, nil
	}

	const waiters = 10
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	for i := range waiters {
		idx := i
		wg.Go(func() {
			resp, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:open-small", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
			if err != nil || !handled {
				errs <- fmt.Errorf("waiter %d: handled=%v err=%v", idx, handled, err)
				return
			}
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			if readErr != nil || resp.StatusCode != http.StatusPartialContent ||
				resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", size-1, size) ||
				resp.ContentLength != size ||
				!bytes.Equal(body, payload) {
				errs <- fmt.Errorf("waiter %d: code=%d cr=%q cl=%d len=%d readErr=%v", idx, resp.StatusCode, resp.Header.Get("Content-Range"), resp.ContentLength, len(body), readErr)
			}
		})
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("chunk 0 fetch did not start")
	}
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cold bytes=0- for <=512KiB file made %d upstream fetches, want 1", got)
	}
}

func TestRangeCacheOpenZeroLargeFileValidatedContinuation(t *testing.T) {
	t.Parallel()
	const size = 700 << 10
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte((i*29 + 11) & 0xff)
	}
	const etag = `"large-v1"`
	const lastMod = "Wed, 21 Oct 2026 07:28:00 GMT"

	rc := newRangeCache(4 << 20)
	fileID := base.NewFileID()
	var tailOpened atomic.Int64
	var chunk0Calls atomic.Int64

	fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
		rng := h.Get("Range")
		switch rng {
		case "bytes=0-524287":
			chunk0Calls.Add(1)
			slice := payload[:524288]
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header: http.Header{
					"Content-Type":  {"video/mp4"},
					"Content-Range": {fmt.Sprintf("bytes 0-524287/%d", size)},
					"Etag":          {etag},
					"Last-Modified": {lastMod},
				},
				ContentLength: int64(len(slice)),
				Body:          io.NopCloser(bytes.NewReader(slice)),
			}, nil
		case "bytes=524288-":
			tailOpened.Add(1)
			slice := payload[524288:]
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header: http.Header{
					"Content-Type":  {"video/mp4"},
					"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", size-1, size)},
					"Etag":          {etag},
					"Last-Modified": {lastMod},
				},
				ContentLength: int64(len(slice)),
				Body:          io.NopCloser(bytes.NewReader(slice)),
			}, nil
		default:
			return nil, fmt.Errorf("unexpected upstream range %q", rng)
		}
	}

	resp, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:open-large", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
	if err != nil || !handled {
		t.Fatalf("tryRead: handled=%v err=%v", handled, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", size-1, size) ||
		resp.ContentLength != size {
		t.Fatalf("response headers: code=%d cr=%q cl=%d", resp.StatusCode, resp.Header.Get("Content-Range"), resp.ContentLength)
	}

	// Read ALL 512 KiB of chunk 0 first; continuation must NOT open until chunk 0 is exhausted (C-1).
	prefix := make([]byte, 524288)
	if _, err := io.ReadFull(resp.Body, prefix); err != nil {
		t.Fatalf("read chunk 0 prefix: %v", err)
	}
	if !bytes.Equal(prefix, payload[:524288]) {
		t.Fatal("chunk 0 prefix bytes mismatch")
	}
	if got := tailOpened.Load(); got != 0 {
		t.Fatalf("continuation opened before chunk 0 finished writing: tailOpened=%d, want 0", got)
	}

	// Now read remaining tail bytes; continuation opens lazily and delivers exact tail.
	tail, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read continuation tail: %v", err)
	}
	if !bytes.Equal(tail, payload[524288:]) {
		t.Fatal("continuation tail bytes mismatch")
	}
	if chunk0Calls.Load() != 1 || tailOpened.Load() != 1 {
		t.Fatalf("calls: chunk0=%d tail=%d, want 1 each", chunk0Calls.Load(), tailOpened.Load())
	}

	// Early close before exhausting chunk 0 must NEVER open continuation.
	fileID2 := base.NewFileID()
	tailOpened.Store(0)
	resp2, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:open-large", fileID2, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
	if err != nil || !handled {
		t.Fatalf("tryRead early close: handled=%v err=%v", handled, err)
	}
	sniff := make([]byte, 16<<10)
	if _, err := io.ReadFull(resp2.Body, sniff); err != nil {
		t.Fatalf("read sniff: %v", err)
	}
	_ = resp2.Body.Close()
	if tailOpened.Load() != 0 {
		t.Fatalf("early close opened continuation: tailOpened=%d, want 0", tailOpened.Load())
	}
}

func TestRangeCacheOpenZeroContinuationValidationAbortsOnMismatch(t *testing.T) {
	t.Parallel()
	const size = 700 << 10
	dataA := bytes.Repeat([]byte("A"), size)
	dataB := bytes.Repeat([]byte("B"), size)

	cases := []struct {
		name      string
		tailResp  func() *http.Response
		wantAbort bool
	}{
		{
			name: "mismatched ETag",
			tailResp: func() *http.Response {
				slice := dataB[524288:]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", size-1, size)},
						"Etag":          {`"v2"`},
						"Last-Modified": {"Wed, 21 Oct 2026 07:28:00 GMT"},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}
			},
			wantAbort: true,
		},
		{
			name: "mismatched Last-Modified",
			tailResp: func() *http.Response {
				slice := dataB[524288:]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", size-1, size)},
						"Etag":          {`"v1"`},
						"Last-Modified": {"Thu, 22 Oct 2026 07:28:00 GMT"},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}
			},
			wantAbort: true,
		},
		{
			name: "mismatched totalSize",
			tailResp: func() *http.Response {
				newTotal := size + 1024
				slice := bytes.Repeat([]byte("B"), newTotal-524288)
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", newTotal-1, newTotal)},
						"Etag":          {`"v1"`},
						"Last-Modified": {"Wed, 21 Oct 2026 07:28:00 GMT"},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}
			},
			wantAbort: true,
		},
		{
			name: "non-206 status 200",
			tailResp: func() *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Etag":          {`"v1"`},
						"Last-Modified": {"Wed, 21 Oct 2026 07:28:00 GMT"},
					},
					ContentLength: int64(len(dataB)),
					Body:          io.NopCloser(bytes.NewReader(dataB)),
				}
			},
			wantAbort: true,
		},
		{
			name: "wrong Content-Range start offset",
			tailResp: func() *http.Response {
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Range": {fmt.Sprintf("bytes 0-%d/%d", size-1, size)},
						"Etag":          {`"v1"`},
						"Last-Modified": {"Wed, 21 Oct 2026 07:28:00 GMT"},
					},
					ContentLength: int64(len(dataB)),
					Body:          io.NopCloser(bytes.NewReader(dataB)),
				}
			},
			wantAbort: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rc := newRangeCache(4 << 20)
			fileID := base.NewFileID()
			fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
				if h.Get("Range") == "bytes=0-524287" {
					slice := dataA[:524288]
					return &http.Response{
						StatusCode: http.StatusPartialContent,
						Header: http.Header{
							"Content-Type":  {"video/mp4"},
							"Content-Range": {fmt.Sprintf("bytes 0-524287/%d", size)},
							"Etag":          {`"v1"`},
							"Last-Modified": {"Wed, 21 Oct 2026 07:28:00 GMT"},
						},
						ContentLength: int64(len(slice)),
						Body:          io.NopCloser(bytes.NewReader(slice)),
					}, nil
				}
				return tc.tailResp(), nil
			}

			resp, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:c1-abort", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
			if err != nil || !handled {
				t.Fatalf("tryRead: handled=%v err=%v", handled, err)
			}
			defer resp.Body.Close()

			body, readErr := io.ReadAll(resp.Body)
			if !stderrors.Is(readErr, errRangeContinuationMismatch) {
				t.Fatalf("readErr = %v, want errRangeContinuationMismatch", readErr)
			}
			if bytes.Contains(body, []byte("B")) {
				t.Fatal("spliced bytes from mismatched second version into stream")
			}
			if len(body) != 524288 {
				t.Fatalf("read %d bytes before abort, want 524288 (chunk 0 only)", len(body))
			}
			if rc.getMeta(rangeMetaKey{scope: "ch:c1-abort", fileID: fileID}) != nil {
				t.Fatal("stale meta was not evicted after continuation mismatch")
			}
		})
	}
}

func TestRangeCacheOpenZeroPassthroughDirectAndUncacheable(t *testing.T) {
	t.Parallel()
	rc := newRangeCache(4 << 20)

	// 302 redirect passthrough.
	resp302, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:pt", base.NewFileID(), http.MethodGet, http.Header{"Range": {"bytes=0-"}}, func(context.Context, http.Header) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://cdn.example.com/clip.mp4"}},
			Body:       io.NopCloser(bytes.NewReader([]byte("redir"))),
		}, nil
	})
	if err != nil || !handled || resp302.StatusCode != http.StatusFound || resp302.Header.Get("Location") != "https://cdn.example.com/clip.mp4" {
		t.Fatalf("302 passthrough: handled=%v err=%v resp=%v", handled, err, resp302)
	}
	_ = resp302.Body.Close()

	// 416 passthrough.
	resp416, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:pt", base.NewFileID(), http.MethodGet, http.Header{"Range": {"bytes=0-"}}, func(context.Context, http.Header) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusRequestedRangeNotSatisfiable,
			Header:     http.Header{"Content-Range": {"bytes */0"}},
			Body:       io.NopCloser(bytes.NewReader([]byte("empty"))),
		}, nil
	})
	if err != nil || !handled || resp416.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("416 passthrough: handled=%v err=%v resp=%v", handled, err, resp416)
	}
	_ = resp416.Body.Close()

	// Uncacheable 200 (ignore-range) -> handled=false so caller preserves direct passthrough.
	resp200, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:pt", base.NewFileID(), http.MethodGet, http.Header{"Range": {"bytes=0-"}}, func(context.Context, http.Header) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"video/mp4"}},
			Body:       io.NopCloser(bytes.NewReader([]byte("full"))),
		}, nil
	})
	if err != nil || handled || resp200 != nil {
		t.Fatalf("uncacheable 200 passthrough: handled=%v err=%v resp=%v, want handled=false", handled, err, resp200)
	}

	// Uncacheable Cache-Control: no-store -> handled=false so caller preserves direct passthrough.
	respNoStore, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:pt", base.NewFileID(), http.MethodGet, http.Header{"Range": {"bytes=0-"}}, func(context.Context, http.Header) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusPartialContent,
			Header: http.Header{
				"Content-Range": {"bytes 0-3/4"},
				"Cache-Control": {"private, no-store"},
			},
			Body: io.NopCloser(bytes.NewReader([]byte("abcd"))),
		}, nil
	})
	if err != nil || handled || respNoStore != nil {
		t.Fatalf("no-store passthrough: handled=%v err=%v resp=%v, want handled=false", handled, err, respNoStore)
	}
}

func TestRangeCacheOpenZeroContinuationAbortsOnGenerationInvalidation(t *testing.T) {
	t.Parallel()
	const size = 700 << 10
	dataA := bytes.Repeat([]byte("A"), size)
	dataB := bytes.Repeat([]byte("B"), size)

	t.Run("invalidated before continuation opens", func(t *testing.T) {
		t.Parallel()
		rc := newRangeCache(4 << 20)
		fileID := base.NewFileID()
		var tailCalls atomic.Int64

		fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
			switch h.Get("Range") {
			case "bytes=0-524287":
				slice := dataA[:524288]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Type":  {"video/mp4"},
						"Content-Range": {fmt.Sprintf("bytes 0-524287/%d", size)},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}, nil
			case "bytes=524288-":
				tailCalls.Add(1)
				slice := dataB[524288:]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Type":  {"video/mp4"},
						"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", size-1, size)},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}, nil
			default:
				return nil, fmt.Errorf("unexpected range %q", h.Get("Range"))
			}
		}

		resp, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:m1-pre", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
		if err != nil || !handled {
			t.Fatalf("tryRead: handled=%v err=%v", handled, err)
		}
		defer resp.Body.Close()

		prefix := make([]byte, 524288)
		if _, err := io.ReadFull(resp.Body, prefix); err != nil {
			t.Fatalf("read prefix: %v", err)
		}
		if !bytes.Equal(prefix, dataA[:524288]) {
			t.Fatal("prefix mismatch")
		}

		// Simulate channel disconnect/eviction before continuation opens.
		rc.evictScope("ch:m1-pre")

		tail, readErr := io.ReadAll(resp.Body)
		if !stderrors.Is(readErr, errRangeContinuationMismatch) {
			t.Fatalf("readErr = %v, want errRangeContinuationMismatch", readErr)
		}
		if len(tail) != 0 {
			t.Fatalf("delivered %d tail bytes after generation invalidation, want 0", len(tail))
		}
		if got := tailCalls.Load(); got != 0 {
			t.Fatalf("continuation upstream called %d times after pre-fetch invalidation, want 0", got)
		}
	})

	t.Run("invalidated while continuation fetch is in-flight", func(t *testing.T) {
		t.Parallel()
		rc := newRangeCache(4 << 20)
		fileID := base.NewFileID()
		var tailBodyClosed atomic.Bool

		fetch := func(_ context.Context, h http.Header) (*http.Response, error) {
			switch h.Get("Range") {
			case "bytes=0-524287":
				slice := dataA[:524288]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Type":  {"video/mp4"},
						"Content-Range": {fmt.Sprintf("bytes 0-524287/%d", size)},
					},
					ContentLength: int64(len(slice)),
					Body:          io.NopCloser(bytes.NewReader(slice)),
				}, nil
			case "bytes=524288-":
				// Simulate channel disconnect + reconnect happening mid-fetch, returning equal-length B without ETag/Last-Modified.
				rc.evictScope("ch:m1-inflight")
				slice := dataB[524288:]
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header: http.Header{
						"Content-Type":  {"video/mp4"},
						"Content-Range": {fmt.Sprintf("bytes 524288-%d/%d", size-1, size)},
					},
					ContentLength: int64(len(slice)),
					Body: &trackCloseReader{
						r:      bytes.NewReader(slice),
						closed: &tailBodyClosed,
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected range %q", h.Get("Range"))
			}
		}

		resp, handled, err := rc.tryRead(t.Context(), t.Context(), "ch:m1-inflight", fileID, http.MethodGet, http.Header{"Range": {"bytes=0-"}}, fetch)
		if err != nil || !handled {
			t.Fatalf("tryRead: handled=%v err=%v", handled, err)
		}
		defer resp.Body.Close()

		prefix := make([]byte, 524288)
		if _, err := io.ReadFull(resp.Body, prefix); err != nil {
			t.Fatalf("read prefix: %v", err)
		}

		tail, readErr := io.ReadAll(resp.Body)
		if !stderrors.Is(readErr, errRangeContinuationMismatch) {
			t.Fatalf("readErr = %v, want errRangeContinuationMismatch", readErr)
		}
		if len(tail) != 0 {
			t.Fatalf("spliced %d bytes from replacement generation, want 0", len(tail))
		}
		if !tailBodyClosed.Load() {
			t.Fatal("continuation response body was not closed on generation mismatch")
		}
	})
}

type trackCloseReader struct {
	r      io.Reader
	closed *atomic.Bool
}

func (t *trackCloseReader) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *trackCloseReader) Close() error {
	t.closed.Store(true)
	return nil
}
