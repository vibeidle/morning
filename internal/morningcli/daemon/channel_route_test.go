package daemon

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelRouteRequiresPlatformCredentials(t *testing.T) {
	t.Parallel()
	value := &server{}
	_, err := value.readRoute(context.Background(), route.Request{
		Route: route.Route{Scope: route.ScopeChannel, Resource: route.ResourceChannel, List: true},
		Query: route.Query{Limit: 100},
	})
	if !errors.Is(err, platform.ErrMissingAPIKey) {
		t.Fatalf("readRoute = %v, want ErrMissingAPIKey", err)
	}
	recorder := httptest.NewRecorder()
	respondRouteError(recorder, err)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "Missing platform credentials") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestChannelRouteReturnsBackupMarkerAndPages(t *testing.T) {
	t.Parallel()
	morningServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/resolve":
			if r.URL.Query().Get("ref") != "alice" && r.URL.Query().Get("ref") != "ch_1" {
				t.Errorf("unexpected ref: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"ch_1","morningID":"mo_fixture"}}`))
		case "/api/v1/channels/ch_1/sessions/s1/messages":
			w.Header().Set("X-Morning-Source", "backup")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"id":"m1","sessionID":"s1","type":"text","content":"hi"}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case "/api/v1/channels/ch_1/sessions/s1/messages/m1":
			w.Header().Set("X-Morning-Source", "backup")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"m1","sessionID":"s1","type":"text","content":"hi"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"channel.tool_not_found","message":"not found"}`))
		}
	}))
	defer morningServer.Close()
	client, err := platform.New(morningServer.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	value := &server{platform: client}

	page, err := value.readRoute(context.Background(), route.Request{
		Route: route.Route{Scope: route.ScopeChannel, ChannelID: "alice", Resource: route.ResourceMessage, List: true, IDs: []string{"s1"}},
		Query: route.Query{Limit: 20},
	})
	if err != nil {
		t.Fatalf("message list: %v", err)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"fromBackup":true`) {
		t.Fatalf("message page = %s, want fromBackup", raw)
	}

	detail, err := value.readRoute(context.Background(), route.Request{
		Route: route.Route{Scope: route.ScopeChannel, ChannelID: "ch_1", Resource: route.ResourceMessage, IDs: []string{"s1", "m1"}},
	})
	if err != nil {
		t.Fatalf("message detail: %v", err)
	}
	raw, err = json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"fromBackup":true`) || !strings.Contains(string(raw), `"id":"m1"`) {
		t.Fatalf("detail = %s, want a flat message with fromBackup", raw)
	}
}

func TestChannelRoutePreservesSourceReason(t *testing.T) {
	t.Parallel()
	err := &platform.RemoteError{
		Status: http.StatusBadGateway,
		Reason: "record_too_large",
		Err:    platform.ErrUpstream.New("source record exceeds the limit"),
	}
	recorder := httptest.NewRecorder()
	respondRouteError(recorder, err)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"reason":"record_too_large"`) {
		t.Fatalf("body = %s, want reason", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "(reason: record_too_large)") {
		t.Fatalf("body = %s, want reason in the human diagnostic", recorder.Body.String())
	}
}

func TestStatusPlatformStates(t *testing.T) {
	t.Parallel()
	absent := &server{}
	if got := absent.status(context.Background()).Platform; got.State != ipc.PlatformAbsent {
		t.Fatalf("platform = %+v, want absent", got)
	}

	client, err := platform.New("http://127.0.0.1:1", "key")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	value := &server{platform: client}
	if got := value.status(context.Background()).Platform; got.State != ipc.PlatformUnknown {
		t.Fatalf("unverified platform = %+v, want unknown", got)
	}
	value.setPlatform(ipc.PlatformVerified, "")
	if got := value.status(context.Background()).Platform; got.State != ipc.PlatformVerified {
		t.Fatalf("verified platform = %+v", got)
	}
	value.setPlatform(ipc.PlatformInvalid, "morning rejected MORNING_AGENT_SESSION_API_KEY")
	if got := value.status(context.Background()).Platform; got.State != ipc.PlatformInvalid {
		t.Fatalf("invalid platform = %+v", got)
	}
}

func TestChannelMessageKeywordPreservesRemoteRejection(t *testing.T) {
	t.Parallel()
	const message = "The source does not support keyword filtering; use the Channel's search tool."
	queries := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/resolve" {
			_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"ch_1","morningID":"mo_fixture"}}`))
			return
		}
		queries <- r.URL.Query().Get("keyword")
		w.WriteHeader(http.StatusBadRequest)
		if err := json.MarshalWrite(w, map[string]any{"code": "common.invalid_argument", "message": message}); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
	client, err := platform.New(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	value := &server{platform: client}
	_, err = value.readRoute(t.Context(), route.Request{
		Route: route.Route{Scope: route.ScopeChannel, ChannelID: "ch_1", Resource: route.ResourceMessage, List: true, IDs: []string{"s"}},
		Query: route.Query{Keyword: new("Needle%_"), Limit: 20},
	})
	select {
	case keyword := <-queries:
		if keyword != "Needle%_" {
			t.Fatalf("forwarded keyword = %q", keyword)
		}
	default:
		t.Fatal("keyword request did not reach Morning")
	}
	if !errors.Is(err, platform.ErrInvalid) {
		t.Fatalf("request error = %v", err)
	}
	w := httptest.NewRecorder()
	respondRouteError(w, err)
	var envelope ipc.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusBadRequest || envelope.Code != http.StatusBadRequest || !strings.Contains(envelope.Message, message) {
		t.Fatalf("CLI route response = %d %s", w.Code, w.Body)
	}
}
