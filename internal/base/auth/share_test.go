package auth

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestSharePrincipalPermissionsAreExplicit(t *testing.T) {
	t.Parallel()
	p := &Principal{Kind: InstanceLink, Subject: "synthetic-instance", ChannelPermissions: []base.ChannelPermission{{ChannelID: "selected", ReadOnly: true}}, Admin: true, AllChannels: true, AllChannelsReadOnly: true, ChannelAccess: true}
	if !p.CanReadChannel("selected") || !p.CanCallTool("selected", true) {
		t.Fatal("explicit read refused")
	}
	if p.IsAdmin() || p.CanReadChannel("unselected") || p.CanWriteChannel("selected") || p.CanCallTool("selected", false) {
		t.Fatal("share widened to administration, implicit scope or write")
	}
	p.ChannelPermissions[0].ReadOnly = false
	if !p.CanWriteChannel("selected") || !p.CanCallTool("selected", false) || p.CanWriteChannel("unselected") {
		t.Fatal("share write did not follow its explicit entry")
	}
	p.ChannelPermissions = nil
	if p.CanReadChannel("selected") {
		t.Fatal("withdrawn selection ignored")
	}
}
