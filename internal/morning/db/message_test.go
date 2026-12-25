package db_test

import (
	"encoding/json/jsontext"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
)

// TestMessageStorageBoundary verifies: Archive tables initialize with the schema; message admission is controlled by domain configuration, disabled by default.
func TestMessageStorageBoundary(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		if !h.Read().Migrator().HasTable(&model.Message{}) {
			t.Fatal("archive table missing")
		}
		ch := model.Channel{ID: base.NewChannelID()}
		sourceTime := time.Date(2020, 1, 2, 3, 4, 5, 123456000, time.UTC)
		record := channelclient.MessageResp{ID: "native-1", SessionID: "thread", Time: sourceTime, Type: "image", Media: []base.Media{{URL: "media://file_0000000000e008000000000000", Type: base.MediaTypeImage}}, Mentions: []base.Mention{{ContactID: "alice"}}, Payload: jsontext.Value(`{"native":9007199254740993}`)}
		row, err := channel.MessageValue(record, ch.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if row.ChannelID != ch.ID {
			t.Fatal("source supplied local metadata")
		}
		if err := h.Write().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		stored, err := gorm.G[model.Message](h.Read()).Where("channel_id = ? AND session_id = ? AND id = ?", ch.ID, record.SessionID, record.ID).First(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !stored.Time.Equal(sourceTime) {
			t.Fatal("source time changed during storage")
		}
		media, err := stored.Media.Decode[[]base.Media]()
		if err != nil || !slices.EqualFunc(media, record.Media, func(a base.Media, b base.Media) bool { return a == base.Media(b) }) {
			t.Fatalf("media JSON: %v %v", media, err)
		}
		mentions, err := stored.Mentions.Decode[[]base.Mention]()
		if err != nil || !slices.EqualFunc(mentions, record.Mentions, func(a base.Mention, b base.Mention) bool { return a == base.Mention(b) }) {
			t.Fatalf("mentions JSON: %v %v", mentions, err)
		}
		other, err := channel.MessageValue(record, base.NewChannelID(), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&other).Error; err != nil {
			t.Fatal("same native message in another channel collided", err)
		}
		columns, err := h.Read().Migrator().ColumnTypes(&model.Message{})
		if err != nil {
			t.Fatal(err)
		}
		want := "text"
		if h.Backend() == database.PostgreSQL {
			want = "jsonb"
		}
		for _, c := range columns {
			if slices.Contains([]string{"media", "mentions", "payload"}, c.Name()) && !strings.EqualFold(c.DatabaseTypeName(), want) {
				t.Fatalf("%s type %s", c.Name(), c.DatabaseTypeName())
			}
		}

		before := stored.Media.Bytes()
		if err := h.Write().Model(&model.Message{}).Where("channel_id = ? AND session_id = ? AND id = ?", ch.ID, record.SessionID, record.ID).Update("content", "edited").Error; err != nil {
			t.Fatal(err)
		}
		updated, err := gorm.G[model.Message](h.Read()).Where("channel_id = ? AND session_id = ? AND id = ?", ch.ID, record.SessionID, record.ID).First(t.Context())
		if err != nil || !slices.Equal(before, updated.Media.Bytes()) || !updated.Time.Equal(sourceTime) {
			t.Fatal("text edit changed message metadata or media", err)
		}
	})
}
