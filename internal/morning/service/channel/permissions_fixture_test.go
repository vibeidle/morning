package channel

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func permissionJSON(t *testing.T, readOnly bool, ids ...string) sqltype.JSON {
	t.Helper()
	grants := make([]base.ChannelPermission, 0, len(ids))
	for _, id := range ids {
		grants = append(grants, base.ChannelPermission{ChannelID: id, ReadOnly: readOnly})
	}
	value, err := sqltype.EncodeJSON(grants)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
