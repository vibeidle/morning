package model_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestMatchSessionRules(t *testing.T) {
	t.Parallel()
	ch := base.NewChannelID()
	otherCh := base.NewChannelID()
	vipGroupURI := uri.FormatIdentityURI(string(ch), model.IdentityKindGroup, "grp_vip")
	vipLookup := model.MatchLabelSnapshot(map[string]map[string]struct{}{
		vipGroupURI: {"vip": {}},
	})

	targets := model.NewSessionTargets()
	targets.SetBackupEnabled(ch, true)
	epoch, seq := targets.BeginObservation(ch)
	targets.Observe(ch, "s_vip", "grp_vip", "", true, epoch, seq)

	t.Run("empty policy", func(t *testing.T) {
		if model.MatchSessionRules(nil, ch, "s1", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyDeny}) {
			t.Fatal("EmptyDeny matched empty rules")
		}
		if !model.MatchSessionRules(nil, ch, "s1", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("EmptyAllowAll rejected empty rules")
		}
	})

	t.Run("self policy", func(t *testing.T) {
		excludeRules := []model.SessionRules{{ChannelID: ch}}
		includeRules := []model.SessionRules{{ChannelID: ch, Self: "include"}}
		onlyRules := []model.SessionRules{{ChannelID: ch, Self: "only"}}

		if model.MatchSessionRules(excludeRules, ch, "s1", nil, nil, model.SessionMatchOptions{EmptyPolicy: model.EmptyDeny, CheckSelf: true, IsSelf: true}) {
			t.Fatal("default self=exclude matched self message")
		}
		if !model.MatchSessionRules(includeRules, ch, "s1", nil, nil, model.SessionMatchOptions{EmptyPolicy: model.EmptyDeny, CheckSelf: true, IsSelf: true}) {
			t.Fatal("self=include rejected self message")
		}
		if model.MatchSessionRules(onlyRules, ch, "s1", nil, nil, model.SessionMatchOptions{EmptyPolicy: model.EmptyDeny, CheckSelf: true, IsSelf: false}) {
			t.Fatal("self=only matched non-self message")
		}
		if !model.MatchSessionRules(onlyRules, ch, "s1", nil, nil, model.SessionMatchOptions{EmptyPolicy: model.EmptyDeny, CheckSelf: true, IsSelf: true}) {
			t.Fatal("self=only rejected self message")
		}
	})

	t.Run("labels and session targets", func(t *testing.T) {
		labelRule := []model.SessionRules{{ChannelID: ch, Labels: []string{"vip"}}}
		if !model.MatchSessionRules(labelRule, ch, "s_vip", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("resolved labeled session did not match")
		}
		if model.MatchSessionRules(labelRule, ch, "s_unconfirmed", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("unconfirmed backup-enabled session matched label rule")
		}
		if model.MatchSessionRules(labelRule, ch, "", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("sessionless event matched label rule")
		}
		if model.MatchSessionRules(labelRule, otherCh, "s_vip", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("different channel matched")
		}
	})

	t.Run("channel-wide rule matches sessionless event", func(t *testing.T) {
		chRule := []model.SessionRules{{ChannelID: ch}}
		if !model.MatchSessionRules(chRule, ch, "", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("channel-wide rule rejected sessionless event")
		}
		sessRule := []model.SessionRules{{ChannelID: ch, SessionIDs: []string{"s1"}}}
		if model.MatchSessionRules(sessRule, ch, "", vipLookup, targets, model.SessionMatchOptions{EmptyPolicy: model.EmptyAllowAll}) {
			t.Fatal("session-scoped rule matched sessionless event")
		}
	})
}
