package channel_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// resolveSource answers file.resolve by mode: direct returns HTTPS URLs, and fail returns 503.
type resolveSource struct {
	account string
	tools   []string
	mode    string
}

func (s *resolveSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account}, nil
}

func (s *resolveSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var call channelclient.ToolRequest
	if json.UnmarshalRead(r.Body, &call) != nil || call.Name != channelclient.ToolFileResolve || s.mode == "fail" {
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"code":"common.unavailable","message":"down"}`))
		return
	}
	var req channelclient.FileResolveReq
	if json.Unmarshal(call.Arguments, &req) != nil {
		w.WriteHeader(400)
		return
	}
	items := make([]channelclient.FileResolveItem, len(req.Refs))
	for i, ref := range req.Refs {
		items[i] = channelclient.FileResolveItem{Ref: ref}
		switch i {
		case 0:
			items[i].URL, items[i].ExpiresAt = "https://objects.example.com/a?sig=1", "2030-01-02T03:04:05Z"
		case 1:
			items[i].Error = model.FileErrorPending
		case 2:
			items[i].URL = "http://10.0.0.1/private"
		}
	}
	_ = json.MarshalWrite(w, struct {
		Code string                        `json:"code"`
		Data channelclient.FileResolveResp `json:"data"`
	}{Code: "ok", Data: channelclient.FileResolveResp{Items: items}})
}

// TestResolveFilesCapability verifies one combined call per Channel, no source call without a file.resolve declaration,
// proxy fallback on call failures or invalid URLs, and not_found for built-in or unknown Channels.
func TestResolveFilesCapability(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		for _, tc := range []struct {
			name  string
			tools []string
			mode  string
			calls int64
		}{
			{"direct", []string{channelclient.ToolFileResolve}, "direct", 1},
			{"no declaration", nil, "direct", 0},
			{"call failure", []string{channelclient.ToolFileResolve}, "fail", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				manager, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer manager.Close()
				source := &resolveSource{account: tc.name, tools: tc.tools, mode: tc.mode}
				var resource model.Channel
				channeltest.Connect(t, manager, source, func(ctx context.Context, info model.Channel) (model.Channel, error) {
					resource, err = store.SaveInfo(ctx, info)
					return resource, err
				})
				var refs []mediaref.Reference
				for _, raw := range []string{"/" + string(base.NewFileID()) + ".png", "/" + string(base.NewFileID()), "/" + string(base.NewFileID()) + "/a.txt?x=1"} {
					ref, err := mediaref.Parse("media:/" + raw)
					if err != nil {
						t.Fatal(err)
					}
					refs = append(refs, ref)
				}
				got, err := manager.ResolveFiles(model.WithToolCaller(t.Context(), "internal", "http.resolveFiles"), resource.ID, refs)
				if err != nil || len(got) != len(refs) {
					t.Fatalf("resolve: %+v %v", got, err)
				}
				proxy := func(i int) string { return "/files/" + refs[i].FilePath() }
				for i := range refs {
					if got[i].Ref != refs[i].String() {
						t.Fatalf("order lost at %d: %+v", i, got[i])
					}
				}
				if tc.mode == "direct" && tc.calls == 1 {
					if got[0].URL != "https://objects.example.com/a?sig=1" || !got[0].ExpiresAt.Equal(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)) ||
						got[1].Error != model.FileErrorPending || got[1].URL != "" || got[2].URL != proxy(2) {
						t.Fatalf("direct: %+v", got)
					}
					return
				}
				for i := range refs {
					if got[i].URL != proxy(i) || got[i].Error != "" || !got[i].ExpiresAt.IsZero() {
						t.Fatalf("fallback %d: %+v", i, got[i])
					}
				}
			})
		}

		manager, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		unknown := base.NewChannelID()
		ref, err := mediaref.Parse("media://" + string(base.NewFileID()))
		if err != nil {
			t.Fatal(err)
		}
		got, err := manager.ResolveFiles(t.Context(), unknown, []mediaref.Reference{ref})
		if err != nil || got[0].Error != model.FileErrorNotFound {
			t.Fatalf("unknown channel: %+v %v", got, err)
		}
	})
}

func (s *resolveSource) ToolNames() []string { return s.tools }
