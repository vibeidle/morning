package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestBackupFileIdentityIgnoresDescription(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		if err := db.InitBackup(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		owner := base.NewChannelID()
		fid := string(base.NewFileID())
		key := "media://" + fid
		media, err := sqltype.EncodeJSON([]base.Media{{URL: key + "/one.jpg?x=1", Type: "image"}, {URL: key + "/two.pdf?x=2", Type: "file"}, {URL: "media://" + fid, Type: "image"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupEvent(t.Context(), h, model.Message{ID: "m", SessionID: "s", ChannelID: owner, Type: "image", Media: media}, false); err != nil {
			t.Fatal(err)
		}
		var rows []model.BackupFile
		if err := h.Read().Find(&rows).Error; err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		for _, r := range rows {
			if r.SourceID != fid || r.URL != "media://"+fid {
				t.Fatal("description entered identity", r)
			}
		}
	})
}
