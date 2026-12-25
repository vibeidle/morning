package channel_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type discoverySource struct {
	declared bool
	failed   atomic.Bool
}

func (s *discoverySource) Info(context.Context) (model.Channel, error) {
	name := "head"
	if s.declared {
		name = "batch"
	}
	return model.Channel{ChannelType: "fixture", AccountID: name}, nil
}
func (s *discoverySource) ToolNames() []string {
	if s.declared {
		return []string{channelclient.ToolFileResolve}
	}
	return nil
}
func (s *discoverySource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.failed.Load() {
		w.WriteHeader(503)
		return
	}
	if !s.declared {
		http.NotFound(w, r)
		return
	}
	var call channelclient.ToolRequest
	var req channelclient.FileResolveReq
	if json.UnmarshalRead(r.Body, &call) != nil || json.Unmarshal(call.Arguments, &req) != nil {
		w.WriteHeader(400)
		return
	}
	items := make([]channelclient.FileResolveItem, len(req.Refs))
	for i, ref := range req.Refs {
		items[i].Ref = ref
		switch i {
		case 0:
			items[i].Error = "pending"
		case 1:
		case 2:
			items[i].Error = "not_found"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, map[string]any{"code": "ok", "data": channelclient.FileResolveResp{Items: items}}); err != nil {
		panic(err)
	}
}
func TestFileOwnerDiscoverySeparatesAbsenceAndFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		batch := &discoverySource{declared: true}
		head := &discoverySource{}
		var owner base.ChannelID
		channeltest.Connect(t, manager, batch, func(_ context.Context, ch model.Channel) (model.Channel, error) { owner = ch.ID; return ch, nil })
		channeltest.Connect(t, manager, head, nil)
		refs := []mediaref.Reference{{FileID: string(base.NewFileID())}, {FileID: string(base.NewFileID())}, {FileID: string(base.NewFileID())}}
		found, err := manager.DiscoverFiles(t.Context(), refs, owner)
		if err != nil {
			t.Fatal(err)
		}
		if found[0].ChannelID != owner || found[0].Error != "pending" || found[1].ChannelID != owner || found[1].Error != "" || found[2].Error != "not_found" {
			t.Fatalf("owner answers %+v", found)
		}
		batch.failed.Store(true)
		found, err = manager.DiscoverFiles(t.Context(), refs, owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			if f.ChannelID != "" || f.Error != "offline" {
				t.Fatalf("failure became absence %+v", found)
			}
		}
	})
}
