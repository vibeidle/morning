package link

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestLinkPrincipalPreservesChannelAndMorningAccess(t *testing.T) {
	t.Parallel()
	grants, err := sqltype.EncodeJSON([]base.ChannelPermission{{ChannelID: "ch_1", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := linkPrincipal(&model.APIKey{
		ID:                 "key_1",
		ChannelPermissions: grants,
		ChannelAccess:      true,
		MorningAccess:      true,
		WorkspaceRead:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !principal.ChannelAccess || !principal.MorningAccess || !principal.WorkspaceRead || !principal.CanReadChannel("ch_1") || principal.CanWriteChannel("ch_1") {
		t.Fatalf("unexpected principal projection: %+v", principal)
	}
}

func TestAddRejectsKeyWithColon(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	if _, err := svc.Add(t.Context(), "https://peer.example.invalid", "bad:key", nil); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("Add accepted colon key: err=%v", err)
	}
}
