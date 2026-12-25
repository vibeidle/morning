package channel

import (
	"encoding/json/jsontext"
	"testing"
)

func TestRemoteSessionRetainsOwnerProgress(t *testing.T) {
	row, err := remoteSessionValue(jsontext.Value(`{"id":"s1","channelID":"ch_0000000000e008000000000000","name":"Fixture session","backup":{"total":12,"messageCount":4,"historyComplete":false,"recentThrough":"2026-11-11T00:00:00Z"}}`), "ch_0000000000e008000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if row.ID != "s1" || row.Name != "Fixture session" || row.Backup == nil || row.Backup.Total == nil || *row.Backup.Total != 12 || row.Backup.MessageCount != 4 || row.Backup.HistoryComplete || row.Backup.RecentThrough.IsZero() {
		t.Fatalf("remote session: %+v", row)
	}
	if _, err := remoteSessionValue(jsontext.Value(`{"id":"s1","channelID":"another"}`), row.ChannelID); err == nil {
		t.Fatal("accepted another Channel's session")
	}
	if session, err := remoteSessionValue(jsontext.Value(`{"id":"s1"}`), row.ChannelID); err != nil || session.ID != "s1" || session.ChannelID != row.ChannelID {
		t.Fatalf("session from scoped link: %+v %v", session, err)
	}
}
