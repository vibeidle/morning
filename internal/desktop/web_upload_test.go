package desktop

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebUploadHandlesAreOpaqueSingleUseAndWindowBound(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "synthetic.txt")
	if err := os.WriteFile(path, []byte("synthetic file"), 0600); err != nil {
		t.Fatal(err)
	}
	bridge := &WebBridge{}
	issued, err := bridge.issueWebFiles(t.Context(), 11, []string{path})
	if err != nil || len(issued) != 1 {
		t.Fatalf("issue handles = %+v, %v", issued, err)
	}
	issuedAgain, err := bridge.issueWebFiles(t.Context(), 11, []string{path})
	if err != nil || issuedAgain[0].Handle == issued[0].Handle || issued[0].Handle == path {
		t.Fatalf("handle is not independently opaque: first=%+v second=%+v error=%v", issued, issuedAgain, err)
	}
	if file, ok := bridge.takeWebFile(12, issued[0].Handle); ok || file.path != "" {
		t.Fatalf("another window consumed the handle: %+v, %v", file, ok)
	}
	if file, ok := bridge.takeWebFile(11, path); ok || file.path != "" {
		t.Fatalf("page-supplied path was accepted: %+v, %v", file, ok)
	}
	file, ok := bridge.takeWebFile(11, issued[0].Handle)
	if !ok || file.path != path || file.info.Size() != int64(len("synthetic file")) {
		t.Fatalf("issued file = %+v, %v", file, ok)
	}
	if file, ok := bridge.takeWebFile(11, issued[0].Handle); ok || file.path != "" {
		t.Fatalf("reused handle was accepted: %+v, %v", file, ok)
	}
}

func TestWebUploadStreamsOnceAndRefusesUnissuedHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.txt")
	if err := os.WriteFile(path, []byte("synthetic file"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get("X-File-Name"); got != "synthetic.txt" {
			t.Errorf("upload name = %q", got)
		}
		data, err := io.ReadAll(request.Body)
		if err != nil || string(data) != "synthetic file" {
			t.Errorf("uploaded bytes = %q, %v", data, err)
		}
		requests <- string(data)
		writer.Header().Set("content-type", "application/json")
		_, _ = writer.Write([]byte(`{"code":"ok","data":{"id":"uploaded"}}`))
	}))
	defer server.Close()
	bridge := &WebBridge{client: &http.Client{Transport: redirectUploadTransport{base: server.URL}}}
	issued, err := bridge.issueWebFiles(t.Context(), 11, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	var frames []WebUploadFrame
	for _, attempt := range []struct {
		name   string
		window int
		handle string
	}{
		{"other window", 12, issued[0].Handle},
		{"path string", 11, path},
		{"forged handle", 11, strings.Repeat("a", 48)},
	} {
		if err := bridge.uploadIssuedFile(t.Context(), attempt.window, attempt.handle, "", "", func(WebUploadFrame) error { return nil }); err == nil {
			t.Fatalf("accepted %s", attempt.name)
		}
	}
	if err := bridge.uploadIssuedFile(t.Context(), 11, issued[0].Handle, "", "", func(frame WebUploadFrame) error { frames = append(frames, frame); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(frames) < 2 || frames[0].Progress != 14 || frames[len(frames)-1].Response == nil {
		t.Fatalf("completion frames = %+v", frames)
	}
	if err := bridge.uploadIssuedFile(t.Context(), 11, issued[0].Handle, "", "", func(WebUploadFrame) error { return nil }); err == nil {
		t.Fatal("reused handle was accepted")
	}
	if got := len(requests); got != 1 {
		t.Fatalf("upload requests = %d, want 1", got)
	}
}

type uploadRoundTrip func(*http.Request) (*http.Response, error)

func (roundTrip uploadRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestWebUploadCancellationStopsRequestAndRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cancel.txt")
	if err := os.WriteFile(path, []byte("keep reading"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reached := false
	client := &http.Client{Transport: uploadRoundTrip(func(request *http.Request) (*http.Response, error) {
		reached = true
		defer request.Body.Close()
		prefix := make([]byte, 4)
		if _, err := io.ReadFull(request.Body, prefix); err != nil || string(prefix) != "keep" {
			t.Fatalf("read before cancellation = %q, %v", prefix, err)
		}
		cancel()
		if err := request.Context().Err(); !errors.Is(err, context.Canceled) {
			t.Errorf("HTTP request after cancellation = %v", err)
		}
		if n, err := request.Body.Read(prefix); n != 0 || !errors.Is(err, context.Canceled) {
			t.Errorf("disk read after cancellation = %d bytes, %v", n, err)
		}
		return nil, ctx.Err()
	})}
	bridge := &WebBridge{client: client}
	issued, err := bridge.issueWebFiles(t.Context(), 11, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	err = bridge.uploadIssuedFile(ctx, 11, issued[0].Handle, "", "", func(frame WebUploadFrame) error {
		if frame.Response != nil {
			t.Error("canceled upload reported success")
		}
		return nil
	})
	if !reached || !errors.Is(err, context.Canceled) {
		t.Fatalf("upload after cancellation: request started=%v, error=%v", reached, err)
	}
}

type redirectUploadTransport struct{ base string }

func (transport redirectUploadTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.URL.Host = strings.TrimPrefix(transport.base, "http://")
	return http.DefaultTransport.RoundTrip(clone)
}

func TestWebUploadBytesRejectsOversizeBeforeSending(t *testing.T) {
	const limit = 32
	for _, size := range []int{limit, limit + 1} {
		encoded := base64.StdEncoding.EncodeToString(make([]byte, size))
		data, err := decodeWebMemoryUpload(encoded, limit)
		if (err == nil) != (size == limit) || err == nil && len(data) != size {
			t.Fatalf("decoded %d-byte memory upload: bytes=%d error=%v", size, len(data), err)
		}
	}
}

func TestWebUploadForwardsViewIdentityAndScopeHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "readonly.txt")
	if err := os.WriteFile(path, []byte("from-readonly-widget"), 0600); err != nil {
		t.Fatal(err)
	}
	var seen []struct{ view, scope string }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, struct{ view, scope string }{
			view:  r.Header.Get("X-Morning-View"),
			scope: r.Header.Get("X-Morning-View-Scope"),
		})
		if strings.Contains(r.Header.Get("X-Morning-View-Scope"), "write=0") {
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"common.permission_denied","message":"Read-only view cannot upload"}`))
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"uploaded"}}`))
	}))
	defer server.Close()

	bridge := &WebBridge{client: &http.Client{Transport: redirectUploadTransport{base: server.URL}}}
	issued, err := bridge.issueWebFiles(t.Context(), 11, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	var handleResp *WebResponse
	if err := bridge.uploadIssuedFile(t.Context(), 11, issued[0].Handle, "plugin:board-widget", "table=node_table_a;write=0", func(frame WebUploadFrame) error {
		if frame.Response != nil {
			handleResp = frame.Response
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if handleResp == nil || handleResp.Status != http.StatusForbidden {
		t.Fatalf("handle upload response = %+v, want 403", handleResp)
	}

	var bytesResp WebResponse
	if err := bridge.uploadWebFile(t.Context(), "blob.txt", "text/plain", 4, strings.NewReader("data"), "plugin:board-widget", "table=node_table_a;write=0", func(result WebResponse) error {
		bytesResp = result
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if bytesResp.Status != http.StatusForbidden {
		t.Fatalf("bytes upload response = %+v, want 403", bytesResp)
	}
	if len(seen) != 2 {
		t.Fatalf("captured requests = %d, want 2", len(seen))
	}
	for i, got := range seen {
		if got.view != "plugin:board-widget" || got.scope != "table=node_table_a;write=0" {
			t.Fatalf("request %d headers = %+v, want plugin:board-widget + table=node_table_a;write=0", i, got)
		}
	}
}

func TestWebUploadHandlesRefuseDirectories(t *testing.T) {
	root := t.TempDir()
	bridge := &WebBridge{}
	if files, err := bridge.issueWebFiles(t.Context(), 1, []string{root}); err == nil || len(files) != 0 {
		t.Fatalf("directory was issued as an upload handle: %+v, %v", files, err)
	}
}

func TestWebUploadSelectionUsesStableErrorCodes(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "ok.txt")
	if err := os.WriteFile(regular, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing.txt")

	bridge := &WebBridge{}
	selection, err := bridge.issueWebSelection(t.Context(), 7, []string{regular})
	if err != nil || selection.Error != "" || len(selection.Files) != 1 || selection.Files[0].Name != "ok.txt" {
		t.Fatalf("regular selection = %+v, %v", selection, err)
	}
	selection, err = bridge.issueWebSelection(t.Context(), 7, []string{root})
	if err != nil || selection.Error != "folder" || len(selection.Files) != 0 {
		t.Fatalf("directory selection = %+v, %v", selection, err)
	}
	selection, err = bridge.issueWebSelection(t.Context(), 7, []string{missing})
	if err != nil || selection.Error != "file" || len(selection.Files) != 0 {
		t.Fatalf("missing selection = %+v, %v", selection, err)
	}
	oversized := filepath.Join(root, "oversized.bin")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate((2 << 30) + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	selection, err = bridge.issueWebSelection(t.Context(), 7, []string{oversized})
	if err != nil || selection.Error != "size" || len(selection.Files) != 0 {
		t.Fatalf("oversized selection = %+v, %v", selection, err)
	}
	if got := webUploadErrorCode(errWebUploadSize); got != "size" {
		t.Fatalf("webUploadErrorCode(errWebUploadSize) = %q, want size", got)
	}
	if got := webUploadErrorCode(errWebUploadFolder); got != "folder" {
		t.Fatalf("webUploadErrorCode(errWebUploadFolder) = %q, want folder", got)
	}
	if got := webUploadErrorCode(errors.New("other")); got != "file" {
		t.Fatalf("webUploadErrorCode(other) = %q, want file", got)
	}
}

func TestWebUploadCallerOrigin(t *testing.T) {
	for _, test := range []struct {
		url     string
		trusted bool
	}{
		{"mygo://localhost/uploads", true},
		{"mygo://elsewhere/uploads", false},
		{"http://localhost/uploads", false},
		{"mygo://localhost:80/uploads", false},
		{"mygo://elsewhere@localhost/uploads", false},
	} {
		if got := trustedWebUploadOrigin(test.url); got != test.trusted {
			t.Errorf("trustedWebUploadOrigin(%q) = %v, want %v", test.url, got, test.trusted)
		}
	}
}
