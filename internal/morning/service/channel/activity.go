package channel

import (
	"context"
	"encoding/json/v2"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/xlog"
)

const activityThrottleWindow = time.Minute

// selectFreshActivities returns the subset of items whose timestamp exceeds the 1-minute throttle window
// without advancing s.lastActivity. Callers must call markFreshActivities only after the DB write succeeds.
func (s *Service) selectFreshActivities(channelID base.ChannelID, items []model.IdentityActivity) []model.IdentityActivity {
	if len(items) == 0 {
		return nil
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	batchSeen := make(map[string]time.Time, len(items))
	var fresh []model.IdentityActivity
	for _, it := range items {
		ts := activityTimestamp(it)
		if ts.IsZero() || it.SourceID == "" || it.Kind == "" {
			continue
		}
		key := string(channelID) + "\x00" + it.Kind + "\x00" + it.SourceID
		if prev, ok := s.lastActivity[key]; ok && !ts.After(prev.Add(activityThrottleWindow)) {
			continue
		}
		if prev, ok := batchSeen[key]; ok && !ts.After(prev.Add(activityThrottleWindow)) {
			continue
		}
		batchSeen[key] = ts
		fresh = append(fresh, it)
	}
	return fresh
}

// markFreshActivities advances the 1-minute throttle cache after a DB activity write commits.
func (s *Service) markFreshActivities(channelID base.ChannelID, items []model.IdentityActivity) {
	if len(items) == 0 {
		return
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	if s.lastActivity == nil {
		s.lastActivity = make(map[string]time.Time)
	}
	if len(s.lastActivity) > 10000 {
		clear(s.lastActivity)
	}
	for _, it := range items {
		ts := activityTimestamp(it)
		if ts.IsZero() || it.SourceID == "" || it.Kind == "" {
			continue
		}
		key := string(channelID) + "\x00" + it.Kind + "\x00" + it.SourceID
		if prev, ok := s.lastActivity[key]; !ok || ts.After(prev) {
			s.lastActivity[key] = ts
		}
	}
}

func activityTimestamp(it model.IdentityActivity) time.Time {
	if it.DirectSessionAt != nil && !it.DirectSessionAt.IsZero() {
		return it.DirectSessionAt.UTC()
	}
	if it.GroupMsgAt != nil && !it.GroupMsgAt.IsZero() {
		return it.GroupMsgAt.UTC()
	}
	return time.Time{}
}

func (s *Service) declaresDirectoryTools(id base.ChannelID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tool := range s.tools[id].items {
		switch tool.spec.Name {
		case channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSyncPull:
			return true
		}
	}
	return false
}

func (s *Service) channelSupportsDirectory(ctx context.Context, id base.ChannelID, chType string) bool {
	if s.store == nil || id == "" || base.IsLocalAgentChannelType(chType) {
		return false
	}
	if s.declaresDirectoryTools(id) {
		return true
	}
	hasDir, err := s.store.HasChannelDirectory(ctx, id)
	return err == nil && hasDir
}

func (s *Service) channelEligibleForActivity(ctx context.Context, id base.ChannelID) bool {
	if s.store == nil || id == "" {
		return false
	}
	s.mu.Lock()
	b := s.bindings[id]
	var chType string
	if b != nil {
		chType = b.info.ChannelType
	}
	s.mu.Unlock()
	if chType == "" {
		row, err := s.store.Channel(ctx, string(id))
		if err != nil {
			return false
		}
		chType = row.ChannelType
	}
	return s.channelSupportsDirectory(ctx, id, chType)
}

func (s *Service) recordSessionActivities(ctx context.Context, channelID base.ChannelID, sessions []model.Session) {
	if len(sessions) == 0 || !s.channelEligibleForActivity(ctx, channelID) {
		return
	}
	candidates := make([]model.IdentityActivity, 0, len(sessions))
	for _, row := range sessions {
		if row.LastMessageTime.IsZero() {
			continue
		}
		ts := row.LastMessageTime.UTC()
		if row.GroupID != "" {
			candidates = append(candidates, model.IdentityActivity{
				Kind:       model.IdentityKindGroup,
				SourceID:   row.GroupID,
				LastName:   row.Name,
				GroupMsgAt: &ts,
			})
		} else if row.ContactID != "" {
			candidates = append(candidates, model.IdentityActivity{
				Kind:            model.IdentityKindContact,
				SourceID:        row.ContactID,
				LastName:        row.Name,
				DirectSessionAt: &ts,
			})
		}
	}
	fresh := s.selectFreshActivities(channelID, candidates)
	if len(fresh) == 0 {
		return
	}
	if err := s.store.RecordIdentityActivity(ctx, channelID, fresh); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)), err).Msg("Session identity activity update failed")
		return
	}
	s.markFreshActivities(channelID, fresh)
}

func (s *Service) collectMessageEventActivity(ctx context.Context, info model.Channel, data []byte, eventTime *time.Time) []model.IdentityActivity {
	if len(data) == 0 {
		return nil
	}
	var payload struct {
		SessionID   string     `json:"sessionID"`
		GroupID     string     `json:"groupID"`
		ContactID   string     `json:"contactID"`
		SenderID    string     `json:"senderID"`
		SenderName  string     `json:"senderName"`
		SessionName string     `json:"sessionName"`
		Time        *time.Time `json:"time"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	ts := time.Now().UTC()
	if payload.Time != nil && !payload.Time.IsZero() {
		ts = payload.Time.UTC()
	} else if eventTime != nil && !eventTime.IsZero() {
		ts = eventTime.UTC()
	}
	return s.observeMessageActivity(ctx, info, payload.SessionID, payload.GroupID, payload.ContactID, payload.SenderID, payload.SenderName, payload.SessionName, ts)
}

func (s *Service) recordMessageEventActivity(ctx context.Context, info model.Channel, data []byte, eventTime *time.Time) {
	s.flushMessageActivities(ctx, info.ID, s.collectMessageEventActivity(ctx, info, data, eventTime))
}

func (s *Service) observeMessageActivity(ctx context.Context, info model.Channel, sessionID, groupID, contactID, senderID, senderName, sessionName string, ts time.Time) []model.IdentityActivity {
	knownGroup := groupID
	knownContact := contactID
	if sessionID != "" {
		if groupID != "" || contactID != "" {
			obsEpoch, obsSeq := s.sessionTargets.BeginObservation(info.ID)
			s.sessionTargets.Observe(info.ID, sessionID, groupID, contactID, true, obsEpoch, obsSeq)
		} else {
			if sess, ok := s.sessionCatalog.LookupSession(info.ID, sessionID); ok {
				knownGroup = sess.GroupID
				knownContact = sess.ContactID
			} else if snap := s.sessionTargets.Lookup(info.ID, sessionID); snap.State == model.SessionTargetResolved {
				knownGroup = snap.GroupID
				knownContact = snap.ContactID
			}
		}
		s.sessionCatalog.ObserveEvent(info.ID, sessionID, groupID, contactID, sessionName, ts)
		s.identityStats.Invalidate(info.ID, sessionID, knownGroup, knownContact, senderID)
	}
	if !s.channelSupportsDirectory(ctx, info.ID, info.ChannelType) {
		return nil
	}
	var candidates []model.IdentityActivity
	if knownGroup != "" {
		candidates = append(candidates, model.IdentityActivity{
			Kind:       model.IdentityKindGroup,
			SourceID:   knownGroup,
			LastName:   sessionName,
			GroupMsgAt: &ts,
		})
		if senderID != "" && senderID != info.SelfID {
			candidates = append(candidates, model.IdentityActivity{
				Kind:       model.IdentityKindContact,
				SourceID:   senderID,
				LastName:   senderName,
				GroupMsgAt: &ts,
			})
		}
	} else {
		peerID := knownContact
		if peerID == "" && senderID != "" && senderID != info.SelfID {
			peerID = senderID
		}
		if peerID != "" {
			candidates = append(candidates, model.IdentityActivity{
				Kind:            model.IdentityKindContact,
				SourceID:        peerID,
				LastName:        senderName,
				DirectSessionAt: &ts,
			})
		}
	}
	return candidates
}

func (s *Service) flushMessageActivities(ctx context.Context, channelID base.ChannelID, candidates []model.IdentityActivity) {
	if len(candidates) == 0 {
		return
	}
	fresh := s.selectFreshActivities(channelID, candidates)
	if len(fresh) == 0 {
		return
	}
	if err := s.store.UpdateExistingIdentityActivity(ctx, channelID, fresh); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)), err).Msg("Message identity activity update failed")
		return
	}
	s.markFreshActivities(channelID, fresh)
}
