package model

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/id"
)

func TestResourceIDs(t *testing.T) {
	t.Parallel()
	channelID, outboxID, fileID := NewChannelID(), NewOutboxID(), NewFileID()
	if channelID.Validate() != nil || outboxID.Validate() != nil || fileID.Validate() != nil {
		t.Fatal("invalid generated resource ID")
	}
	if len(channelID) != len("ch_")+6 {
		t.Fatalf("NewChannelID() = %q (len %d), want 6-char suffix", channelID, len(channelID))
	}
	if !strings.HasPrefix(string(fileID), string(FilePrefix)+"_") || ChannelID(fileID).Validate() == nil || FileID(channelID).Validate() == nil || OutboxID(id.New(OutboxPrefix)).Validate() == nil || FileID(id.New(FilePrefix)).Validate() == nil {
		t.Fatal("resource type or encoding was not checked")
	}
	if ChannelID("").Validate() == nil || FileID("").Validate() == nil || OutboxID("").Validate() == nil {
		t.Fatal("zero ID accepted")
	}
}

func TestChannelIDVariableLength(t *testing.T) {
	t.Parallel()
	valid := []ChannelID{
		"ch_a3k9m2",
		"ch_a3k9m2p",
		"ch_0123456789abcdefghjkmnpqrs",
		ChannelID(id.NewTypeID(ChannelPrefix)),
	}
	for _, raw := range valid {
		if err := raw.Validate(); err != nil {
			t.Errorf("ChannelID(%q).Validate() = %v, want nil", raw, err)
		}
	}
	invalid := []ChannelID{
		"",
		"ch_",
		"ch_abc",
		"ch_a3k9",
		"ch_a3k9m",
		"ch_0123456789abcdefghjkmnpqrst",
		"ch_A3K9M2",
		"ch_a3k9mi",
		"ch_a3k9ml",
		"ch_a3k9mo",
		"ch_a3k9mu",
		"mo_a3k9m2",
		"ch_a3k-m2",
	}
	for _, raw := range invalid {
		if err := raw.Validate(); err == nil {
			t.Errorf("ChannelID(%q).Validate() = nil, want error", raw)
		}
	}
}
