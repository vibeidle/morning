package task

import (
	"cmp"
	"context"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	previewDefaultLookbackHours = 168
	previewMaxLookbackHours     = 168
	previewDefaultScanLimit     = 500
	previewMaxScanLimit         = 1000
	previewMaxSessions          = 20
	previewMaxSamplesPerBucket  = 20
)

type preparedMessageRule struct {
	id           base.TaskID
	name         string
	subject      string
	sessionRules []model.SessionRules
	senders      model.SenderSelection
	filters      []model.MessageFilter
	valid        bool
}

type sourceGrantKey struct {
	subject   string
	channelID base.ChannelID
}

func decodePreparedMessageRule(row model.Automation) preparedMessageRule {
	p := preparedMessageRule{
		id:      row.ID,
		name:    row.Name,
		subject: row.Subject,
	}
	rules, err := row.SessionRules.Decode[[]model.SessionRules]()
	if err != nil {
		return p
	}
	var senders model.SenderSelection
	if !row.Senders.IsSQLNull() {
		s, err := row.Senders.Decode[model.SenderSelection]()
		if err != nil {
			return p
		}
		senders = s
	}
	filters, err := row.MessageFilters.Decode[[]model.MessageFilter]()
	if err != nil {
		return p
	}
	p.sessionRules = rules
	p.senders = senders
	p.filters = filters
	p.valid = true
	return p
}

func (s *Service) evalPreparedMessageRule(
	ctx context.Context,
	rule preparedMessageRule,
	msg model.MessageInput,
	senderErr error,
	directState model.DirectState,
	lookup model.SessionLabelLookup,
	grantCache map[sourceGrantKey]bool,
) bool {
	if !rule.valid || senderErr != nil {
		return false
	}
	if msg.ChannelID != "" {
		gk := sourceGrantKey{subject: rule.subject, channelID: msg.ChannelID}
		allowed, cached := grantCache[gk]
		if !cached {
			allowed = s.sourceGrant(ctx, rule.subject, msg.ChannelID) == nil
			grantCache[gk] = allowed
		}
		if !allowed {
			return false
		}
	}
	if !model.MatchSessionRules(rule.sessionRules, msg.ChannelID, msg.SessionID, lookup, s.sessionTargets, model.SessionMatchOptions{
		EmptyPolicy: model.EmptyDeny,
		CheckSelf:   true,
		IsSelf:      msg.IsSelf,
	}) {
		return false
	}
	if msg.SenderID == "" {
		return false
	}
	if len(rule.senders.Allow) > 0 || len(rule.senders.Deny) > 0 {
		if matchesSenderSelection(rule.senders.Deny, msg.ChannelID, msg.SenderID) {
			return false
		}
		if len(rule.senders.Allow) > 0 && !matchesSenderSelection(rule.senders.Allow, msg.ChannelID, msg.SenderID) {
			return false
		}
	}
	return model.MatchesMessageMetadataFilters(rule.filters, msg, directState)
}

func (s *Service) validateDraftSessionRules(ctx context.Context, rules []model.SessionRules) ([]model.SessionRules, error) {
	if len(rules) == 0 {
		return nil, errors.ErrInvalidArgument.New("Message tasks require session rules")
	}
	normalized := make([]model.SessionRules, len(rules))
	copy(normalized, rules)
	for i, rule := range normalized {
		if !slices.Contains([]string{"", "exclude", "include", "only"}, rule.Self) {
			return nil, errors.ErrInvalidArgument.New("Source self selection must be exclude, include or only")
		}
		if (rule.Self == "include" || rule.Self == "only") && len(rule.SessionIDs) == 0 {
			return nil, errors.ErrInvalidArgument.New("Including self requires an explicit session binding")
		}
		if err := rule.ChannelID.Validate(); err != nil {
			return nil, err
		}
		if _, err := s.store.Channel(ctx, string(rule.ChannelID)); err != nil {
			return nil, err
		}
		if rule.SessionIDs == nil {
			normalized[i].SessionIDs = []string{}
		}
		for _, id := range rule.SessionIDs {
			if !base.ValidKey(id) {
				return nil, errors.ErrInvalidArgument.New("Session IDs must be nonempty source identifiers")
			}
		}
		if len(rule.Labels) > 0 {
			normLabels, err := model.NormalizeIdentityLabels(rule.Labels)
			if err != nil {
				return nil, err
			}
			normalized[i].Labels = normLabels
		}
	}
	return normalized, nil
}

// PreviewHistory evaluates a draft message Automation strictly read-only against recent message.created metadata in event_log.
// It performs zero DB writes, zero watermark updates, zero Run creation, and zero upstream Channel RPCs (no GetMessage, no GetSessionReadOnly).
func (s *Service) PreviewHistory(ctx context.Context, subject string, in model.AutomationHistoryPreviewInput) (model.AutomationHistoryPreviewResult, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	if in.Trigger != "message" {
		return model.AutomationHistoryPreviewResult{}, errors.ErrInvalidArgument.New("History preview only supports message trigger")
	}
	lookbackHours := in.LookbackHours
	if lookbackHours == 0 {
		lookbackHours = previewDefaultLookbackHours
	}
	if lookbackHours < 1 || lookbackHours > previewMaxLookbackHours {
		return model.AutomationHistoryPreviewResult{}, errors.ErrInvalidArgument.Newf("lookbackHours must be between 1 and %d", previewMaxLookbackHours)
	}
	scanLimit := in.ScanLimit
	if scanLimit == 0 {
		scanLimit = previewDefaultScanLimit
	}
	if scanLimit < 1 || scanLimit > previewMaxScanLimit {
		return model.AutomationHistoryPreviewResult{}, errors.ErrInvalidArgument.Newf("scanLimit must be between 1 and %d", previewMaxScanLimit)
	}

	var baselinePrepared *preparedMessageRule
	baselineEnabled := true
	evalSubject := subject

	if in.AutomationID != "" {
		if err := in.AutomationID.Validate(); err != nil {
			return model.AutomationHistoryPreviewResult{}, err
		}
		existing, err := s.store.Automation(ctx, in.AutomationID)
		if err != nil {
			return model.AutomationHistoryPreviewResult{}, err
		}
		if existing.OwnerPlugin != "" {
			return model.AutomationHistoryPreviewResult{}, errors.ErrPermissionDenied.New("Plugin-managed automations cannot be previewed for editing")
		}
		if existing.Trigger != "message" {
			return model.AutomationHistoryPreviewResult{}, errors.ErrInvalidArgument.New("History preview only supports message automations")
		}
		baselineEnabled = existing.Enabled && !existing.Suspended
		evalSubject = existing.Subject
		baselineCopy := existing
		baselineCopy.Enabled = true
		baselineCopy.Suspended = false
		baselineCopy.BotID = ""
		p := decodePreparedMessageRule(baselineCopy)
		baselinePrepared = &p
	}

	botDisabled := false
	if in.BotID != "" {
		if err := in.BotID.Validate(); err != nil {
			return model.AutomationHistoryPreviewResult{}, err
		}
		bot, err := s.store.Bot(ctx, in.BotID)
		if err != nil {
			return model.AutomationHistoryPreviewResult{}, err
		}
		botDisabled = !bot.Enabled
	}

	normSessionRules, err := s.validateDraftSessionRules(ctx, in.SessionRules)
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	draftSenders := in.Senders
	if draftSenders.Allow == nil {
		draftSenders.Allow = []string{}
	}
	if draftSenders.Deny == nil {
		draftSenders.Deny = []string{}
	}
	draftFilters := in.MessageFilters
	if draftFilters == nil {
		draftFilters = []model.MessageFilter{}
	}
	sendersJSON, err := sqltype.EncodeJSON(draftSenders)
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	filtersJSON, err := sqltype.EncodeJSON(draftFilters)
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	draftRow := model.Automation{
		ID:             in.AutomationID,
		Subject:        evalSubject,
		Trigger:        "message",
		Enabled:        true,
		Suspended:      false,
		Senders:        sendersJSON,
		MessageFilters: filtersJSON,
	}
	if err := s.validateMessageOptions(ctx, &draftRow); err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	normSenders, err := draftRow.Senders.Decode[model.SenderSelection]()
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	normFilters, err := draftRow.MessageFilters.Decode[[]model.MessageFilter]()
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}

	proposedPrepared := preparedMessageRule{
		id:           in.AutomationID,
		subject:      evalSubject,
		sessionRules: normSessionRules,
		senders:      normSenders,
		filters:      normFilters,
		valid:        true,
	}

	hasContentFilters := model.HasContentConditions(normFilters)
	needsDirect := model.NeedsDirectCheck(normFilters)

	cache := newBatchEvalCache(nil, 0)
	otherRows, err := s.store.MessageAutomations(ctx)
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}
	otherPrepared := make([]preparedMessageRule, 0, len(otherRows))
	for _, r := range otherRows {
		if in.AutomationID != "" && r.ID == in.AutomationID {
			continue
		}
		if !r.Enabled || r.Suspended {
			continue
		}
		if r.BotID != "" {
			effective, _, bErr := s.lookupBotState(ctx, r, &cache.bots)
			if bErr != nil {
				return model.AutomationHistoryPreviewResult{}, bErr
			}
			if !effective {
				continue
			}
		}
		if r.OwnerPlugin != "" {
			resolved, _, rErr := s.resolvePluginAutomationWithMeta(ctx, r, true)
			if rErr != nil {
				if errors.Is(rErr, errors.ErrNotFound) || errors.Is(rErr, model.ErrPluginAutomationSkipped) {
					continue
				}
				return model.AutomationHistoryPreviewResult{}, rErr
			}
			if !resolved.Enabled || resolved.Suspended || resolved.Trigger != "message" {
				continue
			}
			r = resolved
		}
		p := decodePreparedMessageRule(r)
		if p.valid {
			otherPrepared = append(otherPrepared, p)
		}
	}

	since := time.Now().Add(-time.Duration(lookbackHours) * time.Hour)
	events, truncated, err := s.store.ListRecentMessageEventsForPreview(ctx, since, scanLimit)
	if err != nil {
		return model.AutomationHistoryPreviewResult{}, err
	}

	result := model.AutomationHistoryPreviewResult{
		ScannedCount:       len(events),
		Truncated:          truncated,
		EvaluatedAsEnabled: true,
		BaselineEnabled:    baselineEnabled,
		BotDisabled:        botDisabled,
		HasContentFilters:  hasContentFilters,
		BySession:          []model.AutomationHistoryPreviewSession{},
		Samples: model.AutomationHistoryPreviewSamples{
			Added:      []model.AutomationHistoryPreviewSample{},
			Removed:    []model.AutomationHistoryPreviewSample{},
			Overlapped: []model.AutomationHistoryPreviewSample{},
		},
	}
	if len(events) == 0 {
		return result, nil
	}

	type sessionKey struct {
		channelID base.ChannelID
		sessionID string
	}
	sessionMap := make(map[sessionKey]*model.AutomationHistoryPreviewSession)
	grantCache := make(map[sourceGrantKey]bool)
	lookup := s.labelLookup()

	channelNameOf := func(chID base.ChannelID) string {
		if ch, chErr := s.cachedChannel(ctx, cache, chID); chErr == nil {
			return cmp.Or(ch.Name, string(chID))
		}
		return string(chID)
	}

	var oldestTime, newestTime time.Time
	var addedSamples, removedSamples, overlappedSamples []model.AutomationHistoryPreviewSample

	for _, ev := range events {
		evTime := ev.Time
		if evTime.IsZero() {
			evTime = ev.AdmittedAt
		}
		if !evTime.IsZero() {
			if oldestTime.IsZero() || evTime.Before(oldestTime) {
				oldestTime = evTime
			}
			if newestTime.IsZero() || evTime.After(newestTime) {
				newestTime = evTime
			}
		}

		baseMsg := ev.MatchingInput()
		senderErr := s.identifySenderCached(ctx, &baseMsg, cache)
		directState, _ := resolveSessionDirectState(s.sessionTargets, ev.ChannelID, ev.SessionID)

		baselineMatched := false
		if baselinePrepared != nil {
			baselineMatched = s.evalPreparedMessageRule(ctx, *baselinePrepared, baseMsg, senderErr, directState, lookup, grantCache)
		}
		proposedMatched := s.evalPreparedMessageRule(ctx, proposedPrepared, baseMsg, senderErr, directState, lookup, grantCache)

		directUnresolved := false
		if !proposedMatched && needsDirect && directState == model.DirectStateUnresolved {
			if s.evalPreparedMessageRule(ctx, proposedPrepared, baseMsg, senderErr, model.DirectStateDirect, lookup, grantCache) {
				directUnresolved = true
				result.DirectUnresolvedCount++
			}
		}

		var overlaps []model.AutomationHistoryPreviewRef
		if proposedMatched && len(otherPrepared) > 0 {
			for _, other := range otherPrepared {
				if s.evalPreparedMessageRule(ctx, other, baseMsg, senderErr, directState, lookup, grantCache) {
					overlaps = append(overlaps, model.AutomationHistoryPreviewRef{
						ID:   other.id,
						Name: other.name,
					})
				}
			}
		}
		if overlaps == nil {
			overlaps = []model.AutomationHistoryPreviewRef{}
		}

		if baselineMatched {
			result.Counts.Baseline++
		}
		if proposedMatched {
			result.Counts.Proposed++
		}
		added := !baselineMatched && proposedMatched
		removed := baselineMatched && !proposedMatched && !directUnresolved
		if added {
			result.Counts.Added++
		}
		if removed {
			result.Counts.Removed++
		}
		if baselineMatched && proposedMatched {
			result.Counts.Unchanged++
		}
		if proposedMatched && len(overlaps) > 0 {
			result.Counts.Overlapped++
		}

		if baselineMatched || proposedMatched || directUnresolved {
			sk := sessionKey{channelID: ev.ChannelID, sessionID: ev.SessionID}
			bucket, exists := sessionMap[sk]
			if !exists {
				bucket = &model.AutomationHistoryPreviewSession{
					ChannelID:   ev.ChannelID,
					ChannelName: channelNameOf(ev.ChannelID),
					SessionID:   ev.SessionID,
					SessionName: ev.SessionName,
				}
				sessionMap[sk] = bucket
			} else if bucket.SessionName == "" && ev.SessionName != "" {
				bucket.SessionName = ev.SessionName
			}
			if baselineMatched {
				bucket.Baseline++
			}
			if proposedMatched {
				bucket.Proposed++
			}
			if added {
				bucket.Added++
			}
			if removed {
				bucket.Removed++
			}
			if proposedMatched && len(overlaps) > 0 {
				bucket.Overlapped++
			}
			if directUnresolved {
				bucket.DirectUnresolved = true
			}
		}

		makeSample := func() model.AutomationHistoryPreviewSample {
			return model.AutomationHistoryPreviewSample{
				Sequence:               ev.Sequence,
				EventID:                ev.EventID,
				MessageID:              ev.MessageID,
				Time:                   evTime,
				ChannelID:              ev.ChannelID,
				ChannelName:            channelNameOf(ev.ChannelID),
				SessionID:              ev.SessionID,
				SessionName:            ev.SessionName,
				SenderID:               ev.SenderID,
				SenderName:             ev.SenderName,
				IsSelf:                 baseMsg.IsSelf,
				IsMentionSelf:          ev.IsMentionSelf,
				OverlappingAutomations: overlaps,
			}
		}
		if added {
			addedSamples = append(addedSamples, makeSample())
		}
		if removed {
			removedSamples = append(removedSamples, makeSample())
		}
		if proposedMatched && len(overlaps) > 0 {
			overlappedSamples = append(overlappedSamples, makeSample())
		}
	}

	sortAndCapSamples := func(list []model.AutomationHistoryPreviewSample) []model.AutomationHistoryPreviewSample {
		if len(list) == 0 {
			return []model.AutomationHistoryPreviewSample{}
		}
		slices.SortFunc(list, func(a, b model.AutomationHistoryPreviewSample) int {
			if c := b.Time.Compare(a.Time); c != 0 {
				return c
			}
			return cmp.Compare(b.Sequence, a.Sequence)
		})
		if len(list) > previewMaxSamplesPerBucket {
			list = list[:previewMaxSamplesPerBucket]
		}
		return list
	}
	result.Samples.Added = sortAndCapSamples(addedSamples)
	result.Samples.Removed = sortAndCapSamples(removedSamples)
	result.Samples.Overlapped = sortAndCapSamples(overlappedSamples)

	if !oldestTime.IsZero() {
		t := oldestTime
		result.OldestTime = &t
	}
	if !newestTime.IsZero() {
		t := newestTime
		result.NewestTime = &t
	}

	sessions := make([]model.AutomationHistoryPreviewSession, 0, len(sessionMap))
	for _, bucket := range sessionMap {
		if bucket.Added == 0 && bucket.Removed == 0 && bucket.Overlapped == 0 && !bucket.DirectUnresolved {
			continue
		}
		sessions = append(sessions, *bucket)
	}
	slices.SortFunc(sessions, func(a, b model.AutomationHistoryPreviewSession) int {
		ca := a.Added + a.Removed
		cb := b.Added + b.Removed
		if ca != cb {
			return cmp.Compare(cb, ca)
		}
		if a.Overlapped != b.Overlapped {
			return cmp.Compare(b.Overlapped, a.Overlapped)
		}
		if a.DirectUnresolved != b.DirectUnresolved {
			if a.DirectUnresolved {
				return -1
			}
			return 1
		}
		if a.Proposed != b.Proposed {
			return cmp.Compare(b.Proposed, a.Proposed)
		}
		if a.ChannelID != b.ChannelID {
			return cmp.Compare(a.ChannelID, b.ChannelID)
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	result.TotalAffectedSessions = len(sessions)
	if len(sessions) > previewMaxSessions {
		sessions = sessions[:previewMaxSessions]
	}
	result.BySession = sessions
	return result, nil
}
