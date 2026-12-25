package analyze

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type localDirStubChannels struct {
	hasLocal    bool
	localBatch  int
	rpcContacts int
	rpcGroups   int
	contacts    map[string]model.Contact
	groups      map[string]model.Group
}

func (s *localDirStubChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{}, nil
}

func (s *localDirStubChannels) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return model.Session{}, nil
}

func (s *localDirStubChannels) ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func (s *localDirStubChannels) HasLocalDirectory(context.Context, base.ChannelID) (bool, error) {
	return s.hasLocal, nil
}

func (s *localDirStubChannels) LocalContactsByIDs(_ context.Context, _ base.ChannelID, ids []string) ([]model.Contact, error) {
	s.localBatch++
	out := make([]model.Contact, 0, len(ids))
	for _, id := range ids {
		if c, ok := s.contacts[id]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *localDirStubChannels) LocalGroup(_ context.Context, _ base.ChannelID, groupID string) (model.Group, error) {
	if g, ok := s.groups[groupID]; ok {
		return g, nil
	}
	return model.Group{}, errors.ErrNotFound
}

func (s *localDirStubChannels) LocalContact(_ context.Context, _ base.ChannelID, contactID string) (model.Contact, error) {
	if c, ok := s.contacts[contactID]; ok {
		return c, nil
	}
	return model.Contact{}, errors.ErrNotFound
}

func (s *localDirStubChannels) GetContact(_ context.Context, _, key string, _ bool) (model.Contact, error) {
	s.rpcContacts++
	if c, ok := s.contacts[key]; ok {
		return c, nil
	}
	return model.Contact{}, errors.ErrNotFound
}

func (s *localDirStubChannels) GetGroup(_ context.Context, _, key string, _ bool) (model.Group, error) {
	s.rpcGroups++
	if g, ok := s.groups[key]; ok {
		return g, nil
	}
	return model.Group{}, errors.ErrNotFound
}

func TestAnalyzePrefersLocalDirectoryCacheAndFallsBackCleanly(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("ch_an1yz2")
	stub := &localDirStubChannels{
		hasLocal: true,
		contacts: map[string]model.Contact{
			"u1": {ChannelID: chID, ID: "u1", Name: "Alice", Remark: "Boss Alice"},
			"u2": {ChannelID: chID, ID: "u2", Name: "Bob"},
		},
		groups: map[string]model.Group{
			"g1": {ChannelID: chID, ID: "g1", Name: "Core Team"},
		},
	}
	svc := New(stub, nil, nil, nil, nil, nil)
	msgs := []model.Message{
		{SenderID: "u1"},
		{SenderID: "u2"},
		{SenderID: "u1"},
	}
	profiles := svc.preloadContacts(t.Context(), chID, msgs)
	if stub.localBatch != 1 || stub.rpcContacts != 0 {
		t.Fatalf("local cache mode: localBatch=%d rpcContacts=%d, want 1 and 0", stub.localBatch, stub.rpcContacts)
	}
	if profiles["u1"].preferred != "Boss Alice" || profiles["u2"].preferred != "Bob" {
		t.Fatalf("profiles = %+v", profiles)
	}
	sessName := "g1"
	gotURI := svc.resolveSessionIdentityURI(t.Context(), chID, "g1", model.Session{}, &sessName)
	if stub.rpcGroups != 0 || sessName != "Core Team" || gotURI == "" {
		t.Fatalf("local group resolve: uri=%q name=%q rpcGroups=%d", gotURI, sessName, stub.rpcGroups)
	}

	stub.hasLocal = false
	profilesFallback := svc.preloadContacts(t.Context(), chID, msgs)
	if stub.rpcContacts != 2 || profilesFallback["u1"].preferred != "Boss Alice" {
		t.Fatalf("fallback mode: rpcContacts=%d profiles=%+v", stub.rpcContacts, profilesFallback)
	}
	sessName2 := "g1"
	gotURI2 := svc.resolveSessionIdentityURI(t.Context(), chID, "g1", model.Session{}, &sessName2)
	if stub.rpcGroups != 1 || sessName2 != "Core Team" || gotURI2 == "" {
		t.Fatalf("fallback group resolve: uri=%q name=%q rpcGroups=%d", gotURI2, sessName2, stub.rpcGroups)
	}
}
