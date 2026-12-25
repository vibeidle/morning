package tool

import (
	"context"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAPIKeyAccountsProjection(t *testing.T) {
	t.Parallel()
	keyID := base.NewAPIKeyID()
	grants, err := sqltype.EncodeJSON([]base.ChannelPermission{{ChannelID: "ch_1", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	activeKey := &model.APIKey{
		ID:                 keyID,
		Status:             model.APIKeyStatusActive,
		ChannelPermissions: grants,
		ChannelAccess:      true,
		MorningAccess:      true,
		WorkspaceRead:      true,
	}
	accounts := APIKeyAccounts(func(_ context.Context, id base.APIKeyID) (*model.APIKey, error) {
		if id == keyID {
			return activeKey, nil
		}
		return nil, errors.ErrNotFound
	})

	local, err := accounts.Get(t.Context(), auth.LocalAdmin)
	if err != nil || !local.IsAdmin() {
		t.Fatalf("local_admin lookup = %+v, %v", local, err)
	}
	p, err := accounts.Get(t.Context(), string(keyID))
	if err != nil || p.Kind != auth.APIKey || !p.ChannelAccess || !p.MorningAccess || !p.WorkspaceRead || !p.CanReadWorkspace() || !p.CanReadChannel("ch_1") || p.CanWriteChannel("ch_1") {
		t.Fatalf("api key lookup = %+v, %v", p, err)
	}
	if _, err := accounts.Get(t.Context(), "invalid"); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("invalid subject err = %v, want ErrUnauthenticated", err)
	}
	if _, err := accounts.Get(t.Context(), string(base.NewAPIKeyID())); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("missing key err = %v, want ErrUnauthenticated", err)
	}
	activeKey.Status = model.APIKeyStatusDisabled
	if _, err := accounts.Get(t.Context(), string(keyID)); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("disabled key err = %v, want ErrUnauthenticated", err)
	}
}
