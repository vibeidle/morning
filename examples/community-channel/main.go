package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

//go:embed ui/index.html
var uiHTML []byte

const sampleImageSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180" viewBox="0 0 320 180"><rect width="320" height="180" rx="12" fill="#e8f0fc"/><circle cx="88" cy="90" r="36" fill="#2f6bd6"/><rect x="148" y="64" width="124" height="16" rx="8" fill="#1c1c21" opacity=".75"/><rect x="148" y="94" width="88" height="12" rx="6" fill="#63636b" opacity=".55"/></svg>`

type communityRoom struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Topic string `json:"topic"`
}

type communitySpace struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Rooms []communityRoom `json:"rooms"`
}

type communityStore struct {
	mu          sync.Mutex
	docFileID   string
	mediaFileID string
	uiSHA       string
	spaces      []communitySpace
	sessions    []model.Session
	messages    map[string][]model.Message
	threads     map[string][]model.Message
	reactions   map[string]map[string][]string
	seq         int
}

func newCommunityStore() *communityStore {
	sum := sha256.Sum256(uiHTML)
	docID, mediaID := id.NewTypeID("file"), id.NewTypeID("file")
	now := time.Now().UTC().Truncate(time.Second)

	spaces := []communitySpace{
		{ID: "core", Name: "Studio Core", Rooms: []communityRoom{
			{ID: "room-ann", Name: "announcements", Topic: "Release milestones and kit updates"},
			{ID: "room-eng", Name: "engineering", Topic: "Architecture, routing, and overlay probes"},
			{ID: "room-rel", Name: "release-notes", Topic: "Versioned changelog highlights"},
		}},
		{ID: "lab", Name: "Design Lab", Rooms: []communityRoom{
			{ID: "room-crit", Name: "design-crit", Topic: "Visual tokens and accessibility"},
			{ID: "room-show", Name: "showcase", Topic: "Community zero-build Channel demos"},
		}},
	}
	sessions := make([]model.Session, 0, 5)
	for _, sp := range spaces {
		for _, rm := range sp.Rooms {
			sessions = append(sessions, model.Session{ID: rm.ID, Name: "#" + rm.Name, GroupID: sp.ID, Content: rm.Topic, LastMessageTime: now})
		}
	}
	return &communityStore{
		docFileID: docID, mediaFileID: mediaID, uiSHA: hex.EncodeToString(sum[:]),
		spaces: spaces, sessions: sessions,
		messages: map[string][]model.Message{
			"room-ann": {{
				ID: "m-1", SessionID: "room-ann", SenderID: "u-lin", SenderName: "Lin", Type: "text",
				Content: "Welcome to **Studio Core**! Zero-build HTML + `morning-kit` running inside an opaque sandbox.",
				Time:    now.Add(-45 * time.Minute),
				Media:   []model.Media{{URL: "media://" + mediaID, Type: "image", Name: "architecture-card.svg", MIMEType: "image/svg+xml", Size: int64(len(sampleImageSVG))}},
				Subsessions: []model.SubsessionSummary{
					{ID: "th-1", Name: "Launch checklist", ReplyCount: 2, LastReplyTime: now.Add(-12 * time.Minute), CreatedAt: now.Add(-40 * time.Minute)},
				},
			}},
			"room-eng":  {{ID: "m-2", SessionID: "room-eng", SenderID: "u-mina", SenderName: "Mina", Type: "text", Content: "Drop files into main or thread aside — `[data-mk-drop-scope]` routes desktop drops accurately.", Time: now.Add(-20 * time.Minute)}},
			"room-rel":  {{ID: "m-3", SessionID: "room-rel", SenderID: "u-kai", SenderName: "Kai", Type: "text", Content: "All 10 Tier-1 `<mk-*>` elements are live on `window.morningKit`.", Time: now.Add(-15 * time.Minute)}},
			"room-crit": {{ID: "m-4", SessionID: "room-crit", SenderID: "u-tao", SenderName: "Tao", Type: "text", Content: "Hover a message to react via `<mk-popover>` or right-click for `<mk-menu>`.", Time: now.Add(-10 * time.Minute)}},
			"room-show": {{ID: "m-5", SessionID: "room-show", SenderID: "u-lin", SenderName: "Lin", Type: "text", Content: "Try replying inside the right-hand thread panel!", Time: now.Add(-5 * time.Minute)}},
		},
		threads: map[string][]model.Message{
			"th-1": {
				{ID: "tm-1", SessionID: "room-ann", SubsessionID: "th-1", SenderID: "u-mina", SenderName: "Mina", Type: "text", Content: "Single-file HTML stays well under 25 KB.", Time: now.Add(-30 * time.Minute)},
				{ID: "tm-2", SessionID: "room-ann", SubsessionID: "th-1", SenderID: "u-tao", SenderName: "Tao", Type: "text", Content: "Dark and light themes adapt live with zero iframe reload.", Time: now.Add(-12 * time.Minute)},
			},
		},
		reactions: map[string]map[string][]string{
			"m-1": {"🎉": {"self", "u-mina"}, "🚀": {"u-lin"}},
			"m-2": {"👍": {"u-tao"}},
		},
	}
}

func newCommunityService(cfg channel.Config) (*channel.Service, *communityStore, error) {
	store := newCommunityStore()
	if cfg.Info.ChannelType == "" {
		cfg.Info.ChannelType = "community-example"
	}
	if cfg.Info.AccountID == "" {
		cfg.Info.AccountID = "demo"
	}
	if cfg.Info.DisplayName == "" {
		cfg.Info.DisplayName = "Community Channel"
	}
	if cfg.Info.SelfID == "" {
		cfg.Info.SelfID = "self"
	}
	svc, err := channel.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	if err := svc.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileID, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/files/"), "/")
		switch fileID {
		case store.docFileID:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(uiHTML)
		case store.mediaFileID:
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(sampleImageSVG))
		default:
			http.NotFound(w, r)
		}
	})); err != nil {
		return nil, nil, err
	}

	errs := []error{
		svc.Handle(model.ToolChannelInfo, func(_ context.Context, call *channel.Call) error {
			return call.JSON(map[string]any{"displayName": cfg.Info.DisplayName, "selfID": cfg.Info.SelfID})
		}),
		svc.UI(model.UIManifest{
			BuiltinView: "conversation",
			UI:          &model.CustomUI{Document: "media://" + store.docFileID, SHA256: store.uiSHA, Bridge: 1, Title: "Community", Icon: "messages-square", Header: model.CustomUIHeaderView},
		}),
		svc.Handle(model.ToolSessionList, func(_ context.Context, call *channel.Call) error {
			var q model.PageQuery
			if err := json.Unmarshal(call.Arguments, &q); err != nil {
				return errors.ErrInvalidArgument
			}
			hash, err := q.FilterHash()
			if err != nil {
				return err
			}
			page, err := channel.Page(store.sessions, q, "sessions:v1:"+hash, func(s model.Session) string { return s.ID }, 0)
			if err != nil {
				return err
			}
			return call.JSON(page)
		}),
		svc.Handle(model.ToolSessionGet, func(_ context.Context, call *channel.Call) error {
			var req model.SessionGet
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			for _, s := range store.sessions {
				if s.ID == req.SessionID {
					return call.JSON(s)
				}
			}
			return errors.ErrNotFound
		}),
		svc.Handle(model.ToolMessageList, func(_ context.Context, call *channel.Call) error {
			var req model.MessageQuery
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			store.mu.Lock()
			list := slices.Clone(store.messages[req.SessionID])
			if req.SubsessionID != "" {
				list = slices.Clone(store.threads[req.SubsessionID])
			}
			store.mu.Unlock()
			page, err := channel.Page(list, model.PageQuery{After: req.After, Before: req.Before, Limit: req.Limit}, "messages:v1:"+req.SessionID+":"+req.SubsessionID, func(m model.Message) string { return m.ID }, 0)
			if err != nil {
				return err
			}
			return call.JSON(page)
		}),
		svc.Handle(model.ToolMessageGet, func(_ context.Context, call *channel.Call) error {
			var req model.MessageGet
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			for _, m := range store.messages[req.SessionID] {
				if m.ID == req.MessageID {
					return call.JSON(m)
				}
			}
			return errors.ErrNotFound
		}),
		svc.Handle(model.ToolMessageSend, func(_ context.Context, call *channel.Call) error {
			var req struct {
				SessionID    string `json:"sessionID"`
				SubsessionID string `json:"subsessionID"`
				Contents     []struct {
					Content string        `json:"content"`
					Media   []model.Media `json:"media"`
				} `json:"contents"`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			if req.SessionID == "" {
				req.SessionID = "room-ann"
			}
			text := ""
			var media []model.Media
			if len(req.Contents) > 0 {
				text, media = req.Contents[0].Content, req.Contents[0].Media
			}
			store.mu.Lock()
			store.seq++
			msg := model.Message{ID: fmt.Sprintf("m-sent-%d", store.seq), SessionID: req.SessionID, SubsessionID: req.SubsessionID, SenderID: "self", SenderName: "You", IsSelf: true, Type: "text", Content: text, Media: media, Time: time.Now().UTC()}
			if req.SubsessionID != "" {
				store.threads[req.SubsessionID] = append(store.threads[req.SubsessionID], msg)
			} else {
				store.messages[req.SessionID] = append(store.messages[req.SessionID], msg)
			}
			store.mu.Unlock()
			return call.JSON(model.SendResult{Messages: []model.Message{msg}})
		}),
		svc.Tool(model.ToolSpec{Name: "community.spaces", ReadOnly: true, InputSchema: []byte(`{"type":"object","additionalProperties":false}`)}, func(_ context.Context, call *channel.Call) error {
			store.mu.Lock()
			defer store.mu.Unlock()
			return call.JSON(map[string]any{"spaces": store.spaces, "reactions": store.reactions})
		}),
		svc.Tool(model.ToolSpec{Name: "community.react", InputSchema: []byte(`{"type":"object","required":["messageID","emoji"],"properties":{"messageID":{"type":"string","minLength":1},"emoji":{"type":"string","minLength":1}},"additionalProperties":false}`)}, func(_ context.Context, call *channel.Call) error {
			var req struct {
				MessageID string `json:"messageID"`
				Emoji     string `json:"emoji"`
			}
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return errors.ErrInvalidArgument
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			rmap := store.reactions[req.MessageID]
			if rmap == nil {
				rmap = map[string][]string{}
				store.reactions[req.MessageID] = rmap
			}
			if idx := slices.Index(rmap[req.Emoji], "self"); idx >= 0 {
				rmap[req.Emoji] = slices.Delete(rmap[req.Emoji], idx, idx+1)
			} else {
				rmap[req.Emoji] = append(rmap[req.Emoji], "self")
			}
			return call.JSON(map[string]any{"messageID": req.MessageID, "reactions": rmap})
		}),
	}
	for _, err := range errs {
		if err != nil {
			return nil, nil, err
		}
	}
	return svc, store, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	svc, _, err := newCommunityService(channel.Config{
		MorningURL: os.Getenv("MORNING_CHANNEL_ADDRESS"),                                                             //nolint:forbidigo // Example CLI entry point reads startup env.
		Key:        os.Getenv("MORNING_API_KEY"),                                                                     //nolint:forbidigo // Example CLI entry point reads startup env.
		Info:       model.Info{ChannelType: "community-example", AccountID: os.Getenv("MORNING_CHANNEL_ACCOUNT_ID")}, //nolint:forbidigo // Example CLI entry point reads startup env.
	})
	if err != nil {
		_ = channel.WriteExitError(os.Stderr, err)
		os.Exit(1)
	}
	if err := svc.Run(ctx); err != nil {
		_ = channel.WriteExitError(os.Stderr, err)
		os.Exit(1)
	}
}
