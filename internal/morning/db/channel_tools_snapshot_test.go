package db_test

import (
	"encoding/json/jsontext"
	"reflect"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelToolsSnapshotPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "tools-snap", DisplayName: "Snap"})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ch.DecodeToolsSnapshot(); err != nil || got != nil || !ch.ToolsSnapshot.IsSQLNull() {
			t.Fatalf("initial snapshot = %+v, err=%v, null=%t", got, err, ch.ToolsSnapshot.IsSQLNull())
		}

		want := []model.ChannelToolSnapshot{
			{
				Name:           "calendar.create_event",
				Title:          "Create event",
				Description:    "Create a calendar event",
				InputSchema:    jsontext.Value(`{"type":"object"}`),
				TimeoutSeconds: 45,
				ReadOnly:       false,
				Stream:         false,
			},
			{
				Name:        "message.send",
				Description: "Send a message",
				InputSchema: jsontext.Value(`{"type":"object"}`),
				ReadOnly:    false,
				Stream:      true,
			},
		}
		if err := s.SetChannelToolsSnapshot(ctx, ch.ID, want); err != nil {
			t.Fatalf("SetChannelToolsSnapshot: %v", err)
		}
		reloaded, err := s.Channel(ctx, string(ch.ID))
		if err != nil {
			t.Fatal(err)
		}
		got, err := reloaded.DecodeToolsSnapshot()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded snapshot = %+v (err=%v), want %+v", got, err, want)
		}

		afterInfo, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "tools-snap", DisplayName: "Updated"})
		if err != nil {
			t.Fatal(err)
		}
		gotAfterInfo, err := afterInfo.DecodeToolsSnapshot()
		if err != nil || !reflect.DeepEqual(gotAfterInfo, want) {
			t.Fatalf("SaveInfo clobbered tools_snapshot: %+v (err=%v)", gotAfterInfo, err)
		}

		if err := s.SetChannelToolsSnapshot(ctx, ch.ID, nil); err != nil {
			t.Fatalf("clear snapshot: %v", err)
		}
		cleared, err := s.Channel(ctx, string(ch.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := cleared.DecodeToolsSnapshot(); err != nil || got != nil || !cleared.ToolsSnapshot.IsSQLNull() {
			t.Fatalf("cleared snapshot = %+v (err=%v, null=%t), want nil/NULL", got, err, cleared.ToolsSnapshot.IsSQLNull())
		}

		if err := s.SetChannelToolsSnapshot(ctx, base.NewChannelID(), want); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing channel err = %v, want ErrNotFound", err)
		}
	})
}
