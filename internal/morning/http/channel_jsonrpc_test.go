package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestTransportBJSONRPCWebSocketEndToEnd(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		channels, err := channelservice.New(8, channelservice.ToolConfig{
			Timeout:        5 * time.Second,
			TimeoutMax:     time.Minute,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		svc := &Service{channels: channels}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), channelSocketKey{}, true))
			c.Next()
		})
		router.POST("/api/channel", svc.handleRegisterChannel)
		router.POST("/api/channel/heartbeat", svc.channelSession, svc.handleHeartbeat)
		router.GET("/api/channel/tunnel", svc.channelSession, svc.handleTunnel)
		router.POST("/api/channel/events", svc.channelSession, svc.handleReportEvent)
		router.POST("/api/channel/tasks", svc.channelSession, svc.handleReportChannelTasks)

		srv := httptest.NewServer(router)
		defer srv.Close()

		regReqBody := `{"protocolVersion":1,"finger":"finger-jsonrpc-1","channelType":"pybot","accountID":"acct-1","displayName":"Initial Bot"}`
		regResp, err := http.Post(srv.URL+"/api/channel", "application/json", bytes.NewBufferString(regReqBody))
		if err != nil {
			t.Fatalf("POST /api/channel: %v", err)
		}
		defer regResp.Body.Close()
		var regEnv struct {
			Code string           `json:"code"`
			Data RegistrationResp `json:"data"`
		}
		if err := json.UnmarshalRead(regResp.Body, &regEnv); err != nil || regResp.StatusCode != http.StatusOK || regEnv.Code != "ok" {
			t.Fatalf("register failed: status=%d err=%v", regResp.StatusCode, err)
		}
		channelID := base.ChannelID(regEnv.Data.ChannelID)

		badReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/channel/tunnel", nil)
		badReq.Header.Set("X-Channel-ID", string(channelID))
		badReq.Header.Set("X-Finger", "finger-jsonrpc-1")
		badReq.Header.Set("Sec-WebSocket-Protocol", "unknown.proto.v9")
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil {
			t.Fatalf("unsupported subprotocol request failed: %v", err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("unsupported subprotocol status = %d, want 400", badResp.StatusCode)
		}

		badVerStream, err := channelrpc.DialWebSocket(t.Context(), srv.URL+"/api/channel/tunnel", http.Header{
			"X-Channel-ID": {string(channelID)},
			"X-Finger":     {"finger-jsonrpc-1"},
		})
		if err != nil {
			t.Fatalf("DialWebSocket bad version probe: %v", err)
		}
		badVerPeer := channelrpc.NewPeer(badVerStream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				if method == channelrpc.MethodInitialize {
					return map[string]any{"protocolVersion": "incompatible.v99"}, nil
				}
				return map[string]any{}, nil
			},
		})
		select {
		case <-badVerPeer.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("server did not reject incompatible initialize protocolVersion")
		}
		_ = badVerPeer.Close()
		if channels.IsOnline(channelID) {
			t.Fatal("channel went online despite incompatible initialize protocolVersion")
		}
		regResp2, err := http.Post(srv.URL+"/api/channel", "application/json", bytes.NewBufferString(regReqBody))
		if err != nil || regResp2.StatusCode != http.StatusOK {
			t.Fatalf("re-register after rejected init failed: resp=%v err=%v", regResp2, err)
		}
		regResp2.Body.Close()

		fileID := string(base.NewFileID())
		redirFileID := string(base.NewFileID())
		fileBytes := []byte("hello transport B chunked file content 0123456789")

		headers := http.Header{
			"X-Channel-ID": {string(channelID)},
			"X-Finger":     {"finger-jsonrpc-1"},
		}
		stream, err := channelrpc.DialWebSocket(t.Context(), srv.URL+"/api/channel/tunnel", headers)
		if err != nil {
			t.Fatalf("DialWebSocket morning.jsonrpc.v1: %v", err)
		}
		var peer *channelrpc.Peer
		peer = channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(ctx context.Context, method string, params jsontext.Value) (any, error) {
				switch method {
				case channelrpc.MethodInitialize:
					return channelrpc.InitializeResult{
						ProtocolVersion: channelrpc.Subprotocol,
						ServerInfo:      channelrpc.PeerInfo{Name: "pybot", Version: "1.0.0"},
					}, nil
				case channelrpc.MethodToolsList:
					return map[string]any{
						"tools": []map[string]any{
							{"name": channelclient.ToolChannelInfo},
							{"name": channelclient.ToolSyncPull},
							{
								"name":        "pybot.echo",
								"readOnly":    true,
								"inputSchema": map[string]any{"type": "object"},
							},
						},
					}, nil
				case channelrpc.MethodChannelInfo:
					return map[string]any{"displayName": "PyBot Live", "selfID": "bot-42"}, nil
				case channelrpc.MethodToolsCall:
					var req struct {
						Name        string         `json:"name"`
						Arguments   jsontext.Value `json:"arguments"`
						Stream      bool           `json:"stream"`
						StreamToken string         `json:"streamToken"`
					}
					_ = json.Unmarshal(params, &req)
					switch req.Name {
					case "pybot.echo":
						return map[string]any{"data": req.Arguments}, nil
					case channelclient.ToolSyncPull:
						_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
							Stream: req.StreamToken, ID: 1, Event: "sync.header", Data: jsontext.Value(`{"seq":1}`),
						})
						_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
							Stream: req.StreamToken, ID: 2, Event: "sync.contact", Data: jsontext.Value(`{"id":"c1","name":"Bob","displayName":"Bob"}`),
						})
						_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
							Stream: req.StreamToken, ID: 3, Event: "sync.trailer", Data: jsontext.Value(`{"seq":1,"contacts":1,"groups":0,"memberRefs":0}`),
						})
						_ = peer.NotifyStreamEnd(ctx, channelrpc.StreamChunkParams{
							Stream: req.StreamToken, ID: 4, Event: "done", Data: jsontext.Value(`{}`),
						})
						return map[string]any{"streamed": true}, nil
					}
				case channelrpc.MethodFileRead:
					var req channelrpc.FileReadParams
					_ = json.Unmarshal(params, &req)
					if req.FileID == redirFileID {
						return channelrpc.FileReadResult{
							Status:      http.StatusFound,
							RedirectURL: "https://cdn.example.com/media.png",
						}, nil
					}
					if req.FileID != fileID {
						return nil, &channelrpc.RPCError{Code: http.StatusNotFound, Message: "not found"}
					}
					total := int64(len(fileBytes))
					if req.Head {
						return channelrpc.FileReadResult{
							Status:      http.StatusOK,
							Size:        &total,
							ContentType: "text/plain",
							ETag:        `"b1"`,
						}, nil
					}
					end := min(req.Offset+int64(req.Length), total)
					return channelrpc.FileReadResult{
						Status:      http.StatusOK,
						Size:        &total,
						ContentType: "text/plain",
						ETag:        `"b1"`,
						Data:        base64.StdEncoding.EncodeToString(fileBytes[req.Offset:end]),
						EOF:         end >= total,
					}, nil
				}
				return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "not found"}
			},
		})
		defer peer.Close()

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !channels.IsOnline(channelID) {
			time.Sleep(20 * time.Millisecond)
		}
		if !channels.IsOnline(channelID) {
			t.Fatal("Transport B JSON-RPC channel did not become online")
		}

		ch, err := channels.GetChannel(t.Context(), string(channelID))
		if err != nil || ch.DisplayName != "PyBot Live" || ch.SelfID != "bot-42" {
			t.Fatalf("channel metadata = %+v, err=%v", ch, err)
		}

		callCtx := model.WithToolCaller(t.Context(), "local_admin", "test")
		out, err := channels.CallTool(callCtx, model.ToolInvocation{
			ChannelID: channelID,
			Name:      "pybot.echo",
			Arguments: jsontext.Value(`{"msg":"hello"}`),
		}, nil)
		if err != nil || string(out) != `{"msg":"hello"}` {
			t.Fatalf("unary CallTool = %s, %v", string(out), err)
		}

		var frames int
		_, err = channels.CallTool(callCtx, model.ToolInvocation{
			ChannelID: channelID,
			Name:      channelclient.ToolSyncPull,
			Arguments: jsontext.Value(`{}`),
			Stream:    true,
		}, func(f model.ToolFrame) error {
			if f.ID > 0 {
				frames++
			}
			return nil
		})
		if err != nil || frames != 4 {
			t.Fatalf("streaming CallTool frames=%d err=%v", frames, err)
		}

		ref, _ := mediaref.Parse("media://" + fileID + ".txt")
		headResp, err := channels.GetFile(t.Context(), channelID, http.MethodHead, ref, nil)
		if err != nil {
			t.Fatalf("HEAD GetFile: %v", err)
		}
		headResp.Body.Close()
		if headResp.StatusCode != http.StatusOK || headResp.ContentLength != int64(len(fileBytes)) {
			t.Fatalf("HEAD status=%d len=%d", headResp.StatusCode, headResp.ContentLength)
		}

		getResp, err := channels.GetFile(t.Context(), channelID, http.MethodGet, ref, nil)
		if err != nil {
			t.Fatalf("GET GetFile: %v", err)
		}
		gotBytes, _ := io.ReadAll(getResp.Body)
		getResp.Body.Close()
		if !bytes.Equal(gotBytes, fileBytes) {
			t.Fatalf("GET bytes=%q want=%q", string(gotBytes), string(fileBytes))
		}

		rangeResp, err := channels.GetFile(t.Context(), channelID, http.MethodGet, ref, http.Header{"Range": {"bytes=6-16"}})
		if err != nil {
			t.Fatalf("Range GetFile: %v", err)
		}
		rangeBytes, _ := io.ReadAll(rangeResp.Body)
		rangeResp.Body.Close()
		if rangeResp.StatusCode != http.StatusPartialContent || string(rangeBytes) != "transport B" {
			t.Fatalf("Range status=%d body=%q", rangeResp.StatusCode, string(rangeBytes))
		}

		redirRef, _ := mediaref.Parse("media://" + redirFileID)
		redirResp, err := channels.GetFile(t.Context(), channelID, http.MethodGet, redirRef, nil)
		if err != nil {
			t.Fatalf("302 GetFile: %v", err)
		}
		redirResp.Body.Close()
		if redirResp.StatusCode != http.StatusFound || redirResp.Header.Get("Location") != "https://cdn.example.com/media.png" {
			t.Fatalf("302 status=%d loc=%q", redirResp.StatusCode, redirResp.Header.Get("Location"))
		}

		evReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/channel/events", bytes.NewBufferString(`{"events":[{"type":"pybot.ping","data":{"ok":true}}]}`))
		evReq.Header.Set("Content-Type", "application/json")
		evReq.Header.Set("X-Channel-ID", string(channelID))
		evReq.Header.Set("X-Finger", "finger-jsonrpc-1")
		evResp, err := http.DefaultClient.Do(evReq)
		if err != nil || evResp.StatusCode != http.StatusOK {
			t.Fatalf("HTTP events failed: resp=%v err=%v", evResp, err)
		}
		evResp.Body.Close()

		now := time.Now().UTC().Format(time.RFC3339Nano)
		taskBody := `{"items":[{"id":"t1","type":"sync","title":"Syncing","state":"running","startedAt":"` + now + `","updatedAt":"` + now + `"}]}`
		taskReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/channel/tasks", bytes.NewBufferString(taskBody))
		taskReq.Header.Set("Content-Type", "application/json")
		taskReq.Header.Set("X-Channel-ID", string(channelID))
		taskReq.Header.Set("X-Finger", "finger-jsonrpc-1")
		taskResp, err := http.DefaultClient.Do(taskReq)
		if err != nil || taskResp.StatusCode != http.StatusOK {
			t.Fatalf("HTTP tasks failed: resp=%v err=%v", taskResp, err)
		}
		taskResp.Body.Close()
		if tasks := channels.ListTasks(channelID); len(tasks) != 1 || tasks[0].ID != "t1" {
			t.Fatalf("ListTasks = %+v", tasks)
		}

		sdkCtx, sdkCancel := context.WithCancel(t.Context())
		defer sdkCancel()
		legacySvc, err := channel.New(channel.Config{
			MorningURL: srv.URL,
			Info:       channelmodel.Info{ChannelType: "legacy", AccountID: "yamux-1", DisplayName: "Legacy Go"},
		})
		if err != nil {
			t.Fatalf("channel.New legacy: %v", err)
		}
		if err := legacySvc.Tool(channelmodel.ToolSpec{
			Name:        "legacy.ping",
			ReadOnly:    true,
			InputSchema: jsontext.Value(`{"type":"object"}`),
		}, func(_ context.Context, call *channel.Call) error {
			return call.JSON(map[string]any{"ok": true})
		}); err != nil {
			t.Fatal(err)
		}
		legacyDone := make(chan error, 1)
		go func() { legacyDone <- legacySvc.Run(sdkCtx) }()
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && legacySvc.State().Phase != "online" {
			time.Sleep(20 * time.Millisecond)
		}
		if legacySvc.State().Phase != "online" {
			t.Fatalf("legacy yamux SDK did not go online: %+v", legacySvc.State())
		}
		sdkCancel()
		<-legacyDone
	})
}
