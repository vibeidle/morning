package channel_test

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type querySource struct {
	contact    channelclient.ContactResp
	message    atomic.Pointer[channelclient.MessageResp]
	fileBody   []byte
	mediaCalls atomic.Int64
	// lastFile records the latest file request's method, escaped path, query, Range, and Cookie.
	lastFile atomic.Pointer[[5]string]
	// redirect, when nonempty, makes file requests return 302 with that Location.
	redirect string
}

func (*querySource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "query", SelfID: "query-self"}, nil
}
func (*querySource) ToolNames() []string {
	return []string{channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSessionList, channelclient.ToolSessionGet, channelclient.ToolMessageList, channelclient.ToolMessageGet, channelclient.ToolSubmessageList, channelclient.ToolSyncPull}
}
func (s *querySource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var data any
	if rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/files/file_0000000000e008000000000000"); ok && (rest == "" || rest[0] == '.' || rest[0] == '/') {
		s.mediaCalls.Add(1)
		s.lastFile.Store(&[5]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Range"), r.Header.Get("Cookie")})
		if r.URL.Query().Get("abort") == "true" {
			panic(http.ErrAbortHandler)
		}
		if s.redirect != "" {
			w.Header().Set("Location", s.redirect)
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Set-Cookie", "leak=1")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(s.fileBody))
		return
	}
	name, _ := channeltest.Call(r)
	switch name {
	case channelclient.ToolSyncPull:
		channeltest.SyncFrames(w, struct {
			Event string
			Data  string
		}{"sync.header", `{"seq":2}`}, struct {
			Event string
			Data  string
		}{"sync.contact", `{"id":"c","name":"bad\u0000name"}`}, struct {
			Event string
			Data  string
		}{"sync.trailer", `{"seq":2,"contacts":1}`}, struct {
			Event string
			Data  string
		}{"done", `{}`})
		return
	case channelclient.ToolContactGet:
		data = s.contact
	case channelclient.ToolGroupGet:
		data = channelclient.GroupResp{ID: "g", Name: "group", Members: []channelclient.GroupMemberResp{{ContactID: "c", NickName: "群昵称"}}}
	case channelclient.ToolSessionGet:
		data = channelclient.SessionResp{ID: "s", AvatarURL: "https://example.test/session.png", ContactID: "c", Content: "preview\ntext"}
	case channelclient.ToolSessionList:
		data = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "s", AvatarURL: "https://example.test/session.png", ContactID: "c", Content: "preview\ntext"}}, Pagination: base.Pagination{AfterCursor: "sessions-next", HasMoreAfter: true}}
	case channelclient.ToolMessageGet:
		message := s.message.Load()
		if message == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"common.not_found"}`)
			return
		}
		data = message
	case channelclient.ToolMessageList:
		page := channelclient.MessagePage{}
		if message := s.message.Load(); message != nil {
			page.Items = []channelclient.MessageResp{*message}
			page.Pagination = base.Pagination{AfterCursor: "messages-next", HasMoreAfter: true}
		}
		data = page
	case channelclient.ToolSubmessageList:
		data = channelclient.SubmessagePage{Items: []channelclient.SubmessageResp{{ID: "block", Type: model.SubmessageTypeText, Status: model.MessageStatusSucceeded, Content: "reply"}}}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data})
}

func TestGetFileForwardsDescriptionAndRange(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close() })
		want := []byte("image-bytes")
		source := &querySource{fileBody: want}
		channeltest.Connect(t, service, source, nil)
		resources, err := service.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(resources) != 1 {
			t.Fatalf("resources: %v, %v", resources, err)
		}
		channelID := resources[0].ID
		const fid = "file_0000000000e008000000000000"
		ref := func(suffix string) mediaref.Reference {
			r, err := mediaref.Parse("media://" + fid + suffix)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		for _, suffix := range []string{"", ".jpg", "/medium.jpg?q=1&q=2", "/%E5%9B%BE.png"} {
			response, err := service.GetFile(t.Context(), channelID, http.MethodGet, ref(suffix), nil)
			if err != nil {
				t.Fatal(suffix, err)
			}
			got, err := io.ReadAll(response.Body)
			response.Body.Close()
			path, query, _ := strings.Cut(fid+suffix, "?")
			last := source.lastFile.Load()
			if err != nil || string(got) != string(want) || response.StatusCode != 200 || response.Header.Get("Content-Type") != "image/png" || last[1] != "/files/"+path || last[2] != query {
				t.Fatalf("%s: %d %q %v %v", suffix, response.StatusCode, got, last, err)
			}
		}
		response, err := service.GetFile(t.Context(), channelID, http.MethodGet, ref(".jpg"), http.Header{"Range": {"bytes=0-4"}, "Cookie": {"session=x"}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 206 || string(got) != "image" || response.Header.Get("Content-Range") != "bytes 0-4/11" {
			t.Fatal("range", response.StatusCode, string(got), err)
		}
		if last := source.lastFile.Load(); last[3] != "bytes=0-4" || last[4] != "" {
			t.Fatalf("source request headers: Range=%q Cookie=%q", last[3], last[4])
		}
		response, err = service.GetFile(t.Context(), channelID, http.MethodGet, ref(""), http.Header{"Range": {"bytes=100-"}})
		if err != nil || response.StatusCode != 416 {
			t.Fatal("unsatisfiable range", err)
		}
		response.Body.Close()
		response, err = service.GetFile(t.Context(), channelID, http.MethodHead, ref(""), nil)
		if err != nil || response.StatusCode != 200 || source.lastFile.Load()[0] != "HEAD" || response.Header.Get("Content-Length") != "11" {
			t.Fatal("head", err)
		}
		response.Body.Close()
		calls := source.mediaCalls.Load()
		if _, err := service.GetFile(t.Context(), channelID, http.MethodPost, ref(""), nil); !errors.Is(err, errors.ErrInvalidArgument) || source.mediaCalls.Load() != calls {
			t.Fatal("invalid method forwarded", err)
		}
		body, err := service.OpenFile(t.Context(), channelID, ref("/x.png"))
		if err != nil {
			t.Fatal(err)
		}
		got, _ = io.ReadAll(body.Body)
		body.Body.Close()
		if string(got) != string(want) {
			t.Fatal("open file", string(got))
		}
		if _, err := service.GetFile(t.Context(), channelID, http.MethodGet, ref("?abort=true"), nil); !errors.Is(err, errors.ErrUpstream) || !service.IsOnline(channelID) {
			t.Fatal("live source failure became offline", err)
		}
		source.redirect = "http://example.com/object"
		if _, err := service.GetFile(t.Context(), channelID, http.MethodGet, ref(""), nil); !errors.Is(err, errors.ErrUpstream) {
			t.Fatal("insecure redirect accepted", err)
		}
		source.redirect = "https://127.0.0.1/object"
		response, err = service.GetFile(t.Context(), channelID, http.MethodGet, ref(""), nil)
		if err != nil || response.StatusCode != 302 || response.Header.Get("Location") != source.redirect {
			t.Fatal("redirect not passed through", err)
		}
		response.Body.Close()
		if _, err := service.OpenFile(t.Context(), channelID, ref("")); err == nil {
			t.Fatal("private redirect followed")
		}
	})
}

func TestSourceQueriesRefreshProfilesWithoutArchiving(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close() })
		source := &querySource{contact: channelclient.ContactResp{ID: "c", Phones: []string{}, Payload: []byte(`{"n":9007199254740993}`)}}
		source.message.Store(&channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", IsSelf: true, Media: []base.Media{}, Mentions: []base.Mention{{ContactID: "query-self"}}})
		channeltest.Connect(t, service, source, nil)
		resources, err := service.ListChannels(t.Context(), model.Page{Limit: 100})
		info := resources[0]
		if err != nil {
			t.Fatal(err)
		}
		if info.CreatedAt.IsZero() || info.UpdatedAt.IsZero() {
			t.Fatal("connection discarded persisted timestamps")
		}
		contact, err := service.GetContact(t.Context(), string(info.ID), "c", true)
		if err != nil || contact.ChannelID != info.ID {
			t.Fatal(contact, err)
		}
		group, err := service.GetGroup(t.Context(), string(info.ID), "g", true)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{channelclient.ToolContactGet, channelclient.ToolGroupGet} {
			calls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{ChannelID: string(info.ID), Name: name}, model.Page{Limit: 10})
			if err != nil || len(calls) != 1 || calls[0].CallerKind != "internal" || calls[0].CallerID != "directory" || calls[0].Status != "succeeded" {
				t.Fatal("directory flush caller", calls, err)
			}
		}
		members, _, err := service.ListGroupMembers(t.Context(), string(info.ID), "g", "", model.Page{}, false)
		if err != nil || group.ChannelID != info.ID || len(members) != 1 || members[0].GroupID != "g" || members[0].ChannelID != info.ID || members[0].NickName != "群昵称" {
			t.Fatal(group, members, err)
		}
		ctx := model.WithToolCaller(t.Context(), "user", "query-user")
		session, err := service.GetSession(ctx, info.ID, "s")
		if err != nil || session.ChannelID != info.ID || session.Content != "preview\ntext" {
			t.Fatal(session, err)
		}
		sessions, err := service.ListSessions(ctx, info.ID, "", "", "", 0)
		if err != nil || len(sessions.Items) != 1 || sessions.Items[0].ChannelID != info.ID || !sessions.Pagination.HasMoreAfter || sessions.Pagination.AfterCursor == "" || sessions.Items[0].Content != "preview\ntext" {
			t.Fatal(sessions, err)
		}
		message, err := service.GetMessage(ctx, info.ID, "s", "m")
		if err != nil || message.ChannelID != info.ID || !message.IsSelf || !message.IsMentionSelf || message.FromBackup {
			t.Fatal(message, err)
		}
		messages, err := service.ListMessages(ctx, info.ID, model.MessageQuery{SessionID: "s"})
		if err != nil || len(messages.Items) != 1 || messages.Items[0].ChannelID != info.ID || !messages.Items[0].IsSelf || !messages.Items[0].IsMentionSelf || messages.FromBackup || !messages.Pagination.HasMoreAfter || messages.Pagination.AfterCursor == "" {
			t.Fatal(messages, err)
		}
		denied := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.APIKey, ChannelAccess: true})
		if _, err := service.GetMessage(denied, info.ID, "s", "m"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ungranted message read: %v", err)
		}
		if _, err := service.GetMessage(ctx, base.NewChannelID(), "s", "m"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing Channel: %v", err)
		}
		blocks, err := service.ListSubmessages(ctx, info.ID, model.SubmessageQuery{SessionID: "s", MessageID: "m"})
		if err != nil || len(blocks.Items) != 1 || blocks.Items[0].ID != "block" || blocks.Items[0].Content != "reply" {
			t.Fatal(blocks, err)
		}
		media, err := message.Media.Decode[[]base.Media]()
		if err != nil || media == nil {
			t.Fatal(media, err)
		}
		mentions, err := message.Mentions.Decode[[]base.Mention]()
		if err != nil || mentions == nil {
			t.Fatal(mentions, err)
		}
		if _, err := store.Contact(t.Context(), string(info.ID), "c"); err != nil {
			t.Fatal("flush did not persist contact", err)
		}
		if handle.Read().Migrator().HasTable(&model.Session{}) || handle.Read().Migrator().HasTable(&model.Message{}) {
			t.Fatal("live query created source archive tables in the business database")
		}
		emitted := false
		err = store.ApplySyncStream(t.Context(), info.ID, db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"contacts"}, Count: 1}, func() (db.SyncChange, error) {
			if emitted {
				return db.SyncChange{}, io.EOF
			}
			emitted = true
			return db.SyncChange{Kind: "contacts", ID: contact.ID, Contact: contact}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		cached, err := service.GetContact(t.Context(), string(info.ID), "c", false)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(contact)
		b, _ := json.Marshal(cached)
		// JSONB may format objects differently; compare decoded values without float64 coercion.
		var left, right map[string]any
		_ = json.Unmarshal(a, &left)
		_ = json.Unmarshal(b, &right)
		if !reflect.DeepEqual(left, right) {
			t.Fatalf("live=%s cached=%s", a, b)
		}
		var payload struct {
			N int64 `json:"n"`
		}
		if err := json.Unmarshal(cached.Payload.Bytes(), &payload); err != nil || payload.N != 9007199254740993 {
			t.Fatal(payload, err)
		}
		if _, err := service.Sync(t.Context(), string(info.ID), false); !errors.Is(err, errors.ErrUpstream) {
			t.Fatal("invalid full sync must be an upstream data error", err)
		}
		state, err := store.SyncState(t.Context(), info.ID)
		if err != nil || state.LastAppliedSeq != 1 {
			t.Fatal("invalid full sync changed the cached baseline", state, err)
		}
		if _, err := service.ListMessages(t.Context(), info.ID, model.MessageQuery{}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("service accepted missing session", err)
		}
	})
}

func TestMessageQueriesUseUpdatedSelfID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		type holdRoute struct{}
		routed, resume := make(chan struct{}), make(chan struct{})
		if err := handle.Read().Callback().Query().After("gorm:query").Register("test:hold_message_route", func(query *gorm.DB) {
			if query.Statement.Table == "channels" && query.Statement.Context.Value(holdRoute{}) == true {
				select {
				case routed <- struct{}{}:
					<-resume
				case <-resume:
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		source := &querySource{}
		service := newBudgetService(t, store, source)
		id := firstChannelID(t, service)
		ctx := model.WithToolCaller(t.Context(), "user", "mention-reader")
		if _, err := service.GetMessage(ctx, id, "s", "m"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("unpublished message: got %v, want not found", err)
		}
		readCtx, cancel := context.WithTimeout(context.WithValue(ctx, holdRoute{}, true), 5*time.Second)
		defer cancel()
		var reads sync.WaitGroup
		defer reads.Wait()
		defer close(resume)
		reads.Go(func() {
			message, err := service.GetMessage(readCtx, id, "s", "m")
			if err != nil || message.ID != "m" || !message.IsMentionSelf {
				t.Errorf("GetMessage: id=%q isMentionSelf=%t err=%v; want m, true, nil", message.ID, message.IsMentionSelf, err)
			}
		})
		reads.Go(func() {
			page, err := service.ListMessages(readCtx, id, model.MessageQuery{SessionID: "s"})
			if err != nil || len(page.Items) != 1 {
				t.Errorf("ListMessages: got %d items, err=%v; want one message", len(page.Items), err)
			} else if message := page.Items[0]; message.ID != "m" || !message.IsMentionSelf {
				t.Errorf("ListMessages: id=%q isMentionSelf=%t; want m, true", message.ID, message.IsMentionSelf)
			}
		})
		for range 2 {
			select {
			case <-routed:
			case <-readCtx.Done():
				t.Fatal("message queries did not both reach the routing barrier:", readCtx.Err())
			}
		}
		if err := service.WithSession(ctx, id, "fixture", func(bound context.Context, info model.Channel) error {
			_, err := service.ReportEvent(bound, base.ChannelEvent{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: event.ChannelUpdated, Data: []byte(`{"selfID":"new-self"}`)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		source.message.Store(&channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Mentions: []base.Mention{{ContactID: "new-self"}}})
	})
}

func TestSelfIDDoesNotMergeAccountInstances(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var registrations []model.Registration
		for _, account := range []string{"Self_ab12", "Self_cd34"} {
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: account, SelfID: "Self", Finger: account})
			if err != nil {
				t.Fatal(err)
			}
			row, err := store.Channel(t.Context(), string(reg.ChannelID))
			if err != nil || row.AccountID != account || row.SelfID != "Self" || row.Finger != account {
				t.Fatal(row, err)
			}
			registrations = append(registrations, reg)
		}
		if registrations[0].ChannelID == registrations[1].ChannelID {
			t.Fatal("same self ID merged two account instances")
		}
		if _, err := s.Authenticate(t.Context(), "", true, base.ChannelID(registrations[0].ChannelID), "Self_cd34"); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("accepted another instance fingerprint", err)
		}
		id, err := s.Authenticate(t.Context(), "", true, base.ChannelID(registrations[0].ChannelID), "Self_ab12")
		if err != nil || string(id) != registrations[0].ChannelID {
			t.Fatal("lost original account authorization", id, err)
		}
		if _, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "other", SelfID: "bad\x00self", Finger: "other"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("accepted invalid self ID", err)
		}
	})
}

type countingRemotes struct {
	calls atomic.Int32
	body  string
}

func (r *countingRemotes) DeleteRemoteChannel(context.Context, base.ChannelID) error { return nil }
func (r *countingRemotes) RemoteCatalog() []model.RemoteChannel                      { return nil }
func (r *countingRemotes) RemoteRequest(_ context.Context, _ base.ChannelID, _ string, _ *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(r.body)),
	}, nil
}

func TestSessionAvatarURLAndRemoteContactDetailSingleFetch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close() })

		source := &querySource{}
		channeltest.Connect(t, service, source, nil)
		localID := firstChannelID(t, service)

		ctx := model.WithToolCaller(t.Context(), "user", "avatar-test")
		gotSession, err := service.GetSession(ctx, localID, "s")
		if err != nil || gotSession.AvatarURL != "https://example.test/session.png" {
			t.Fatalf("GetSession avatarURL = %q, err = %v", gotSession.AvatarURL, err)
		}
		page, err := service.ListSessions(ctx, localID, "", "", "", 10)
		if err != nil || len(page.Items) != 1 || page.Items[0].AvatarURL != "https://example.test/session.png" {
			t.Fatalf("ListSessions items = %+v, err = %v", page.Items, err)
		}

		remoteID := base.NewChannelID()
		remoteOwner := base.NewMorningID()
		if err := store.SaveRemoteChannels(t.Context(), []model.RemoteChannel{{
			MorningName: "peer",
			Channel: model.Channel{
				ID:          remoteID,
				MorningID:   remoteOwner,
				ChannelType: "mock",
				AccountID:   "remote-contact",
				Name:        "remote-contact",
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(t.Context(), remoteID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		remotes := &countingRemotes{
			body: `{"code":"ok","data":{"id":"c1","name":"Alice","displayName":"Alice","avatarURL":"https://example.test/alice.png","groups":[{"groupID":"g1","groupName":"Team","nickName":"Ali"}]}}`,
		}
		service.SetRemotes(remotes)

		contact, groups, err := service.GetContactDetail(t.Context(), string(remoteID), "c1", false)
		if err != nil {
			t.Fatal(err)
		}
		if got := remotes.calls.Load(); got != 1 {
			t.Fatalf("remote GetContactDetail issued %d HTTP requests, want 1", got)
		}
		if contact.ID != "c1" || contact.AvatarURL != "https://example.test/alice.png" {
			t.Fatalf("remote contact = %+v", contact)
		}
		if len(groups) != 1 || groups[0].GroupID != "g1" || groups[0].NickName != "Ali" {
			t.Fatalf("remote contact groups = %+v", groups)
		}
	})
}
