// Package testsource provides a test-only Channel source for browser E2E tests.
//
// The source registers as type mock through pkg/channel; its in-memory contacts and groups are authoritative for sync.
// message.send, group.rename, and POST /events on the loopback control API can change source state.
// It is not part of the production morning-cli provider/scan/store pipeline.
package testsource

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// ChannelType is the type registered by the E2E source.
	ChannelType = "mock"
	// AccountID is the fixed account instance identity.
	AccountID = "testsource@e2e"
	// DisplayName is the account name shown in the console.
	DisplayName = "Example Channel"
	// SelfID is the source's own sender identity.
	SelfID = "testsource"
	// SessionID is the default fixture session; scenarios can create separate group sessions through the control API.
	SessionID = "room/main"
	// SessionName is the default fixture session name.
	SessionName = "Example room"
	// FixtureFileID is the source key for the fixed test file.
	FixtureFileID = "file_0000000000e008000000000017"
	// RecoveryImageFileID is unavailable on the first read and serves a valid image when retry parameters are supplied.
	RecoveryImageFileID = "file_0000000000e008000000000018"
)

// FixtureFile is the fixed 8-byte content read by browser media-failure scenarios.
var FixtureFile = []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}

// ReportFunc reports source events; tests or the binary connect it to the SDK Service.
type ReportFunc func(context.Context, []channelmodel.Event) ([]channelmodel.EventResult, error)

// Source is the test source's authoritative in-memory state; all reads lock before cloning.
type Source struct {
	mu            sync.Mutex
	contacts      map[string]channelmodel.Contact
	groups        map[string]channelmodel.Group
	members       map[string][]channelmodel.GroupMember
	messages      []channelmodel.Message
	revision      int64
	report        ReportFunc
	syncTruncated bool
}

// Fixture is configurable sync data for the test source; Groups includes Members.
type Fixture struct {
	Contacts []channelmodel.Contact
	Groups   []channelmodel.Group
}

// New constructs the fixed fixture without starting a connection.
func New() *Source { return NewWithFixture(DefaultFixture()) }

// DefaultFixture returns two contacts and one group for browser E2E tests.
func DefaultFixture() Fixture {
	return Fixture{
		Contacts: []channelmodel.Contact{
			{ID: "alice", Name: "Alice", DisplayName: "Alice", SortName: "Alice", IsContact: true},
			{ID: "guest", Name: "Guest", DisplayName: "Guest", SortName: "Guest"},
		},
		Groups: []channelmodel.Group{
			{ID: SessionID, Name: SessionName, DisplayName: SessionName, SortName: SessionName, Members: []channelmodel.GroupMember{
				{ContactID: "alice", Name: "Alice", DisplayName: "Alice", SortName: "Alice", NickName: "Alice"},
				{ContactID: "guest", Name: "Guest", DisplayName: "Guest", SortName: "Guest", NickName: "Guest"},
			}},
		},
	}
}

// NewWithFixture constructs a source from the given data, starting revision at 1.
func NewWithFixture(fixture Fixture) *Source {
	source := &Source{revision: 1}
	source.load(fixture)
	return source
}

// Replace authoritatively replaces sync data and advances revision, leaving messages unchanged.
func (s *Source) Replace(fixture Fixture) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load(fixture)
	s.revision++
}

// Revision returns the current sync Seq.
func (s *Source) Revision() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision
}

// SetSyncTruncated interrupts the next full sync after its header to test rollback on failure.
func (s *Source) SetSyncTruncated(truncated bool) {
	s.mu.Lock()
	s.syncTruncated = truncated
	s.mu.Unlock()
}

func (s *Source) load(fixture Fixture) {
	contacts := make(map[string]channelmodel.Contact, len(fixture.Contacts))
	for _, contact := range fixture.Contacts {
		contacts[contact.ID] = contact
	}
	groups := make(map[string]channelmodel.Group, len(fixture.Groups))
	members := make(map[string][]channelmodel.GroupMember, len(fixture.Groups))
	for _, group := range fixture.Groups {
		members[group.ID] = slices.Clone(group.Members)
		group.Members = nil
		groups[group.ID] = group
	}
	s.contacts = contacts
	s.groups = groups
	s.members = members
}

// SetReporter sets the event reporting function; the binary injects it after creating the SDK Service.
func (s *Source) SetReporter(report ReportFunc) { s.report = report }

// Register registers standard tools, custom test-source tools, and raw file routes before Run.
func (s *Source) Register(service *channel.Service) error {
	standard := []struct {
		name    string
		handler channel.Handler
	}{
		{channelmodel.ToolChannelInfo, s.channelInfo},
		{channelmodel.ToolContactGet, s.contactGet},
		{channelmodel.ToolGroupGet, s.groupGet},
		{channelmodel.ToolSessionList, s.sessionList},
		{channelmodel.ToolSessionGet, s.sessionGet},
		{channelmodel.ToolMessageSend, s.messageSend},
		{channelmodel.ToolMessageList, s.messageList},
		{channelmodel.ToolMessageEstimate, s.messageEstimate},
		{channelmodel.ToolMessageGet, s.messageGet},
		{channelmodel.ToolSubmessageList, s.submessageList},
		{channelmodel.ToolSubsessionGet, s.subsessionGet},
		{channelmodel.ToolSyncPull, s.syncPull},
		{channelmodel.ToolFileResolve, s.fileResolve},
	}
	for _, item := range standard {
		if err := service.Handle(item.name, item.handler); err != nil {
			return err
		}
	}
	custom := []struct {
		spec    channelmodel.ToolSpec
		handler channel.Handler
	}{
		{pageSpec("contact.list"), s.contactList},
		{pageSpec("group.list"), s.groupList},
		{groupMembersSpec(), s.groupMembersList},
		{renameSpec(), s.groupRename},
	}
	for _, item := range custom {
		if err := service.Tool(item.spec, item.handler); err != nil {
			return err
		}
	}
	return service.Files(fileServer{})
}

func pageSpec(name string) channelmodel.ToolSpec {
	return channelmodel.ToolSpec{
		Name:        name,
		ReadOnly:    true,
		InputSchema: jsontext.Value(`{"type":"object","properties":{"after":{"type":"string"},"before":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":500}},"additionalProperties":false}`),
	}
}

func groupMembersSpec() channelmodel.ToolSpec {
	return channelmodel.ToolSpec{
		Name:        "group.members.list",
		ReadOnly:    true,
		InputSchema: jsontext.Value(`{"type":"object","properties":{"groupID":{"type":"string"},"after":{"type":"string"},"before":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":500}},"required":["groupID"],"additionalProperties":false}`),
	}
}

func renameSpec() channelmodel.ToolSpec {
	return channelmodel.ToolSpec{
		Name:        "group.rename",
		Title:       "Rename a test group",
		Description: "Update the in-memory test group name.",
		ReadOnly:    false,
		InputSchema: jsontext.Value(`{"type":"object","properties":{"groupID":{"type":"string"},"name":{"type":"string"}},"required":["groupID","name"],"additionalProperties":false}`),
	}
}

// channelInfo returns the source's display information.
func (s *Source) channelInfo(_ context.Context, call *channel.Call) error {
	name, self := DisplayName, SelfID
	return call.JSON(channelmodel.ChannelInfo{DisplayName: &name, SelfID: &self})
}

// contactGet returns a fixed contact.
func (s *Source) contactGet(_ context.Context, call *channel.Call) error {
	var in channelmodel.ContactGet
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	value, ok := s.contacts[in.ContactID]
	s.mu.Unlock()
	if !ok {
		return errors.ErrNotFound
	}
	return call.JSON(value)
}

// contactList returns fixed contacts in pages.
func (s *Source) contactList(_ context.Context, call *channel.Call) error {
	var in pageInput
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	keys := sortedKeys(s.contacts)
	byKey := make(map[string]channelmodel.Contact, len(keys))
	for _, key := range keys {
		byKey[key] = s.contacts[key]
	}
	s.mu.Unlock()
	refs := make([]itemRef, len(keys))
	for i, key := range keys {
		refs[i] = itemRef{ID: key}
	}
	selected, pagination, err := paginate("contacts", refs, in.pagination(), false)
	if err != nil {
		return err
	}
	result := channelmodel.ContactPage{Items: []channelmodel.Contact{}, Pagination: pagination, Total: new(int64(len(refs)))}
	for _, ref := range selected {
		result.Items = append(result.Items, byKey[ref.ID])
	}
	return call.JSON(result)
}

// groupGet returns group details and all members.
func (s *Source) groupGet(_ context.Context, call *channel.Call) error {
	var in channelmodel.GroupGet
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	value, ok := s.group(in.GroupID)
	s.mu.Unlock()
	if !ok {
		return errors.ErrNotFound
	}
	return call.JSON(value)
}

// groupList returns group information in pages without members.
func (s *Source) groupList(_ context.Context, call *channel.Call) error {
	var in pageInput
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	keys := sortedKeys(s.groups)
	byKey := make(map[string]channelmodel.Group, len(keys))
	for _, key := range keys {
		value, _ := s.group(key)
		value.Members = nil
		byKey[key] = value
	}
	s.mu.Unlock()
	refs := make([]itemRef, len(keys))
	for i, key := range keys {
		refs[i] = itemRef{ID: key}
	}
	selected, pagination, err := paginate("groups", refs, in.pagination(), false)
	if err != nil {
		return err
	}
	result := channelmodel.GroupPage{Items: []channelmodel.Group{}, Pagination: pagination, Total: new(int64(len(refs)))}
	for _, ref := range selected {
		result.Items = append(result.Items, byKey[ref.ID])
	}
	return call.JSON(result)
}

// groupMembersList returns a single group's members in pages.
func (s *Source) groupMembersList(_ context.Context, call *channel.Call) error {
	var in struct {
		GroupID string `json:"groupID"`
		pageInput
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	if _, ok := s.groups[in.GroupID]; !ok {
		s.mu.Unlock()
		return errors.ErrNotFound
	}
	byKey := make(map[string]channelmodel.GroupMember, len(s.members[in.GroupID]))
	for _, member := range s.members[in.GroupID] {
		byKey[member.ContactID] = member
	}
	s.mu.Unlock()
	keys := sortedKeys(byKey)
	refs := make([]itemRef, len(keys))
	for i, key := range keys {
		refs[i] = itemRef{ID: key}
	}
	selected, pagination, err := paginate("members:"+in.GroupID, refs, in.pagination(), false)
	if err != nil {
		return err
	}
	result := channelmodel.MemberPage{Items: []channelmodel.GroupMember{}, Pagination: pagination, Total: new(int64(len(refs)))}
	for _, ref := range selected {
		result.Items = append(result.Items, byKey[ref.ID])
	}
	return call.JSON(result)
}

// groupRename changes an in-memory group name and reports the directory change.
func (s *Source) groupRename(ctx context.Context, call *channel.Call) error {
	var in struct {
		GroupID string `json:"groupID"`
		Name    string `json:"name"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	value, ok := s.groups[in.GroupID]
	if !ok {
		s.mu.Unlock()
		return errors.ErrNotFound
	}
	value.Name, value.DisplayName, value.SortName = in.Name, in.Name, in.Name
	s.groups[in.GroupID] = value
	s.revision++
	seq := s.revision
	s.mu.Unlock()
	result := map[string]string{"groupID": in.GroupID, "name": in.Name}
	if err := s.reportOne(ctx, channelmodel.Event{Type: "sync.delta", Data: mustJSON(channelmodel.SyncDelta{Seq: seq, FullSyncRequired: true})}); err != nil {
		return call.Fail(err, result)
	}
	return call.JSON(result)
}

// sessionList returns group sessions and their message previews in pages.
func (s *Source) sessionList(_ context.Context, call *channel.Call) error {
	var in pageInput
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	keys := sortedKeys(s.groups)
	s.mu.Unlock()
	refs := make([]itemRef, len(keys))
	for i, key := range keys {
		refs[i] = itemRef{ID: key}
	}
	selected, pagination, err := paginate("sessions", refs, in.pagination(), false)
	if err != nil {
		return err
	}
	result := channelmodel.SessionPage{Items: []channelmodel.Session{}, Pagination: pagination, Total: new(int64(len(keys)))}
	for _, ref := range selected {
		value, _ := s.session(ref.ID)
		result.Items = append(result.Items, value)
	}
	return call.JSON(result)
}

// sessionGet returns the specified group session.
func (s *Source) sessionGet(_ context.Context, call *channel.Call) error {
	var in channelmodel.SessionGet
	if err := decode(call, &in); err != nil {
		return err
	}
	value, ok := s.session(in.SessionID)
	if !ok {
		return errors.ErrNotFound
	}
	return call.JSON(value)
}

// messageSend writes one source message per content block and reports message.created.
func (s *Source) messageSend(ctx context.Context, call *channel.Call) error {
	var in struct {
		SessionID       string                     `json:"sessionID"`
		SubsessionID    string                     `json:"subsessionID"`
		AnchorMessageID string                     `json:"anchorMessageID"`
		Contents        []channelmodel.SendContent `json:"contents"`
		Options         jsontext.Value             `json:"options"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	session, ok := s.session(in.SessionID)
	if !ok {
		return errors.ErrNotFound
	}
	now := time.Now().UTC()
	messages := make([]channelmodel.Message, 0, len(in.Contents))
	events := make([]channelmodel.Event, 0, len(in.Contents))
	s.mu.Lock()
	for _, content := range in.Contents {
		message := channelmodel.Message{
			ID:           rand.Text(),
			SessionID:    in.SessionID,
			SessionName:  session.Name,
			SenderID:     SelfID,
			SenderName:   DisplayName,
			IsSelf:       true,
			Time:         now,
			Type:         content.Type,
			Content:      content.Content,
			ReplyTo:      content.ReplyToMessageID,
			SubsessionID: in.SubsessionID,
		}
		for _, media := range content.Media {
			message.Media = append(message.Media, channelmodel.Media{URL: media.URL, Type: media.Type, Name: media.Name, MIMEType: media.MIMEType, Size: media.Size})
		}
		if len(content.Mentions) > 0 {
			message.Mentions = slices.Clone(content.Mentions)
		}
		s.messages = append(s.messages, message)
		messages = append(messages, message)
		events = append(events, channelmodel.Event{Type: "message.created", Data: mustJSON(message)})
	}
	s.mu.Unlock()
	result := channelmodel.SendResult{Messages: messages}
	if err := s.reportEvents(ctx, events); err != nil {
		return call.Fail(err, result)
	}
	return call.Sent(result)
}

// messageList filters before paginating from newest to oldest or in ascending time order.
func (s *Source) messageList(_ context.Context, call *channel.Call) error {
	var in channelmodel.MessageQuery
	if err := decode(call, &in); err != nil {
		return err
	}
	page, err := s.listMessages(in)
	if err != nil {
		return err
	}
	return call.JSON(page)
}

// messageGet reads an in-memory message by session and message keys.
func (s *Source) messageGet(_ context.Context, call *channel.Call) error {
	var in channelmodel.MessageGet
	if err := decode(call, &in); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range s.messages {
		if message.SessionID == in.SessionID && message.ID == in.MessageID {
			return call.JSON(message)
		}
	}
	return errors.ErrNotFound
}

// submessageList returns an empty page because this fixture has no on-demand blocks.
func (s *Source) submessageList(_ context.Context, call *channel.Call) error {
	var in channelmodel.SubmessageQuery
	if err := decode(call, &in); err != nil {
		return err
	}
	if _, ok := s.session(in.SessionID); !ok {
		return errors.ErrNotFound
	}
	_, pagination, err := paginate("submessages:"+in.MessageID, nil, pageQuery{After: in.After, Before: in.Before, Limit: in.Limit}, false)
	if err != nil {
		return err
	}
	return call.JSON(channelmodel.SubmessagePage{Items: []channelmodel.Submessage{}, Pagination: pagination, Total: new(int64)})
}

// subsessionGet indicates that the test source has no subsessions.
func (s *Source) subsessionGet(_ context.Context, call *channel.Call) error {
	var in channelmodel.SubsessionGet
	if err := decode(call, &in); err != nil {
		return err
	}
	return errors.ErrNotFound
}

// fileResolve returns an empty URL for fixed files so morning proxies reads through GET /files.
func (s *Source) fileResolve(_ context.Context, call *channel.Call) error {
	var in channelmodel.FileResolveRequest
	if err := decode(call, &in); err != nil {
		return err
	}
	items := make([]channelmodel.FileResolveItem, len(in.Refs))
	for i, ref := range in.Refs {
		items[i] = channelmodel.FileResolveItem{Ref: ref}
		if !strings.Contains(ref, FixtureFileID) && !strings.Contains(ref, RecoveryImageFileID) {
			items[i].Error = channelmodel.FileErrorNotFound
		}
	}
	return call.JSON(channelmodel.FileResolveResponse{Items: items})
}

// syncPull writes a complete snapshot of contacts, groups, and group members.
func (s *Source) syncPull(ctx context.Context, call *channel.Call) error {
	stream, err := call.SSE()
	if err != nil {
		return err
	}
	defer stream.Close()
	s.mu.Lock()
	seq := s.revision
	truncated := s.syncTruncated
	contacts := make([]channelmodel.Contact, 0, len(s.contacts))
	for _, key := range slices.Sorted(func(yield func(string) bool) {
		for key := range s.contacts {
			if !yield(key) {
				return
			}
		}
	}) {
		contacts = append(contacts, s.contacts[key])
	}
	groups := make([]channelmodel.Group, 0, len(s.groups))
	memberRefs := 0
	for _, key := range slices.Sorted(func(yield func(string) bool) {
		for key := range s.groups {
			if !yield(key) {
				return
			}
		}
	}) {
		value, _ := s.group(key)
		memberRefs += len(value.Members)
		groups = append(groups, value)
	}
	s.mu.Unlock()
	if err := stream.Event("sync.header", channelmodel.SyncHeader{Seq: seq}); err != nil {
		return err
	}
	if truncated {
		if len(contacts) > 0 {
			return stream.Event("sync.contact", contacts[0])
		}
		return nil
	}
	for _, contact := range contacts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stream.Event("sync.contact", contact); err != nil {
			return err
		}
	}
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stream.Event("sync.group", group); err != nil {
			return err
		}
	}
	if err := stream.Event("sync.trailer", channelmodel.SyncTrailer{Seq: seq, Contacts: len(contacts), Groups: len(groups), MemberRefs: memberRefs}); err != nil {
		return err
	}
	return stream.Done(struct{}{})
}

// reportOne reports one source event.
func (s *Source) reportOne(ctx context.Context, event channelmodel.Event) error {
	return s.reportEvents(ctx, []channelmodel.Event{event})
}

// reportEvents passes events to the SDK; morning fills in the registered identity from the authenticated connection.
func (s *Source) reportEvents(ctx context.Context, events []channelmodel.Event) error {
	if s.report == nil {
		return errors.ErrUnavailable.New("Test source reporter is not configured.")
	}
	now := time.Now().UTC()
	for i := range events {
		if events[i].Time == nil {
			events[i].Time = &now
		}
	}
	results, err := s.report(ctx, events)
	if err != nil {
		return err
	}
	for _, res := range results {
		if res.Notification == "rejected" {
			if res.Reason != "" {
				return errors.ErrInvalidArgument.Newf("Event rejected: %s", res.Reason)
			}
			return errors.ErrInvalidArgument.New("Event rejected.")
		}
	}
	return nil
}
