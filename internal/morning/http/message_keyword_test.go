package http

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type keywordSource struct {
	queries chan url.Values
}

func (keywordSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "keyword-http"}, nil
}

func (s keywordSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	w.Header().Set("Content-Type", "application/json")
	if name == channelclient.ToolMessageList {
		s.queries <- args
	}
	if _, err := w.Write([]byte(`{"code":"ok","data":{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}}`)); err != nil {
		panic(err)
	}
}

func TestMessageKeywordOnlineRejectedOfflineFiltered(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "internal", "keyword-test")
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		home := t.TempDir()
		if err := channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		source := keywordSource{queries: make(chan url.Values, 8)}
		var id base.ChannelID
		wire := channeltest.Connect(t, channels, source, func(_ context.Context, row model.Channel) (model.Channel, error) { id = row.ID; return row, nil })
		router := sourceRouter(&Service{channels: channels})
		read := func(query string) *httptest.ResponseRecorder {
			t.Helper()
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages"+query, nil))
			return w
		}
		if w := read(""); w.Code != http.StatusOK {
			t.Fatalf("unfiltered read: %d %s", w.Code, w.Body)
		}
		select {
		case args := <-source.queries:
			if args.Has("keyword") || args.Get("sessionID") != "s" {
				t.Fatalf("source arguments: %v", args)
			}
		default:
			t.Fatal("positive control: source did not receive the unfiltered request")
		}
		w := read("?keyword=Needle%25_")
		body := readEnvelope(t, w)
		if w.Code != http.StatusBadRequest || body["code"] != "common.invalid_argument" || !strings.Contains(w.Body.String(), "does not support keyword filtering") || !strings.Contains(w.Body.String(), "search tool") {
			t.Fatalf("online keyword: %d %s", w.Code, w.Body)
		}
		select {
		case args := <-source.queries:
			t.Fatalf("keyword request reached the source: %v", args)
		default:
		}
		if _, err := channels.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
		backup, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { backup.Close() })
		for i, content := range []string{"Needle%_ hit", "needle%_ wrong case", "NeedleXY not a wildcard", "unrelated"} {
			message := model.Message{ID: string(rune('a' + i)), ChannelID: id, SessionID: "s", Type: "text", Content: content, Time: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)}
			if err := db.New(backup).SaveMessage(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for channels.IsOnline(id) {
			select {
			case <-ticker.C:
			case <-deadline.C:
				t.Fatal("source did not disconnect")
			}
		}
		remoteStore := db.New(databasetest.Open(t, handle.Backend()))
		remoteChannels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, remoteStore, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { remoteChannels.Close() })
		row, err := store.Channel(ctx, string(id))
		if err != nil {
			t.Fatal(err)
		}
		remote := keywordRemotes{row: model.RemoteChannel{Channel: row, MorningName: "owner", Online: false}, owner: router}
		if err := remoteStore.SaveRemoteChannels(ctx, remote.RemoteCatalog()); err != nil {
			t.Fatal(err)
		}
		if err := remoteStore.SetChannelEnablement(ctx, row.ID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		remoteChannels.SetRemotes(remote)
		remoteRouter := sourceRouter(&Service{channels: remoteChannels})
		for _, tc := range []struct {
			query string
			count int
		}{{"", 4}, {"?keyword=Needle%25_", 1}, {"?keyword=absent", 0}} {
			w := read(tc.query)
			var envelope SuccessResp[MessagesResp]
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || envelope.Code != "ok" || w.Header().Get("X-Morning-Source") != "backup" || len(envelope.Data.Items) != tc.count {
				t.Fatalf("offline %s: %d %s", tc.query, w.Code, w.Body)
			}
			if tc.count == 1 && (envelope.Data.Items[0].ID != "a" || envelope.Data.Items[0].Content != "Needle%_ hit") {
				t.Fatalf("literal substring result: %+v", envelope.Data.Items)
			}
			t.Run("remote_offline_backup/"+tc.query, func(t *testing.T) {
				w := httptest.NewRecorder()
				remoteRouter.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages"+tc.query, nil))
				var result SuccessResp[MessagesResp]
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusOK || result.Code != "ok" || len(result.Data.Items) != tc.count {
					t.Fatalf("remote offline %s: %d %s", tc.query, w.Code, w.Body)
				}
				if tc.count == 1 && (result.Data.Items[0].ID != "a" || result.Data.Items[0].Content != "Needle%_ hit") {
					t.Fatalf("remote literal substring result: %+v", result.Data.Items)
				}
			})
		}
	})
}

// keywordRemotes observes requests at the instance-link boundary.
type keywordRemotes struct {
	channelservice.RemoteChannels
	row      model.RemoteChannel
	requests chan *http.Request
	owner    http.Handler
}

func (r keywordRemotes) RemoteCatalog() []model.RemoteChannel { return []model.RemoteChannel{r.row} }
func (r keywordRemotes) RemoteRequest(_ context.Context, _ base.ChannelID, _ string, request *http.Request) (*http.Response, error) {
	if r.owner != nil {
		w := httptest.NewRecorder()
		r.owner.ServeHTTP(w, request)
		return w.Result(), nil
	}
	r.requests <- request
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":"ok","data":{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}}`))}, nil
}

func TestRemoteMessageKeywordNotForwarded(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "internal", "keyword-test")
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		remote := keywordRemotes{row: model.RemoteChannel{Channel: model.Channel{ID: base.NewChannelID(), MorningID: base.NewMorningID(), Name: "remote", ChannelType: "mock", AccountID: "keyword"}, MorningName: "owner", Online: true}, requests: make(chan *http.Request, 2)}
		if err := store.SaveRemoteChannels(ctx, remote.RemoteCatalog()); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, remote.row.Channel.ID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		channels.SetRemotes(remote)
		router := sourceRouter(&Service{channels: channels})
		path := "/api/v1/channels/" + string(remote.row.Channel.ID) + "/sessions/s/messages"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("positive control: %d %s", w.Code, w.Body)
		}
		select {
		case request := <-remote.requests:
			if request.URL.Path != path || request.URL.Query().Has("keyword") {
				t.Fatalf("forwarded request: %s", request.URL)
			}
		default:
			t.Fatal("positive control: request did not reach the instance link")
		}
		w = httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path+"?keyword=needle", nil))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "search tool") {
			t.Fatalf("remote keyword: %d %s", w.Code, w.Body)
		}
		select {
		case request := <-remote.requests:
			t.Fatalf("keyword request reached the instance link: %s", request.URL)
		default:
		}
		for _, tc := range []struct{ name, page string }{
			{"wrong_channel", `{"channelID":"` + string(base.NewChannelID()) + `","items":[]}`},
			{"wrong_session", `{"items":[{"id":"m","sessionID":"other","type":"text"}]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				remote.owner = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					io.WriteString(w, `{"code":"ok","data":`+tc.page+`}`)
				})
				channels.SetRemotes(remote)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequestWithContext(ctx, "GET", path, nil))
				if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "belongs to another") {
					t.Fatalf("mismatched page: %d %s", response.Code, response.Body)
				}
			})
		}
	})
}
