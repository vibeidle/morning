package entity

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceContentReader queries authorized Library documents and table rows for /identities/content.
type WorkspaceContentReader interface {
	QueryIdentityContent(ctx context.Context, principal *auth.Principal, targetURIs []string, targetToAccounts map[string][]string, keyword string) ([]model.IdentityContentItem, error)
}

// RunLivenessReader batch-filters Run IDs using execution.Service.Run liveness semantics.
type RunLivenessReader interface {
	LiveRunsByIDs(ctx context.Context, ids []base.RunID) (map[base.RunID]workflowmodel.Run, error)
}

// ExpandAuthorizedSessionURIs resolves current backed-up session URIs for authorized account identity URIs
// without writing or creating DDL. Used by legacy /identities/references to expand A into T = A ∪ S(A).
func (s *Service) ExpandAuthorizedSessionURIs(ctx context.Context, principal *auth.Principal, accountURIs []string) ([]string, error) {
	if s == nil || s.channels == nil || len(accountURIs) == 0 {
		return nil, nil
	}
	canRead := viewerCanReadChannel(ctx, principal)
	seen := make(map[string]bool)
	var out []string
	for _, raw := range accountURIs {
		_, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		if chID.Validate() != nil {
			continue
		}
		if canRead != nil && !canRead(ref.ChannelID) {
			continue
		}
		res, readErr := s.channels.IdentitySessionIDs(ctx, model.IdentitySessionIDsRequest{
			ChannelID:  chID,
			Kind:       ref.Kind,
			SourceID:   ref.SourceID,
			BackupOnly: true,
		})
		if readErr != nil {
			return nil, readErr
		}
		for _, sid := range res.SessionIDs {
			sessURI := uri.FormatSessionURI(ref.ChannelID, sid)
			if !seen[sessURI] {
				seen[sessURI] = true
				out = append(out, sessURI)
			}
		}
	}
	return out, nil
}

func addViaAccount(m map[string][]string, targetURI, accountURI string) {
	list := m[targetURI]
	if !slices.Contains(list, accountURI) {
		m[targetURI] = append(list, accountURI)
	}
}

func sortChannelSet(set map[base.ChannelID]bool) []base.ChannelID {
	if len(set) == 0 {
		return nil
	}
	out := make([]base.ChannelID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func compareContentItemDesc(a, b model.IdentityContentItem) int {
	aT, bT := a.UpdatedAt.UTC(), b.UpdatedAt.UTC()
	if !aT.Equal(bT) {
		if aT.After(bT) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
		return c
	}
	return cmp.Compare(a.ResourceKey, b.ResourceKey)
}

func contentItemStrictlyAfter(item model.IdentityContentItem, anchorTime time.Time, anchorKind, anchorKey string) bool {
	iT, aT := item.UpdatedAt.UTC(), anchorTime.UTC()
	if !iT.Equal(aT) {
		return iT.Before(aT)
	}
	if c := cmp.Compare(item.Kind, anchorKind); c != 0 {
		return c > 0
	}
	return cmp.Compare(item.ResourceKey, anchorKey) > 0
}

// ListIdentityContent aggregates deduplicated cross-module content (documents, table rows, chats,
// live runs, automations, and backed-up files) linked to an identity or its visible linked Person accounts.
// All authorization and redaction projections occur BEFORE keyword filtering, deduplication, and pagination.
func (s *Service) ListIdentityContent(ctx context.Context, principal *auth.Principal, q model.IdentityContentQuery) (model.IdentityContentResult, error) {
	kind := strings.TrimSpace(q.Kind)
	if kind == "" {
		kind = model.IdentityContentKindAll
	}
	limit := q.Limit
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, q.URI, q.Scope, subjectLoadOpts{
		needPersonInAccountScope: true,
		validate: func() error {
			if !model.ValidIdentityContentKind(kind) {
				return errors.ErrInvalidArgument.New("kind must be all, document, table_row, chat, run, automation, or file")
			}
			if len(q.Keyword) > 4096 {
				return errors.ErrInvalidArgument.New("keyword exceeds maximum length")
			}
			if limit > 200 {
				return errors.ErrInvalidArgument.New("limit must be between 1 and 200")
			}
			return nil
		},
	})
	if err != nil {
		return model.IdentityContentResult{}, err
	}
	if limit <= 0 {
		limit = 30
	}

	canonical := subj.canonical
	scope := subj.scope
	isAdmin := subj.isAdmin
	canWorkspace := principal.CanReadWorkspace()
	canRead := subj.canRead
	allVisibleURIs := subj.allVisibleURIs
	scopeVisibleURIs := subj.scopeVisibleURIs
	memberHash := model.MemberSetHash(scopeVisibleURIs)

	var afterAnchor *model.IdentityContentCursor
	if q.After != "" {
		dec, decErr := model.DecodeIdentityContentCursor(s.cursorSecret, q.After, canonical, scope, kind, q.Keyword, memberHash, isAdmin, canWorkspace)
		if decErr != nil {
			return model.IdentityContentResult{}, decErr
		}
		afterAnchor = &dec
	}

	vs := model.ViewScopeFromContext(ctx)
	if vs != nil && vs.Kind == model.ViewScopeKindPlugin && !vs.HasPermission(model.PluginPermChannelsRead) {
		return model.IdentityContentResult{}, errors.ErrPermissionDenied.New("Plugin requires channels.read permission for identity content")
	}
	allAccounts, err := s.store.IdentityAccountProfilesForViewer(ctx, allVisibleURIs, isFullPeopleAdmin(ctx, principal), canRead)
	if err != nil {
		return model.IdentityContentResult{}, err
	}

	targetToAccounts := make(map[string][]string, len(allAccounts)*2)
	targetSet := make(map[string]bool, len(allAccounts)*2)
	pendingSet := make(map[base.ChannelID]bool)
	unbackedSet := make(map[base.ChannelID]bool)
	unknownBindingsSet := make(map[base.ChannelID]bool)

	for _, acc := range allAccounts {
		targetSet[acc.IdentityURI] = true
		addViaAccount(targetToAccounts, acc.IdentityURI, acc.IdentityURI)
		if s.channels == nil {
			unknownBindingsSet[acc.ChannelID] = true
			continue
		}
		res, readErr := s.channels.IdentitySessionIDs(ctx, model.IdentitySessionIDsRequest{
			ChannelID:  acc.ChannelID,
			Kind:       acc.Kind,
			SourceID:   acc.SourceID,
			BackupOnly: false,
		})
		if readErr != nil {
			return model.IdentityContentResult{}, readErr
		}
		if res.Coverage.IndexPending {
			pendingSet[acc.ChannelID] = true
		}
		if res.Coverage.Unbacked {
			unbackedSet[acc.ChannelID] = true
		}
		if res.Coverage.UnknownBindings {
			unknownBindingsSet[acc.ChannelID] = true
		}
		for _, sid := range res.SessionIDs {
			sessURI := uri.FormatSessionURI(string(acc.ChannelID), sid)
			targetSet[sessURI] = true
			addViaAccount(targetToAccounts, sessURI, acc.IdentityURI)
		}
	}

	targetURIs := make([]string, 0, len(targetSet))
	for u := range targetSet {
		targetURIs = append(targetURIs, u)
	}
	slices.Sort(targetURIs)

	kwLower := strings.ToLower(strings.TrimSpace(q.Keyword))
	var collected []model.IdentityContentItem

	if canWorkspace && s.workspaceContent != nil {
		wsItems, wsErr := s.workspaceContent.QueryIdentityContent(ctx, principal, targetURIs, targetToAccounts, q.Keyword)
		if wsErr != nil {
			return model.IdentityContentResult{}, wsErr
		}
		if vs != nil {
			for _, item := range wsItems {
				switch item.Kind {
				case model.IdentityContentKindTableRow:
					if vs.CanReadTable(item.NodeID) {
						collected = append(collected, item)
					}
				case model.IdentityContentKindDocument:
					if vs.Kind == model.ViewScopeKindPlugin && vs.HasPermission(model.PluginPermLibraryRead) {
						collected = append(collected, item)
					}
				}
			}
		} else {
			collected = append(collected, wsItems...)
		}
	}

	if isAdmin && vs == nil {
		chatItems, chatErr := s.queryChatContent(ctx, targetURIs, targetToAccounts, kwLower)
		if chatErr != nil {
			return model.IdentityContentResult{}, chatErr
		}
		collected = append(collected, chatItems...)

		runItems, runErr := s.queryRunContent(ctx, targetURIs, targetToAccounts, kwLower)
		if runErr != nil {
			return model.IdentityContentResult{}, runErr
		}
		collected = append(collected, runItems...)

		autoItems, autoErr := s.queryAutomationContent(ctx, targetToAccounts, kwLower)
		if autoErr != nil {
			return model.IdentityContentResult{}, autoErr
		}
		collected = append(collected, autoItems...)
	}

	fileItems, fileErr := s.queryFileContent(ctx, allAccounts, kwLower, pendingSet, unbackedSet)
	if fileErr != nil {
		return model.IdentityContentResult{}, fileErr
	}
	collected = append(collected, fileItems...)

	type itemKey struct {
		kind string
		key  string
	}
	mergedMap := make(map[itemKey]model.IdentityContentItem, len(collected))
	for _, item := range collected {
		ik := itemKey{kind: item.Kind, key: item.ResourceKey}
		existing, ok := mergedMap[ik]
		if !ok {
			slices.Sort(item.ViaAccountURIs)
			item.ViaAccountURIs = slices.Compact(item.ViaAccountURIs)
			mergedMap[ik] = item
			continue
		}
		via := append(existing.ViaAccountURIs, item.ViaAccountURIs...)
		slices.Sort(via)
		existing.ViaAccountURIs = slices.Compact(via)
		if item.UpdatedAt.After(existing.UpdatedAt) {
			existing.UpdatedAt = item.UpdatedAt
		}
		mergedMap[ik] = existing
	}

	allItems := make([]model.IdentityContentItem, 0, len(mergedMap))
	for _, item := range mergedMap {
		allItems = append(allItems, item)
	}

	unscopedCount := 0
	for _, item := range allItems {
		if kind == model.IdentityContentKindAll || item.Kind == kind {
			unscopedCount++
		}
	}

	scopedItems := make([]model.IdentityContentItem, 0, len(allItems))
	var counts model.IdentityContentCounts
	for _, item := range allItems {
		if scope == model.IdentityAnnotateScopeAccount && !slices.Contains(item.ViaAccountURIs, canonical) {
			continue
		}
		counts.All++
		switch item.Kind {
		case model.IdentityContentKindDocument:
			counts.Document++
		case model.IdentityContentKindTableRow:
			counts.TableRow++
		case model.IdentityContentKindChat:
			counts.Chat++
		case model.IdentityContentKindRun:
			counts.Run++
		case model.IdentityContentKindAutomation:
			counts.Automation++
		case model.IdentityContentKindFile:
			counts.File++
		}
		if kind == model.IdentityContentKindAll || item.Kind == kind {
			scopedItems = append(scopedItems, item)
		}
	}

	slices.SortFunc(scopedItems, compareContentItemDesc)

	pageItems := make([]model.IdentityContentItem, 0, min(len(scopedItems), limit))
	hasMore := false
	for _, item := range scopedItems {
		if afterAnchor != nil {
			anchorTime := time.UnixMicro(*afterAnchor.UpdatedUnixMic).UTC()
			if !contentItemStrictlyAfter(item, anchorTime, afterAnchor.ItemKind, afterAnchor.ResourceKey) {
				continue
			}
		}
		if len(pageItems) >= limit {
			hasMore = true
			break
		}
		pageItems = append(pageItems, item)
	}

	res := model.IdentityContentResult{
		Scope:         scope,
		Items:         pageItems,
		Counts:        counts,
		UnscopedCount: unscopedCount,
		HasMoreAfter:  hasMore,
		Coverage: model.IdentityContentCoverage{
			IndexPending:           sortChannelSet(pendingSet),
			UnbackedChannels:       sortChannelSet(unbackedSet),
			UnknownSessionBindings: sortChannelSet(unknownBindingsSet),
		},
	}
	if hasMore && len(pageItems) > 0 {
		last := pageItems[len(pageItems)-1]
		res.AfterCursor = model.EncodeIdentityContentCursor(
			s.cursorSecret, canonical, scope, kind, q.Keyword, memberHash, isAdmin, canWorkspace,
			last.UpdatedAt, last.Kind, last.ResourceKey,
		)
	}
	return res, nil
}

func (s *Service) queryChatContent(
	ctx context.Context,
	targetURIs []string,
	targetToAccounts map[string][]string,
	kwLower string,
) ([]model.IdentityContentItem, error) {
	refs, err := s.store.ContentRefsByTargets(ctx, model.ContentRefKindChat, targetURIs)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	type chatAgg struct {
		viaSet map[string]bool
		maxAt  time.Time
	}
	bySession := make(map[string]*chatAgg)
	sessionIDs := make([]string, 0)
	for _, r := range refs {
		agg, ok := bySession[r.SourceID]
		if !ok {
			agg = &chatAgg{viaSet: make(map[string]bool), maxAt: r.At.UTC()}
			bySession[r.SourceID] = agg
			sessionIDs = append(sessionIDs, r.SourceID)
		}
		if r.At.After(agg.maxAt) {
			agg.maxAt = r.At.UTC()
		}
		for _, acc := range targetToAccounts[r.TargetURI] {
			agg.viaSet[acc] = true
		}
	}
	sessions, err := s.store.ChatSessionsByIDs(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	out := make([]model.IdentityContentItem, 0, len(sessions))
	for sid, agg := range bySession {
		sess, ok := sessions[sid]
		if !ok {
			continue
		}
		title := cmp.Or(strings.TrimSpace(sess.Name), sess.ID)
		summary := strings.TrimSpace(sess.Content)
		if kwLower != "" {
			if !strings.Contains(strings.ToLower(title+"\n"+summary+"\n"+sess.ID), kwLower) {
				continue
			}
		}
		at := agg.maxAt
		via := make([]string, 0, len(agg.viaSet))
		for u := range agg.viaSet {
			via = append(via, u)
		}
		slices.Sort(via)
		out = append(out, model.IdentityContentItem{
			Kind:           model.IdentityContentKindChat,
			ResourceKey:    sess.ID,
			Title:          title,
			Summary:        summary,
			UpdatedAt:      at,
			ViaAccountURIs: via,
			ChatSessionID:  sess.ID,
		})
	}
	return out, nil
}

func (s *Service) queryRunContent(
	ctx context.Context,
	targetURIs []string,
	targetToAccounts map[string][]string,
	kwLower string,
) ([]model.IdentityContentItem, error) {
	if s.runLiveness == nil {
		return nil, nil
	}
	refs, err := s.store.ContentRefsByTargets(ctx, model.ContentRefKindRun, targetURIs)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	type runAgg struct {
		viaSet map[string]bool
		maxAt  time.Time
	}
	byRun := make(map[base.RunID]*runAgg)
	runIDs := make([]base.RunID, 0)
	for _, r := range refs {
		rid := base.RunID(r.SourceID)
		agg, ok := byRun[rid]
		if !ok {
			agg = &runAgg{viaSet: make(map[string]bool), maxAt: r.At.UTC()}
			byRun[rid] = agg
			runIDs = append(runIDs, rid)
		}
		if r.At.After(agg.maxAt) {
			agg.maxAt = r.At.UTC()
		}
		for _, acc := range targetToAccounts[r.TargetURI] {
			agg.viaSet[acc] = true
		}
	}
	liveRuns, err := s.runLiveness.LiveRunsByIDs(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	out := make([]model.IdentityContentItem, 0, len(liveRuns))
	for rid, run := range liveRuns {
		agg := byRun[rid]
		title := cmp.Or(strings.TrimSpace(run.Title), string(run.ID))
		summary := strings.TrimSpace(run.Summary)
		if kwLower != "" {
			if !strings.Contains(strings.ToLower(title+"\n"+summary+"\n"+run.Status+"\n"+string(run.ID)), kwLower) {
				continue
			}
		}
		at := agg.maxAt
		if run.StartedAt.After(at) {
			at = run.StartedAt.UTC()
		}
		if run.FinishedAt.After(at) {
			at = run.FinishedAt.UTC()
		}
		via := make([]string, 0, len(agg.viaSet))
		for u := range agg.viaSet {
			via = append(via, u)
		}
		slices.Sort(via)
		out = append(out, model.IdentityContentItem{
			Kind:           model.IdentityContentKindRun,
			ResourceKey:    string(run.ID),
			Title:          title,
			Subtitle:       run.OriginKind,
			Summary:        summary,
			UpdatedAt:      at,
			ViaAccountURIs: via,
			RunID:          run.ID,
			RunStatus:      run.Status,
			AutomationID:   base.TaskID(run.AutomationID),
		})
	}
	return out, nil
}

func (s *Service) queryAutomationContent(
	ctx context.Context,
	targetToAccounts map[string][]string,
	kwLower string,
) ([]model.IdentityContentItem, error) {
	autos, err := s.store.ListAllAutomations(ctx)
	if err != nil || len(autos) == 0 {
		return nil, err
	}
	var out []model.IdentityContentItem
	for _, auto := range autos {
		viaSet := make(map[string]bool)
		if !auto.Senders.IsSQLNull() {
			if senders, decErr := auto.Senders.Decode[model.SenderSelection](); decErr == nil {
				for _, raw := range senders.Allow {
					if norm, _, normErr := uri.NormalizeIdentityURI(raw); normErr == nil {
						for _, acc := range targetToAccounts[norm] {
							viaSet[acc] = true
						}
					}
				}
				for _, raw := range senders.Deny {
					if norm, _, normErr := uri.NormalizeIdentityURI(raw); normErr == nil {
						for _, acc := range targetToAccounts[norm] {
							viaSet[acc] = true
						}
					}
				}
			}
		}
		if !auto.SessionRules.IsSQLNull() {
			if rules, decErr := auto.SessionRules.Decode[[]model.SessionRules](); decErr == nil {
				for _, rule := range rules {
					if len(rule.SessionIDs) == 0 || rule.ChannelID == "" {
						continue
					}
					for _, sid := range rule.SessionIDs {
						if sid == "" {
							continue
						}
						sessURI := uri.FormatSessionURI(string(rule.ChannelID), sid)
						for _, acc := range targetToAccounts[sessURI] {
							viaSet[acc] = true
						}
					}
				}
			}
		}
		if len(viaSet) == 0 {
			continue
		}
		title := cmp.Or(strings.TrimSpace(auto.Name), string(auto.ID))
		if kwLower != "" {
			if !strings.Contains(strings.ToLower(title+"\n"+auto.Trigger+"\n"+string(auto.ID)), kwLower) {
				continue
			}
		}
		via := make([]string, 0, len(viaSet))
		for u := range viaSet {
			via = append(via, u)
		}
		slices.Sort(via)
		enabled := auto.Enabled
		out = append(out, model.IdentityContentItem{
			Kind:              model.IdentityContentKindAutomation,
			ResourceKey:       string(auto.ID),
			Title:             title,
			Subtitle:          auto.Trigger,
			UpdatedAt:         auto.UpdatedAt.UTC(),
			ViaAccountURIs:    via,
			AutomationID:      auto.ID,
			AutomationTrigger: auto.Trigger,
			AutomationEnabled: &enabled,
		})
	}
	return out, nil
}

func compareFileItemDesc(a, b model.IdentityContentItem) int {
	aT, bT := a.UpdatedAt.UTC(), b.UpdatedAt.UTC()
	if !aT.Equal(bT) {
		if aT.After(bT) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(string(b.ChannelID), string(a.ChannelID)); c != 0 {
		return c
	}
	if c := cmp.Compare(b.SourceMessageURI, a.SourceMessageURI); c != 0 {
		return c
	}
	return cmp.Compare(a.ResourceKey, b.ResourceKey)
}

func (s *Service) queryFileContent(
	ctx context.Context,
	accounts []model.IdentityAccountProfile,
	kwLower string,
	pendingSet map[base.ChannelID]bool,
	unbackedSet map[base.ChannelID]bool,
) ([]model.IdentityContentItem, error) {
	if s.channels == nil || len(accounts) == 0 {
		return nil, nil
	}
	var collected []model.IdentityContentItem
	for _, acc := range accounts {
		res, readErr := s.channels.IdentityFiles(ctx, model.IdentityFilesRequest{
			ChannelID:   acc.ChannelID,
			IdentityURI: acc.IdentityURI,
			Kind:        acc.Kind,
			SourceID:    acc.SourceID,
			Keyword:     kwLower,
		})
		if readErr != nil {
			return nil, readErr
		}
		if res.Coverage.Unbacked {
			unbackedSet[acc.ChannelID] = true
		}
		if res.Coverage.IndexPending {
			pendingSet[acc.ChannelID] = true
		}
		collected = append(collected, res.Items...)
	}
	if len(collected) == 0 {
		return nil, nil
	}
	slices.SortFunc(collected, compareFileItemDesc)

	type fileAgg struct {
		item   model.IdentityContentItem
		viaSet map[string]bool
	}
	byKey := make(map[string]*fileAgg, len(collected))
	var order []string
	for _, item := range collected {
		agg, exists := byKey[item.ResourceKey]
		if !exists {
			viaSet := make(map[string]bool, len(item.ViaAccountURIs))
			for _, u := range item.ViaAccountURIs {
				viaSet[u] = true
			}
			byKey[item.ResourceKey] = &fileAgg{item: item, viaSet: viaSet}
			order = append(order, item.ResourceKey)
			continue
		}
		for _, u := range item.ViaAccountURIs {
			agg.viaSet[u] = true
		}
	}

	out := make([]model.IdentityContentItem, 0, len(order))
	for _, k := range order {
		agg := byKey[k]
		via := make([]string, 0, len(agg.viaSet))
		for u := range agg.viaSet {
			via = append(via, u)
		}
		slices.Sort(via)
		agg.item.ViaAccountURIs = via
		out = append(out, agg.item)
	}
	return out, nil
}
