package uri_test

import (
	"errors"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
)

func TestRoundTripAllCanonicalURIs(t *testing.T) {
	t.Parallel()

	nodeID := base.NewWorkspaceNodeID()
	rowID := base.NewWorkspaceRowID()
	channelID := string(base.NewChannelID())

	fileURI := uri.FormatFileURI(nodeID)
	if got, err := uri.ParseFileURI(fileURI); err != nil || got != nodeID {
		t.Fatalf("ParseFileURI(%q) = %q, %v; want %q", fileURI, got, err, nodeID)
	}
	if err := uri.ValidateFormat("file-ref", fileURI); err != nil {
		t.Fatalf("ValidateFormat(file-ref): %v", err)
	}

	rowURI := uri.FormatRowURI(nodeID, rowID)
	if got, err := uri.ParseRowURI(rowURI); err != nil || got.NodeID != nodeID || got.RowID != rowID {
		t.Fatalf("ParseRowURI(%q) = %+v, %v; want %q/%q", rowURI, got, err, nodeID, rowID)
	}
	if err := uri.ValidateFormat("row-ref", rowURI); err != nil {
		t.Fatalf("ValidateFormat(row-ref): %v", err)
	}

	contactSourceID := "agent:claude/subagent@1"
	contactURI := uri.FormatIdentityURI(channelID, "contact", contactSourceID)
	wantContactURI := "morning://channels/" + channelID + "/contacts/agent%3Aclaude%2Fsubagent%401"
	if contactURI != wantContactURI {
		t.Fatalf("FormatIdentityURI(contact) = %q, want %q", contactURI, wantContactURI)
	}
	if got, err := uri.ParseIdentityURI(contactURI); err != nil || got.ChannelID != channelID || got.Kind != "contact" || got.SourceID != contactSourceID {
		t.Fatalf("ParseIdentityURI(%q) = %+v, %v", contactURI, got, err)
	}
	if err := uri.ValidateFormat("identity-ref", contactURI); err != nil {
		t.Fatalf("ValidateFormat(identity-ref contact): %v", err)
	}

	groupSourceID := "12345@group/v2"
	groupURI := uri.FormatIdentityURI(channelID, "group", groupSourceID)
	wantGroupURI := "morning://channels/" + channelID + "/groups/12345%40group%2Fv2"
	if groupURI != wantGroupURI {
		t.Fatalf("FormatIdentityURI(group) = %q, want %q", groupURI, wantGroupURI)
	}
	if got, err := uri.ParseIdentityURI(groupURI); err != nil || got.ChannelID != channelID || got.Kind != "group" || got.SourceID != groupSourceID {
		t.Fatalf("ParseIdentityURI(%q) = %+v, %v", groupURI, got, err)
	}
	if err := uri.ValidateFormat("identity-ref", groupURI); err != nil {
		t.Fatalf("ValidateFormat(identity-ref group): %v", err)
	}

	lowerURI := "morning://channels/" + channelID + "/contacts/agent%3aclauDe%2fsub%401"
	normalized, normRef, err := uri.NormalizeIdentityURI(lowerURI)
	if err != nil {
		t.Fatalf("NormalizeIdentityURI(%q): %v", lowerURI, err)
	}
	wantNormalized := "morning://channels/" + channelID + "/contacts/agent%3AclauDe%2Fsub%401"
	if normalized != wantNormalized {
		t.Fatalf("NormalizeIdentityURI = %q, want %q", normalized, wantNormalized)
	}
	if normRef.ChannelID != channelID || normRef.Kind != "contact" || normRef.SourceID != "agent:clauDe/sub@1" {
		t.Fatalf("NormalizeIdentityURI ref = %+v", normRef)
	}

	if bad := uri.FormatIdentityURI(channelID, "invalid", "u1"); bad != "" {
		t.Fatalf("FormatIdentityURI(invalid) = %q, want empty", bad)
	}

	sessionID := "room/12345@group:v1"
	sessionURI := uri.FormatSessionURI(channelID, sessionID)
	wantSessionURI := "morning://channels/" + channelID + "/sessions/room%2F12345%40group%3Av1"
	if sessionURI != wantSessionURI {
		t.Fatalf("FormatSessionURI = %q, want %q", sessionURI, wantSessionURI)
	}
	if got, err := uri.ParseSessionURI(sessionURI); err != nil || got.ChannelID != channelID || got.SessionID != sessionID {
		t.Fatalf("ParseSessionURI(%q) = %+v, %v", sessionURI, got, err)
	}
	if err := uri.ValidateFormat("session-ref", sessionURI); err != nil {
		t.Fatalf("ValidateFormat(session-ref): %v", err)
	}

	messageID := "msg:42/ok@1?v=2"
	messageURI := uri.FormatMessageURI(channelID, sessionID, messageID)
	wantMessageURI := wantSessionURI + "/messages/msg%3A42%2Fok%401%3Fv%3D2"
	if messageURI != wantMessageURI {
		t.Fatalf("FormatMessageURI = %q, want %q", messageURI, wantMessageURI)
	}
	if got, err := uri.ParseMessageURI(messageURI); err != nil || got.ChannelID != channelID || got.SessionID != sessionID || got.MessageID != messageID {
		t.Fatalf("ParseMessageURI(%q) = %+v, %v", messageURI, got, err)
	}
	if err := uri.ValidateFormat("message-ref", messageURI); err != nil {
		t.Fatalf("ValidateFormat(message-ref): %v", err)
	}
}

func TestInvalidURIsRejected(t *testing.T) {
	t.Parallel()

	nodeID := string(base.NewWorkspaceNodeID())
	channelID := string(base.NewChannelID())

	cases := []struct {
		format string
		raw    string
	}{
		{"file-ref", ""},
		{"file-ref", "morning://files/bad"},
		{"file-ref", "morning://files/" + nodeID + "/extra"},
		{"file-ref", "morning://files/" + nodeID + "?q=1"},
		{"row-ref", "morning://tables/" + nodeID + "/rows/bad"},
		{"row-ref", "morning://tables/" + nodeID + "/cols/" + string(base.NewWorkspaceRowID())},
		{"identity-ref", ""},
		{"identity-ref", "morning://entities/ent_01234567890123456789012345"},
		{"identity-ref", "morning://channels/" + channelID + "/contact/u1"},
		{"identity-ref", "morning://channels/" + channelID + "/group/g1"},
		{"identity-ref", "morning://channels/" + channelID + "/sessions/s1"},
		{"identity-ref", "morning://channels/" + channelID + "/contacts/"},
		{"identity-ref", "morning://channels/" + channelID + "/contacts/u1/extra"},
		{"identity-ref", "morning://channels/" + channelID + "%2Fbad/contacts/u1"},
		{"identity-ref", "morning://channels/" + channelID + "/contacts/a%2F..%2Fb"},
		{"identity-ref", "morning://channels/" + channelID + "/contacts/u1#frag"},
		{"identity-ref", "morning://channels/" + channelID + "/contacts/u1?x=1"},
		{"entity-ref", "morning://channels/" + channelID + "/contacts/u1"},
		{"session-ref", "morning://channels/" + channelID + "/sessions/"},
		{"session-ref", "morning://channels/" + channelID + "%2Fbad/sessions/s1"},
		{"session-ref", "morning://channels/" + channelID + "/sessions/a%2F..%2Fb"},
		{"session-ref", "morning://channels/" + channelID + "/sessions/s1/messages/m1"},
		{"message-ref", "morning://channels/" + channelID + "/sessions/s1/messages/m1?x=1"},
		{"message-ref", "morning://channels/" + channelID + "/sessions/s1/messages/..%5Cetc"},
		{"message-ref", "morning://channels//sessions/s1/messages/m1"},
		{"unknown-ref", "morning://files/" + nodeID},
	}

	for _, tc := range cases {
		err := uri.ValidateFormat(tc.format, tc.raw)
		if !errors.Is(err, uri.ErrInvalidURI) {
			t.Errorf("ValidateFormat(%q, %q) = %v, want ErrInvalidURI", tc.format, tc.raw, err)
		}
	}
}
