package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

type uiResourceMode int

const (
	uiModeDeclared uiResourceMode = iota
	uiModeWithdrawn
	uiModeUnsupported
	uiModeMultiple
)

// uiSource exposes a switchable UI manifest resource over GET /resources + POST /resources/read.
// An empty result simulates a transient HTTP 500 error on read.
type uiSource struct {
	mu     sync.Mutex
	result string
	mode   uiResourceMode
	calls  atomic.Int32
}

func (s *uiSource) set(result string, mode uiResourceMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.result, s.mode = result, mode
}

func (s *uiSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "ui-manifest", SelfID: "self"}, nil
}

func (s *uiSource) ToolSpecs() []channelclient.ToolSpec {
	get, _ := channelclient.StandardTool(channelclient.ToolSessionGet)
	return []channelclient.ToolSpec{get}
}

func (s *uiSource) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Content-Type", "application/json")
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/resources":
		s.calls.Add(1)
		s.mu.Lock()
		mode := s.mode
		s.mu.Unlock()
		switch mode {
		case uiModeUnsupported:
			writer.WriteHeader(http.StatusNotFound)
			fmt.Fprint(writer, `{"code":"common.not_found"}`)
		case uiModeWithdrawn:
			fmt.Fprint(writer, `{"code":"ok","data":{"resources":[]}}`)
		case uiModeMultiple:
			fmt.Fprintf(writer, `{"code":"ok","data":{"resources":[{"uri":"ui://a","name":"a","mimeType":%q},{"uri":"ui://b","name":"b","mimeType":%q}]}}`, channelclient.UIManifestMIMEType, channelclient.UIManifestMIMEType)
		default:
			fmt.Fprintf(writer, `{"code":"ok","data":{"resources":[{"uri":%q,"name":"ui-manifest","mimeType":%q}]}}`, channelclient.UIManifestResourceURI, channelclient.UIManifestMIMEType)
		}
		return
	case request.Method == http.MethodPost && request.URL.Path == "/resources/read":
		var req struct {
			URI string `json:"uri"`
		}
		_ = json.UnmarshalRead(request.Body, &req)
		if req.URI != channelclient.UIManifestResourceURI {
			writer.WriteHeader(http.StatusNotFound)
			fmt.Fprint(writer, `{"code":"common.not_found"}`)
			return
		}
		s.mu.Lock()
		result := s.result
		s.mu.Unlock()
		if result == "" {
			writer.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(writer, `{"code":"common.internal"}`)
			return
		}
		payload, _ := json.Marshal(channelclient.ResourceReadResult{
			Contents: []channelclient.ResourceContent{{
				URI:      channelclient.UIManifestResourceURI,
				MIMEType: channelclient.UIManifestMIMEType,
				Text:     result,
			}},
		})
		fmt.Fprintf(writer, `{"code":"ok","data":%s}`, payload)
		return
	}
	writer.WriteHeader(http.StatusNotFound)
	fmt.Fprint(writer, `{"code":"channel.tool_not_found"}`)
}

func storedUIManifest(t *testing.T, store *db.Store, id base.ChannelID) *model.ChannelUIManifest {
	t.Helper()
	row, err := store.Channel(t.Context(), string(id))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := row.DecodeUIManifest()
	if err != nil {
		t.Fatalf("stored UI manifest no longer decodes: %v", err)
	}
	return manifest
}

func TestUIManifestFollowsTheChannelDeclaration(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})
		first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
		docRef := "media://" + string(base.NewFileID())
		declaration := func(sha string) string {
			return `{"builtinView":"conversation","ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":1}}`
		}
		source := &uiSource{}
		source.set(declaration(first), uiModeDeclared)
		channeltest.Connect(t, service, source, nil)
		rows, err := service.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		id := rows[0].ID
		if got := storedUIManifest(t, store, id); got == nil || got.UI == nil || got.UI.SHA256 != first || got.BuiltinView != model.BuiltinViewConversation {
			t.Fatalf("connect did not persist the declaration: %+v", got)
		}
		triggerResourcesChanged := func() {
			t.Helper()
			before := source.calls.Load()
			deadline := time.Now().Add(10 * time.Second)
			for source.calls.Load() == before {
				if time.Now().After(deadline) {
					t.Fatal("resources.changed refresh did not query /resources")
				}
				if err := service.WithSession(t.Context(), id, "fixture", func(sessionCtx context.Context, info model.Channel) error {
					_, err := service.ReportEvent(sessionCtx, base.ChannelEvent{
						ChannelType: info.ChannelType,
						AccountID:   info.AccountID,
						Type:        event.ResourcesChanged,
						Data:        jsontext.Value(`{}`),
					})
					return err
				}); err != nil {
					t.Fatalf("report resources.changed: %v", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		await := func(label string, ok func(*model.ChannelUIManifest) bool) {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for !ok(storedUIManifest(t, store, id)) {
				if time.Now().After(deadline) {
					t.Fatalf("%s: stored %+v", label, storedUIManifest(t, store, id))
				}
				time.Sleep(20 * time.Millisecond)
			}
		}

		source.set("", uiModeDeclared)
		triggerResourcesChanged()
		time.Sleep(200 * time.Millisecond)
		if got := storedUIManifest(t, store, id); got == nil || got.UI == nil || got.UI.SHA256 != first {
			t.Fatalf("a failed read replaced the last valid declaration: %+v", got)
		}

		source.set(declaration(second), uiModeDeclared)
		triggerResourcesChanged()
		await("changed declaration", func(m *model.ChannelUIManifest) bool { return m != nil && m.UI != nil && m.UI.SHA256 == second })

		source.set(`{"ui":{"document":"https://example.com/view.html","sha256":"`+second+`","bridge":1}}`, uiModeDeclared)
		triggerResourcesChanged()
		await("invalid declaration", func(m *model.ChannelUIManifest) bool { return m == nil })

		source.set(declaration(first), uiModeDeclared)
		triggerResourcesChanged()
		await("restored declaration", func(m *model.ChannelUIManifest) bool { return m != nil && m.UI != nil && m.UI.SHA256 == first })

		source.set(declaration(first), uiModeMultiple)
		triggerResourcesChanged()
		await("multiple UI manifests", func(m *model.ChannelUIManifest) bool { return m == nil })

		source.set(declaration(first), uiModeDeclared)
		triggerResourcesChanged()
		await("restored before withdraw", func(m *model.ChannelUIManifest) bool { return m != nil && m.UI != nil && m.UI.SHA256 == first })

		source.set(declaration(second), uiModeWithdrawn)
		triggerResourcesChanged()
		await("withdrawn resource", func(m *model.ChannelUIManifest) bool { return m == nil })

		source.set(declaration(first), uiModeDeclared)
		triggerResourcesChanged()
		await("restored before unsupported", func(m *model.ChannelUIManifest) bool { return m != nil && m.UI != nil && m.UI.SHA256 == first })

		source.set(declaration(second), uiModeUnsupported)
		triggerResourcesChanged()
		await("unsupported resources fallback", func(m *model.ChannelUIManifest) bool { return m == nil })
	})
}
