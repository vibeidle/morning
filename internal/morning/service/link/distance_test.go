package link

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestGenerationReceiptDoesNotRenew(t *testing.T) {
	t.Parallel()
	owner := base.NewMorningID()
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	var elapsed time.Duration
	s := &Service{generations: make(map[base.MorningID]*ownerGenerations), config: Config{Elapsed: func() time.Duration { return elapsed }}}
	if !s.admitGeneration(owner, stamp) {
		t.Fatal("first receipt refused")
	}
	elapsed = 59 * time.Second
	if !s.admitGeneration(owner, stamp) {
		t.Fatal("valid duplicate refused")
	}
	elapsed = 60 * time.Second
	if s.admitGeneration(owner, stamp) {
		t.Fatal("circulating copy renewed expired generation")
	}
	if s.admitGeneration(owner, stamp.Add(-time.Second)) {
		t.Fatal("unknown older generation admitted")
	}
	if !s.admitGeneration(owner, stamp.Add(time.Second)) {
		t.Fatal("restarted owner's newer generation refused")
	}
}

func TestGenerationIndependentClocksAndOlderStarts(t *testing.T) {
	t.Parallel()
	for _, wallShift := range []time.Duration{-24 * time.Hour, 24 * time.Hour} {
		t.Run(wallShift.String(), func(t *testing.T) {
			owner := base.NewMorningID()
			stamp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			elapsed := time.Duration(0)
			wall := stamp.Add(wallShift)
			s := &Service{advertisementChanged: make(chan struct{}), generations: make(map[base.MorningID]*ownerGenerations), config: Config{Now: func() time.Time { return wall }, Elapsed: func() time.Duration { return elapsed }}}
			if !s.admitGeneration(owner, stamp) {
				t.Fatal("owner clock offset refused")
			}
			elapsed = 30 * time.Second
			newer := stamp.Add(30 * time.Second)
			if !s.admitGeneration(owner, newer) {
				t.Fatal("new heartbeat refused")
			}
			wall = wall.Add(-2 * wallShift)
			elapsed = 59 * time.Second
			if !s.admitGeneration(owner, stamp) {
				t.Fatal("local wall jump cut the period")
			}
			if s.admitGeneration(owner, stamp.Add(time.Second)) {
				t.Fatal("unknown old generation opened a period")
			}
			elapsed = 60 * time.Second
			s.expire()
			if s.admitGeneration(owner, stamp) {
				t.Fatal("relay/probe restored expired generation")
			}
			if !s.admitGeneration(owner, newer) {
				t.Fatal("older expiry cut the new period")
			}
			elapsed = 90 * time.Second
			if s.admitGeneration(owner, newer) {
				t.Fatal("newer receipt extended old generation")
			}
		})
	}
}

func TestForwardingKeepsNewerNarrowRoute(t *testing.T) {
	t.Parallel()
	channel := base.NewChannelID()
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	old := model.RemoteChannel{Channel: model.Channel{ID: channel}, Permission: permissionAll, Degree: 3, OwnerTimestamp: stamp, Online: true, Tools: []model.ChannelTool{{Name: "read", ReadOnly: true}, {Name: "write"}}}
	fresh := old
	fresh.Permission, fresh.Degree, fresh.OwnerTimestamp, fresh.Tools = permissionRead, 4, stamp.Add(30*time.Second), old.Tools[:1]
	for _, rows := range [][]model.RemoteChannel{{old, fresh}, {fresh, old}} {
		forwarded := pruneEntries(rows)
		if len(forwarded) != 2 || !forwarded[0].OwnerTimestamp.Equal(fresh.OwnerTimestamp) {
			t.Fatalf("new read path lost behind old shorter write path: %+v", forwarded)
		}
	}
	same := fresh
	same.OwnerTimestamp = stamp
	if rows := pruneEntries([]model.RemoteChannel{same, old}); len(rows) != 1 || rows[0].Permission != permissionAll {
		t.Fatalf("dominated same-generation entry forwarded: %+v", rows)
	}
}
