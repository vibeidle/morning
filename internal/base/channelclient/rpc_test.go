package channelclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type multiClose struct{ list []io.Closer }

func (m multiClose) Close() error {
	for _, c := range m.list {
		_ = c.Close()
	}
	return nil
}

func rpcPair(t *testing.T, handler channelrpc.Handler, opts RPCOptions) (*Client, *channelrpc.Peer) {
	t.Helper()
	cRead, sWrite := io.Pipe()
	sRead, cWrite := io.Pipe()
	server := channelrpc.NewPeer(channelrpc.NewStdioStream(sRead, sWrite, multiClose{[]io.Closer{sRead, sWrite}}), channelrpc.PeerOptions{Handler: handler})
	clientPeer := channelrpc.NewPeer(channelrpc.NewStdioStream(cRead, cWrite, multiClose{[]io.Closer{cRead, cWrite}}), channelrpc.PeerOptions{})
	t.Cleanup(func() {
		_ = clientPeer.Close()
		_ = server.Close()
	})
	return NewRPC(clientPeer, 5*time.Second, opts), server
}

func TestRPCListToolsAndSyncValidation(t *testing.T) {
	t.Parallel()
	var server *channelrpc.Peer
	var badSeq bool
	client, srv := rpcPair(t, func(ctx context.Context, method string, params jsontext.Value) (any, error) {
		switch method {
		case channelrpc.MethodToolsList:
			return map[string]any{
				"tools": []map[string]any{
					{"name": ToolChannelInfo},
					{"name": ToolSyncPull},
				},
			}, nil
		case channelrpc.MethodChannelInfo:
			return map[string]any{"displayName": "RPC Bot", "selfID": "u-1"}, nil
		case channelrpc.MethodToolsCall:
			var req rpcCallParams
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &channelrpc.RPCError{Code: channelrpc.CodeInvalidParams, Message: "bad params"}
			}
			if req.Name == ToolSyncPull {
				_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{Stream: req.StreamToken, ID: 1, Event: "sync.header", Data: jsontext.Value(`{"seq":1}`)})
				secondID := 2
				if badSeq {
					secondID = 5
				}
				_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{Stream: req.StreamToken, ID: secondID, Event: "sync.contact", Data: jsontext.Value(`{"id":"c1","name":"Alice","displayName":"Alice"}`)})
				_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{Stream: req.StreamToken, ID: 3, Event: "sync.trailer", Data: jsontext.Value(`{"seq":1,"contacts":1,"groups":0,"memberRefs":0}`)})
				_ = server.NotifyStreamEnd(ctx, channelrpc.StreamChunkParams{Stream: req.StreamToken, ID: 4, Event: "done", Data: jsontext.Value(`{}`)})
				return map[string]any{"streamed": true}, nil
			}
		}
		return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "unknown method"}
	}, RPCOptions{})
	server = srv

	specs, err := client.ListTools(t.Context())
	if err != nil || len(specs) != 2 {
		t.Fatalf("ListTools = %v, %v", specs, err)
	}
	info, err := client.Info(t.Context())
	if err != nil || info.DisplayName == nil || *info.DisplayName != "RPC Bot" || info.SelfID == nil || *info.SelfID != "u-1" {
		t.Fatalf("Info = %+v, %v", info, err)
	}
	var contacts int
	res, err := client.Sync(t.Context(), false, func(rec SyncRecord) error {
		if rec.Contact != nil {
			contacts++
		}
		return nil
	})
	if err != nil || res.Seq != 1 || res.Contacts != 1 || contacts != 1 {
		t.Fatalf("Sync = %+v, contacts=%d, err=%v", res, contacts, err)
	}

	badSeq = true
	if _, err := client.Sync(t.Context(), false, func(SyncRecord) error { return nil }); !errors.Is(err, errors.ErrUpstream) {
		t.Fatalf("non-consecutive sync frame err = %v, want ErrUpstream", err)
	}
}

func TestRPCStreamSingleLineCompactionAndEventInjectionRejection(t *testing.T) {
	t.Parallel()
	var server *channelrpc.Peer
	var injectEvent bool
	client, srv := rpcPair(t, func(ctx context.Context, method string, params jsontext.Value) (any, error) {
		if method != channelrpc.MethodToolsCall {
			return map[string]any{}, nil
		}
		var req rpcCallParams
		_ = json.Unmarshal(params, &req)
		if injectEvent {
			_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
				Stream: req.StreamToken,
				ID:     1,
				Event:  "ok\nid: 2\nevent: done",
				Data:   jsontext.Value(`{"a":1}`),
			})
			return map[string]any{"streamed": true}, nil
		}
		pretty := jsontext.Value("{\n  \"hello\": \"world\",\n  \"nested\": {\n    \"k\": 1\n  }\n}")
		_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
			Stream: req.StreamToken,
			ID:     1,
			Event:  "message",
			Data:   pretty,
		})
		_ = server.NotifyStreamEnd(ctx, channelrpc.StreamChunkParams{
			Stream: req.StreamToken,
			ID:     2,
			Event:  "done",
			Data:   jsontext.Value("{\n}"),
		})
		return map[string]any{"streamed": true}, nil
	}, RPCOptions{})
	server = srv

	var captured []ToolFrame
	_, err := client.CallTool(t.Context(), ToolRequest{CallID: "c1", Name: "demo.stream", Stream: true, ReadOnly: true}, func(f ToolFrame) error {
		if f.ID > 0 {
			captured = append(captured, f)
		}
		return nil
	})
	if err != nil || len(captured) != 2 {
		t.Fatalf("CallTool pretty JSON err=%v frames=%+v", err, captured)
	}
	if bytes.ContainsAny(captured[0].Data, "\r\n") {
		t.Fatalf("expected compacted single-line JSON, got %q", string(captured[0].Data))
	}

	injectEvent = true
	if _, err := client.CallTool(t.Context(), ToolRequest{CallID: "c2", Name: "demo.stream", Stream: true, ReadOnly: true}, func(ToolFrame) error {
		return nil
	}); !errors.Is(err, errors.ErrUpstream) {
		t.Fatalf("injected newline event name err = %v, want ErrUpstream", err)
	}
}

func TestRPCStreamConsumerErrorCancelsPeer(t *testing.T) {
	t.Parallel()
	var server *channelrpc.Peer
	peerCancelled := make(chan struct{}, 1)
	client, srv := rpcPair(t, func(ctx context.Context, method string, params jsontext.Value) (any, error) {
		if method != channelrpc.MethodToolsCall {
			return map[string]any{}, nil
		}
		var req rpcCallParams
		_ = json.Unmarshal(params, &req)
		_ = server.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
			Stream: req.StreamToken,
			ID:     1,
			Event:  "tick",
			Data:   jsontext.Value(`{"n":1}`),
		})
		<-ctx.Done()
		select {
		case peerCancelled <- struct{}{}:
		default:
		}
		return nil, ctx.Err()
	}, RPCOptions{})
	server = srv

	abortErr := stderrors.New("consumer stopped")
	_, err := client.CallTool(t.Context(), ToolRequest{CallID: "c-abort", Name: "demo.stream", Stream: true, ReadOnly: true}, func(f ToolFrame) error {
		if f.ID == 1 {
			return abortErr
		}
		return nil
	})
	if !stderrors.Is(err, abortErr) {
		t.Fatalf("CallTool err = %v, want %v", err, abortErr)
	}
	select {
	case <-peerCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("consumer callback error did not emit notifications/cancelled to peer")
	}
}

func TestRPCGetFileChunkedAndRangeAndConsistency(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte("0123456789abcdef"), (1<<16)+100)
	fileID := string(base.NewFileID())
	redirectID := string(base.NewFileID())
	badStatusID := string(base.NewFileID())
	changingID := string(base.NewFileID())
	shortBodyID := string(base.NewFileID())
	etag := `"etag-v1"`
	var changingCalls atomic.Int32

	client, _ := rpcPair(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
		if method != channelrpc.MethodFileRead {
			return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "not found"}
		}
		var req channelrpc.FileReadParams
		_ = json.Unmarshal(params, &req)
		switch req.FileID {
		case redirectID:
			return channelrpc.FileReadResult{
				Status:       http.StatusFound,
				RedirectURL:  "https://cdn.example.com/object.bin",
				CacheControl: "private, max-age=60",
			}, nil
		case badStatusID:
			total := int64(10)
			return channelrpc.FileReadResult{
				Status: http.StatusRequestedRangeNotSatisfiable,
				Size:   &total,
			}, nil
		case changingID:
			n := changingCalls.Add(1)
			total := int64(2 << 20)
			if req.Head {
				return channelrpc.FileReadResult{Status: http.StatusOK, Size: &total, ContentType: "application/octet-stream"}, nil
			}
			if n == 2 {
				return channelrpc.FileReadResult{
					Status:      http.StatusOK,
					Size:        &total,
					ContentType: "application/octet-stream",
					Data:        base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 1<<20)),
					EOF:         false,
				}, nil
			}
			return channelrpc.FileReadResult{
				Status:      http.StatusFound,
				RedirectURL: "https://cdn.example.com/changed.bin",
			}, nil
		case shortBodyID:
			total := int64(100)
			return channelrpc.FileReadResult{
				Status:      http.StatusOK,
				Size:        &total,
				ContentType: "text/plain",
				Data:        base64.StdEncoding.EncodeToString([]byte("short")),
				EOF:         true,
			}, nil
		}
		if req.FileID != fileID {
			return nil, &channelrpc.RPCError{Code: http.StatusNotFound, Message: "not found"}
		}
		if req.IfNoneMatch == etag {
			return channelrpc.FileReadResult{Status: http.StatusNotModified, ETag: etag}, nil
		}
		total := int64(len(content))
		if req.Head {
			return channelrpc.FileReadResult{
				Status:      http.StatusOK,
				Size:        &total,
				ContentType: "application/octet-stream",
				ETag:        etag,
			}, nil
		}
		if req.Offset >= total {
			return channelrpc.FileReadResult{Status: http.StatusRequestedRangeNotSatisfiable, Size: &total}, nil
		}
		end := min(req.Offset+int64(req.Length), total)
		slice := content[req.Offset:end]
		return channelrpc.FileReadResult{
			Status:      http.StatusOK,
			Size:        &total,
			ContentType: "application/octet-stream",
			ETag:        etag,
			Data:        base64.StdEncoding.EncodeToString(slice),
			EOF:         end >= total,
		}, nil
	}, RPCOptions{})

	ref, _ := mediaref.Parse("media://" + fileID + ".bin")
	headResp, err := client.GetFile(t.Context(), http.MethodHead, ref, nil)
	if err != nil {
		t.Fatalf("HEAD GetFile: %v", err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || headResp.ContentLength != int64(len(content)) {
		t.Fatalf("HEAD status=%d len=%d", headResp.StatusCode, headResp.ContentLength)
	}

	notModResp, err := client.GetFile(t.Context(), http.MethodGet, ref, http.Header{"If-None-Match": {etag}})
	if err != nil {
		t.Fatalf("304 GetFile: %v", err)
	}
	notModResp.Body.Close()
	if notModResp.StatusCode != http.StatusNotModified {
		t.Fatalf("304 status=%d", notModResp.StatusCode)
	}

	fullResp, err := client.GetFile(t.Context(), http.MethodGet, ref, nil)
	if err != nil {
		t.Fatalf("GET full: %v", err)
	}
	got, err := io.ReadAll(fullResp.Body)
	fullResp.Body.Close()
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("full content mismatch: len=%d want=%d err=%v", len(got), len(content), err)
	}

	rangeResp, err := client.GetFile(t.Context(), http.MethodGet, ref, http.Header{"Range": {"bytes=10-25"}})
	if err != nil {
		t.Fatalf("GET Range: %v", err)
	}
	part, err := io.ReadAll(rangeResp.Body)
	rangeResp.Body.Close()
	if err != nil || rangeResp.StatusCode != http.StatusPartialContent || !bytes.Equal(part, content[10:26]) {
		t.Fatalf("range status=%d part=%q err=%v", rangeResp.StatusCode, string(part), err)
	}

	for _, badRange := range []string{"bytes=99999999-", "bytes=99999999999999999999999999999-", "bytes=20-10", "bytes=abc-def"} {
		unsatResp, err := client.GetFile(t.Context(), http.MethodGet, ref, http.Header{"Range": {badRange}})
		if err != nil {
			t.Fatalf("GET 416 (%s): %v", badRange, err)
		}
		unsatResp.Body.Close()
		if unsatResp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("range %q status=%d, want 416", badRange, unsatResp.StatusCode)
		}
	}

	redirRef, _ := mediaref.Parse("media://" + redirectID)
	redirResp, err := client.GetFile(t.Context(), http.MethodGet, redirRef, nil)
	if err != nil {
		t.Fatalf("GET 302: %v", err)
	}
	redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound || redirResp.Header.Get("Location") != "https://cdn.example.com/object.bin" {
		t.Fatalf("302 status=%d loc=%q", redirResp.StatusCode, redirResp.Header.Get("Location"))
	}

	badStatusRef, _ := mediaref.Parse("media://" + badStatusID)
	if resp, err := client.GetFile(t.Context(), http.MethodGet, badStatusRef, nil); !errors.Is(err, errors.ErrUpstream) {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("416 on plain GET = (%v, %v), want ErrUpstream", resp, err)
	}

	shortRef, _ := mediaref.Parse("media://" + shortBodyID)
	if resp, err := client.GetFile(t.Context(), http.MethodGet, shortRef, nil); !errors.Is(err, errors.ErrUpstream) {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("declared size mismatch = (%v, %v), want ErrUpstream", resp, err)
	}

	changingRef, _ := mediaref.Parse("media://" + changingID)
	midResp, err := client.GetFile(t.Context(), http.MethodGet, changingRef, http.Header{"Range": {"bytes=0-1500000"}})
	if err != nil {
		t.Fatalf("mid-transfer setup err = %v", err)
	}
	_, readErr := io.ReadAll(midResp.Body)
	midResp.Body.Close()
	if !stderrors.Is(readErr, io.ErrUnexpectedEOF) {
		t.Fatalf("mid-transfer source redirect readErr = %v, want io.ErrUnexpectedEOF", readErr)
	}
}

func TestRPCGetFileLocalRootConfinementAndNoStdioFallback(t *testing.T) {
	t.Parallel()
	rootDir := t.TempDir()
	outsideDir := t.TempDir()

	allowedPath := filepath.Join(rootDir, "sample.txt")
	if err := os.WriteFile(allowedPath, []byte("hello zero-copy stdio file transfer!"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(rootDir, "escape.txt")
	if err := os.Symlink(outsidePath, escapeLink); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(rootDir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}

	allowedID := string(base.NewFileID())
	outsideID := string(base.NewFileID())
	symlinkID := string(base.NewFileID())
	dirID := string(base.NewFileID())
	var fileReadCalls atomic.Int32

	client, _ := rpcPair(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
		if method == channelrpc.MethodFileRead {
			fileReadCalls.Add(1)
			return nil, &channelrpc.RPCError{Code: http.StatusNotFound, Message: "not found"}
		}
		if method == channelrpc.MethodFileResolve {
			var req channelrpc.FileResolveParams
			_ = json.Unmarshal(params, &req)
			switch req.FileID {
			case allowedID:
				return channelrpc.FileResolveResult{LocalPath: allowedPath, ContentType: "text/plain", ETag: `"local-1"`}, nil
			case outsideID:
				return channelrpc.FileResolveResult{LocalPath: outsidePath, ContentType: "text/plain"}, nil
			case symlinkID:
				return channelrpc.FileResolveResult{LocalPath: escapeLink, ContentType: "text/plain"}, nil
			case dirID:
				return channelrpc.FileResolveResult{LocalPath: subDir, ContentType: "text/plain"}, nil
			}
		}
		return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "not found"}
	}, RPCOptions{LocalFileRoot: rootDir, DisableChunkedFileRead: true})

	ref, _ := mediaref.Parse("media://" + allowedID + ".txt")
	resp, err := client.GetFile(t.Context(), http.MethodGet, ref, http.Header{"Range": {"bytes=6-14"}})
	if err != nil {
		t.Fatalf("authorized local Range GetFile: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusPartialContent || string(got) != "zero-copy" {
		t.Fatalf("local range status=%d got=%q err=%v", resp.StatusCode, string(got), err)
	}

	for name, id := range map[string]string{
		"outside_root":   outsideID,
		"symlink_escape": symlinkID,
		"non_regular":    dirID,
	} {
		badRef, _ := mediaref.Parse("media://" + id)
		if r, err := client.GetFile(t.Context(), http.MethodGet, badRef, nil); !errors.Is(err, errors.ErrPermissionDenied) {
			if r != nil {
				r.Body.Close()
			}
			t.Fatalf("%s returned (%v, %v), want ErrPermissionDenied", name, r, err)
		}
	}

	t.Run("stdio_never_falls_back_to_chunked_file_read", func(t *testing.T) {
		t.Parallel()
		var chunkedCalled atomic.Int32
		noResolveClient, _ := rpcPair(t, func(_ context.Context, method string, _ jsontext.Value) (any, error) {
			if method == channelrpc.MethodFileRead {
				chunkedCalled.Add(1)
				total := int64(4)
				return channelrpc.FileReadResult{
					Status: http.StatusOK,
					Size:   &total,
					Data:   base64.StdEncoding.EncodeToString([]byte("nope")),
					EOF:    true,
				}, nil
			}
			return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "method not found"}
		}, RPCOptions{LocalFileRoot: rootDir, DisableChunkedFileRead: true})

		anyRef, _ := mediaref.Parse("media://" + string(base.NewFileID()))
		if r, err := noResolveClient.GetFile(t.Context(), http.MethodGet, anyRef, nil); !errors.Is(err, errors.ErrNotFound) {
			if r != nil {
				r.Body.Close()
			}
			t.Fatalf("stdio missing file.resolve = (%v, %v), want ErrNotFound", r, err)
		}
		if chunkedCalled.Load() != 0 {
			t.Fatalf("stdio unexpectedly fell back to morning/file.read (%d calls)", chunkedCalled.Load())
		}
	})

	if fileReadCalls.Load() != 0 {
		t.Fatalf("stdio unexpectedly invoked morning/file.read (%d calls)", fileReadCalls.Load())
	}
}

func TestRPCStreamingIdleTimeoutDistinguishesReadOnly(t *testing.T) {
	t.Parallel()
	for _, readOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("readOnly=%t", readOnly), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cRead, sWrite := io.Pipe()
				sRead, cWrite := io.Pipe()
				server := channelrpc.NewPeer(channelrpc.NewStdioStream(sRead, sWrite, multiClose{[]io.Closer{sRead, sWrite}}), channelrpc.PeerOptions{
					Handler: func(ctx context.Context, _ string, _ jsontext.Value) (any, error) {
						<-ctx.Done()
						return nil, ctx.Err()
					},
				})
				clientPeer := channelrpc.NewPeer(channelrpc.NewStdioStream(cRead, cWrite, multiClose{[]io.Closer{cRead, cWrite}}), channelrpc.PeerOptions{})
				client := NewRPC(clientPeer, 5*time.Second, RPCOptions{})
				_, err := client.CallTool(t.Context(), ToolRequest{
					Name:      ToolSyncPull,
					Arguments: jsontext.Value(`{}`),
					Stream:    true,
					ReadOnly:  readOnly,
				}, func(ToolFrame) error { return nil })
				_ = clientPeer.Close()
				_ = server.Close()
				report := errors.Describe(err)
				if !errors.Is(err, errors.ErrUpstreamTimeout) || report.Code != "common.upstream_timeout" || report.Kind != errors.UpstreamTimeout {
					t.Fatalf("readOnly=%t: err=%v report=%+v", readOnly, err, report)
				}
				if readOnly {
					if report.Detail != "Channel read timed out." {
						t.Fatalf("RPC readOnly idle timeout detail=%q, want %q", report.Detail, "Channel read timed out.")
					}
				} else if err != errors.ErrUpstreamTimeout || report.Detail != "" {
					t.Fatalf("RPC write idle timeout err=%v detail=%q, want bare ErrUpstreamTimeout", err, report.Detail)
				}
			})
		})
	}
}
