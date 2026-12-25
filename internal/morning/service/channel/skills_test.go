package channel_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type skillResourceEntry struct {
	spec    channelclient.ResourceSpec
	content string
}

type skillResourceSource struct {
	mu          sync.Mutex
	displayName string
	mode        string // "", "unsupported", "list_error"
	entries     []skillResourceEntry
	listCalls   atomic.Int32
	readCalls   map[string]int
}

func newSkillResourceSource(displayName string, entries []skillResourceEntry) *skillResourceSource {
	return &skillResourceSource{
		displayName: displayName,
		entries:     entries,
		readCalls:   map[string]int{},
	}
}

func (s *skillResourceSource) setState(mode string, entries []skillResourceEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = mode
	s.entries = entries
}

func (s *skillResourceSource) readCount(uri string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readCalls[uri]
}

func (s *skillResourceSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discord", AccountID: "acct-skill", DisplayName: s.displayName, SelfID: "self"}, nil
}

func (s *skillResourceSource) ToolSpecs() []channelclient.ToolSpec {
	get, _ := channelclient.StandardTool(channelclient.ToolSessionGet)
	return []channelclient.ToolSpec{get}
}

func (s *skillResourceSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/resources":
		s.listCalls.Add(1)
		s.mu.Lock()
		mode := s.mode
		specs := make([]channelclient.ResourceSpec, 0, len(s.entries))
		for _, e := range s.entries {
			specs = append(specs, e.spec)
		}
		s.mu.Unlock()
		switch mode {
		case "unsupported":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"common.not_found"}`)
			return
		case "list_error":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"code":"common.internal"}`)
			return
		}
		payload, _ := json.Marshal(channelclient.ResourceListResult{Resources: specs})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, payload)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/resources/read":
		var req struct {
			URI string `json:"uri"`
		}
		_ = json.UnmarshalRead(r.Body, &req)
		s.mu.Lock()
		s.readCalls[req.URI]++
		var found *skillResourceEntry
		for i := range s.entries {
			if s.entries[i].spec.URI == req.URI {
				found = &s.entries[i]
				break
			}
		}
		s.mu.Unlock()
		if found == nil {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"common.not_found"}`)
			return
		}
		payload, _ := json.Marshal(channelclient.ResourceReadResult{
			Contents: []channelclient.ResourceContent{{
				URI:      found.spec.URI,
				MIMEType: found.spec.MIMEType,
				Text:     found.content,
			}},
		})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, payload)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, `{"code":"channel.tool_not_found"}`)
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func makeSkillEntry(name, title, desc, content, metaSHA string) skillResourceEntry {
	size := int64(len(content))
	var meta map[string]any
	if metaSHA != "" {
		meta = map[string]any{channelclient.MetaSHA256Key: metaSHA}
	}
	return skillResourceEntry{
		spec: channelclient.ResourceSpec{
			URI:         "skill://" + name + "/SKILL.md",
			Name:        name,
			Title:       title,
			Description: desc,
			MIMEType:    channelclient.SkillMIMEType,
			Size:        &size,
			Meta:        meta,
		},
		content: content,
	}
}

func TestChannelSkillsSyncIncrementalOfflineAndErrors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc, err := channel.New(4, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 30 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		triageBody := "# Triage\nHandle urgent messages first."
		triageSHA := sha256Hex(triageBody)
		oversizeBody := strings.Repeat("a", model.MaxChannelSkillBytes+1)
		uiEntry := skillResourceEntry{
			spec: channelclient.ResourceSpec{
				URI:      channelclient.UIManifestResourceURI,
				Name:     "ui-manifest",
				MIMEType: channelclient.UIManifestMIMEType,
			},
			content: `{"builtinView":"conversation"}`,
		}

		src := newSkillResourceSource("Discord Work", []skillResourceEntry{
			uiEntry,
			makeSkillEntry("triage", "Message Triage", "Initial desc", triageBody, triageSHA),
			makeSkillEntry("bad-sha", "Bad SHA", "Mismatch", "actual body", sha256Hex("different body")),
			makeSkillEntry("too-big", "Too Big", "Oversize", oversizeBody, sha256Hex(oversizeBody)),
			{
				spec: channelclient.ResourceSpec{
					URI:      "skill://other/SKILL.md",
					Name:     "mismatch",
					Title:    "Mismatch",
					MIMEType: channelclient.SkillMIMEType,
				},
				content: "body",
			},
		})

		conn := channeltest.Connect(t, svc, src, nil)
		rows, err := svc.ListChannels(ctx, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListChannels = %+v, err=%v", rows, err)
		}
		chID := rows[0].ID

		triggerResourcesChanged := func() {
			t.Helper()
			before := src.listCalls.Load()
			deadline := time.Now().Add(5 * time.Second)
			for src.listCalls.Load() == before {
				if time.Now().After(deadline) {
					t.Fatal("resources.changed refresh did not query /resources")
				}
				if err := svc.WithSession(ctx, chID, "fixture", func(sessionCtx context.Context, info model.Channel) error {
					_, err := svc.ReportEvent(sessionCtx, base.ChannelEvent{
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

		if got := src.listCalls.Load(); got != 1 {
			t.Fatalf("initial ListAllResources calls = %d, want 1", got)
		}
		if got := src.readCount("skill://triage/SKILL.md"); got != 1 {
			t.Fatalf("initial ReadResource(triage) = %d, want 1", got)
		}

		manifest := storedUIManifest(t, store, chID)
		if manifest == nil || manifest.BuiltinView != model.BuiltinViewConversation {
			t.Fatalf("stored UI manifest = %+v, want conversation", manifest)
		}

		skills, err := svc.ChannelSkills(ctx)
		if err != nil {
			t.Fatalf("ChannelSkills: %v", err)
		}
		wantID := base.SkillID("channel." + string(chID) + ".triage")
		if len(skills) != 1 || skills[0].ID != wantID || skills[0].Name != "Message Triage" || skills[0].Description != "Initial desc" || skills[0].Content != triageBody || skills[0].Source != model.SkillSourceChannel || skills[0].Origin != "Discord Work" || skills[0].OriginID != string(chID) || !skills[0].ReadOnly || skills[0].Offline {
			t.Fatalf("online ChannelSkills = %+v", skills)
		}

		src.setState("", []skillResourceEntry{
			uiEntry,
			makeSkillEntry("triage", "Updated Triage", "Updated desc", triageBody, triageSHA),
		})
		triggerResourcesChanged()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			got, _ := svc.ChannelSkills(ctx)
			if len(got) == 1 && got[0].Name == "Updated Triage" && got[0].Description == "Updated desc" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got := src.readCount("skill://triage/SKILL.md"); got != 1 {
			t.Fatalf("incremental SHA hit should skip ReadResource, readCount = %d, want 1", got)
		}
		skills, err = svc.ChannelSkills(ctx)
		if err != nil || len(skills) != 1 || skills[0].Name != "Updated Triage" || skills[0].Description != "Updated desc" || skills[0].Content != triageBody {
			t.Fatalf("after incremental refresh ChannelSkills = %+v, err=%v", skills, err)
		}

		src.setState("list_error", nil)
		triggerResourcesChanged()
		time.Sleep(50 * time.Millisecond)
		if manifest := storedUIManifest(t, store, chID); manifest == nil || manifest.BuiltinView != model.BuiltinViewConversation {
			t.Fatalf("transient list error cleared UI manifest: %+v", manifest)
		}
		if skills, err := svc.ChannelSkills(ctx); err != nil || len(skills) != 1 || skills[0].ID != wantID {
			t.Fatalf("transient list error cleared skills_snapshot: %+v, err=%v", skills, err)
		}

		conn.Close()
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && svc.IsOnline(chID) {
			time.Sleep(15 * time.Millisecond)
		}
		offlineSkills, err := svc.ChannelSkills(ctx)
		if err != nil || len(offlineSkills) != 1 || !offlineSkills[0].Offline || offlineSkills[0].Content != triageBody {
			t.Fatalf("offline ChannelSkills = %+v, err=%v, want Offline=true with cached content", offlineSkills, err)
		}

		src.setState("unsupported", nil)
		conn2 := channeltest.Connect(t, svc, src, nil)
		defer conn2.Close()
		if manifest := storedUIManifest(t, store, chID); manifest != nil {
			t.Fatalf("unsupported resources should clear UI manifest, got %+v", manifest)
		}
		if skills, err := svc.ChannelSkills(ctx); err != nil || len(skills) != 0 {
			t.Fatalf("unsupported resources should clear skills_snapshot, got %+v (err=%v)", skills, err)
		}
	})
}

func TestChannelSkillsRejectsOversizeBodyWithoutDeclaredSize(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc, err := channel.New(4, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 30 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		keepBody := "# Keep\nValid skill body."
		oversizeBody := "# Oversize\n" + strings.Repeat("a", model.MaxChannelSkillBytes)
		oversizeSHA := sha256Hex(oversizeBody)
		zeroSize := int64(0)

		src := newSkillResourceSource("Discord Work", []skillResourceEntry{
			makeSkillEntry("keep", "Keep Skill", "Valid sibling skill", keepBody, sha256Hex(keepBody)),
			{
				spec: channelclient.ResourceSpec{
					URI:         "skill://oversize/SKILL.md",
					Name:        "oversize",
					Title:       "Oversize Undeclared",
					Description: "Omitted size in resources/list",
					MIMEType:    channelclient.SkillMIMEType,
					Size:        nil,
					Meta:        map[string]any{channelclient.MetaSHA256Key: oversizeSHA},
				},
				content: oversizeBody,
			},
			{
				spec: channelclient.ResourceSpec{
					URI:         "skill://oversize-zero/SKILL.md",
					Name:        "oversize-zero",
					Title:       "Oversize Zero Size",
					Description: "Zero size in resources/list",
					MIMEType:    channelclient.SkillMIMEType,
					Size:        &zeroSize,
					Meta:        map[string]any{channelclient.MetaSHA256Key: oversizeSHA},
				},
				content: oversizeBody,
			},
		})

		conn := channeltest.Connect(t, svc, src, nil)
		defer conn.Close()

		rows, err := svc.ListChannels(ctx, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListChannels = %+v, err=%v", rows, err)
		}
		chID := rows[0].ID

		if got := src.readCount("skill://oversize/SKILL.md"); got != 1 {
			t.Fatalf("ReadResource(oversize) = %d, want 1", got)
		}
		if got := src.readCount("skill://oversize-zero/SKILL.md"); got != 1 {
			t.Fatalf("ReadResource(oversize-zero) = %d, want 1", got)
		}

		skills, err := svc.ChannelSkills(ctx)
		if err != nil {
			t.Fatalf("ChannelSkills: %v", err)
		}
		wantID := base.SkillID("channel." + string(chID) + ".keep")
		if len(skills) != 1 || skills[0].ID != wantID || skills[0].Content != keepBody {
			t.Fatalf("ChannelSkills = %+v, want only %s", skills, wantID)
		}

		storedRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatalf("store.Channel: %v", err)
		}
		snapshot, err := storedRow.DecodeSkillsSnapshot()
		if err != nil || len(snapshot) != 1 || snapshot[0].ID != "keep" || snapshot[0].Content != keepBody {
			t.Fatalf("persisted skills_snapshot = %+v (err=%v), want only keep", snapshot, err)
		}
	})
}

func TestChannelSkillsRemovesWithdrawnFromSnapshot(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc, err := channel.New(4, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 30 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		triageBody := "# Triage\nRoute urgent items."
		triageSHA := sha256Hex(triageBody)
		keepBody := "# Keep\nTemporary skill."
		keepSHA := sha256Hex(keepBody)

		src := newSkillResourceSource("Discord Work", []skillResourceEntry{
			makeSkillEntry("triage", "Triage v1", "Initial triage", triageBody, triageSHA),
			makeSkillEntry("keep", "Keep", "To be withdrawn", keepBody, keepSHA),
		})

		conn := channeltest.Connect(t, svc, src, nil)
		defer conn.Close()

		rows, err := svc.ListChannels(ctx, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListChannels = %+v, err=%v", rows, err)
		}
		chID := rows[0].ID

		initial, err := svc.ChannelSkills(ctx)
		if err != nil || len(initial) != 2 {
			t.Fatalf("initial ChannelSkills = %+v (err=%v), want 2 skills", initial, err)
		}
		initialRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatalf("initial store.Channel: %v", err)
		}
		initialSnap, err := initialRow.DecodeSkillsSnapshot()
		if err != nil || len(initialSnap) != 2 {
			t.Fatalf("initial skills_snapshot = %+v (err=%v), want 2 entries", initialSnap, err)
		}

		src.setState("", []skillResourceEntry{
			makeSkillEntry("triage", "Triage v2", "Updated triage", triageBody, triageSHA),
		})
		before := src.listCalls.Load()
		deadline := time.Now().Add(5 * time.Second)
		for src.listCalls.Load() == before {
			if time.Now().After(deadline) {
				t.Fatal("resources.changed refresh did not query /resources")
			}
			if err := svc.WithSession(ctx, chID, "fixture", func(sessionCtx context.Context, info model.Channel) error {
				_, err := svc.ReportEvent(sessionCtx, base.ChannelEvent{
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

		wantTriageID := base.SkillID("channel." + string(chID) + ".triage")
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			got, _ := svc.ChannelSkills(ctx)
			refreshed := false
			for _, item := range got {
				if item.ID == wantTriageID && item.Name == "Triage v2" {
					refreshed = true
					break
				}
			}
			if refreshed {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		after, err := svc.ChannelSkills(ctx)
		if err != nil || len(after) != 1 || after[0].ID != wantTriageID || after[0].Name != "Triage v2" {
			t.Fatalf("after withdrawal ChannelSkills = %+v (err=%v), want only %s (Triage v2)", after, err, wantTriageID)
		}
		afterRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatalf("after withdrawal store.Channel: %v", err)
		}
		afterSnap, err := afterRow.DecodeSkillsSnapshot()
		if err != nil || len(afterSnap) != 1 || afterSnap[0].ID != "triage" || afterSnap[0].Name != "Triage v2" {
			t.Fatalf("after withdrawal skills_snapshot = %+v (err=%v), want only triage", afterSnap, err)
		}
	})
}
