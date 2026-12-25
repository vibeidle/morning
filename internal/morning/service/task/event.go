package task

import (
	"encoding/json/v2"
	"slices"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func validateEventOptions(row model.Automation) error {
	if row.Trigger != "event" && len(row.Events) > 0 || row.Trigger == "event" && len(row.Events) == 0 {
		return errors.ErrInvalidArgument.New("Event names are required only for an event trigger")
	}
	for i, pattern := range row.Events {
		if slices.Contains(row.Events[:i], pattern) {
			return errors.ErrInvalidArgument.Newf("Duplicate event pattern %q", pattern)
		}
		if err := event.ValidatePattern(pattern, event.PatternTargetAutomation); err != nil {
			return err
		}
	}
	return nil
}

func matchesAnyEventPattern(patterns []string, eventType string) bool {
	for _, p := range patterns {
		if event.MatchPattern(p, eventType) {
			return true
		}
	}
	return false
}

// matchesEvent applies the Automation's event patterns and unified session-scope semantics to a committed Channel event.
// Session-level events match sessionIDs/labels strictly; Channel-level events (empty sessionID) match by channelID.
func matchesEvent(row model.Automation, ev event.Event, lookup model.SessionLabelLookup, targets *model.SessionTargets) (bool, error) {
	if !row.Enabled || row.Trigger != "event" || event.AutomationExcluded(ev.Type) || !matchesAnyEventPattern(row.Events, ev.Type) {
		return false, nil
	}
	rules, err := row.SessionRules.Decode[[]model.SessionRules]()
	if err != nil {
		return false, err
	}
	if len(rules) == 0 && !event.CarriesContent(ev.Type) {
		return true, nil
	}
	var scope struct {
		SessionID string `json:"sessionID"`
	}
	if len(ev.Data) > 0 {
		if err := json.Unmarshal(ev.Data, &scope); err != nil {
			return false, errors.ErrInvalidArgument.New("Event data has an invalid session ID")
		}
	}
	return model.MatchEventSessionRules(rules, ev.Type, base.ChannelID(ev.ChannelID), scope.SessionID, lookup, targets, model.EmptyAllowAll), nil
}

// eventInput freezes the committed event as untrusted invocation material.
func eventInput(ev model.EventLog) *model.EventInput {
	return &model.EventInput{ChannelID: ev.ChannelID, Type: ev.Type, Time: ev.Time, Data: ev.Data.Bytes(), Depth: ev.Depth}
}
