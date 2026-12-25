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
	"github.com/vibeidle/morning/pkg/errors"
)

// IdentityChannelReader supplies pure read-only identity channel history, sessions, files, and 30-day stats without circular imports.
type IdentityChannelReader interface {
	IsOnline(id base.ChannelID) bool
	IdentitySessionIDs(ctx context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error)
	IdentitySessions(ctx context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error)
	IdentityMessages(ctx context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error)
	IdentityFiles(ctx context.Context, req model.IdentityFilesRequest) (model.IdentityFilesResult, error)
	IdentityMessageCount30d(ctx context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error)
}

func normalizeDetailScope(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "", model.IdentityAnnotateScopeAll:
		return model.IdentityAnnotateScopeAll, nil
	case model.IdentityAnnotateScopeAccount:
		return model.IdentityAnnotateScopeAccount, nil
	default:
		return "", errors.ErrInvalidArgument.New("scope must be all or account")
	}
}

func isFullPeopleAdmin(ctx context.Context, principal *auth.Principal) bool {
	if principal != nil && !principal.IsAdmin() {
		return false
	}
	vs := model.ViewScopeFromContext(ctx)
	return vs == nil || (vs.Kind == model.ViewScopeKindPlugin && vs.CanReadPeople())
}

func viewerCanReadChannel(ctx context.Context, principal *auth.Principal) func(string) bool {
	if vs := model.ViewScopeFromContext(ctx); vs != nil {
		if vs.Kind == model.ViewScopeKindPlugin {
			if !vs.CanReadPeople() {
				return func(string) bool { return false }
			}
			if principal == nil || principal.IsAdmin() {
				return nil
			}
			return principal.CanReadChannel
		}
		return vs.CanReadChannel
	}
	if principal == nil || principal.IsAdmin() {
		return nil
	}
	return principal.CanReadChannel
}

func shouldReplaceIdentitySession(existing, cand model.IdentitySessionItem) bool {
	existingNull := existing.LastMessageTime == nil || existing.LastMessageTime.IsZero()
	candNull := cand.LastMessageTime == nil || cand.LastMessageTime.IsZero()
	if candNull != existingNull {
		return !candNull
	}
	if !candNull && !cand.LastMessageTime.Equal(*existing.LastMessageTime) {
		return cand.LastMessageTime.After(*existing.LastMessageTime)
	}
	return existing.FromBackup && !cand.FromBackup
}

func (s *Service) authorizeIdentityRead(ctx context.Context, principal *auth.Principal, rawURI string) (string, uri.IdentityRef, error) {
	if principal == nil {
		return "", uri.IdentityRef{}, errors.ErrUnauthenticated
	}
	if principal.Kind == auth.InstanceLink {
		return "", uri.IdentityRef{}, errors.ErrPermissionDenied.New("Instance links cannot read identity details")
	}
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return "", uri.IdentityRef{}, errors.ErrInvalidArgument.New(err.Error())
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil {
		switch vs.Kind {
		case model.ViewScopeKindChannel:
			if !vs.CanReadChannel(ref.ChannelID) {
				return "", uri.IdentityRef{}, errors.ErrPermissionDenied.New("Identity channel is outside the view scope")
			}
		case model.ViewScopeKindPlugin:
			if !vs.CanReadPeople() {
				return "", uri.IdentityRef{}, errors.ErrPermissionDenied.New("Plugin requires people.read permission")
			}
		default:
			return "", uri.IdentityRef{}, errors.ErrPermissionDenied.New("Identity channel is outside the view scope")
		}
	}
	if !principal.IsAdmin() && !principal.CanReadChannel(ref.ChannelID) {
		return "", uri.IdentityRef{}, errors.ErrNotFound
	}
	return canonical, ref, nil
}

type subjectLoadOpts struct {
	needPersonInAccountScope bool
	needPersonView           bool
	needAccounts             bool
	validate                 func() error
}

type authorizedSubject struct {
	canonical        string
	scope            string
	isAdmin          bool
	canRead          func(string) bool
	baseDetail       model.IdentityDetails
	person           *model.Person
	personView       *model.PersonView
	sameSubjectSet   map[string]bool
	allVisibleURIs   []string
	scopeVisibleURIs []string
	accounts         []model.IdentityAccountProfile
}

func (s *Service) loadAuthorizedSubject(
	ctx context.Context,
	principal *auth.Principal,
	rawURI, rawScope string,
	opts subjectLoadOpts,
) (context.Context, authorizedSubject, error) {
	canonical, _, err := s.authorizeIdentityRead(ctx, principal, rawURI)
	if err != nil {
		return ctx, authorizedSubject{}, err
	}
	scope, err := normalizeDetailScope(rawScope)
	if err != nil {
		return ctx, authorizedSubject{}, err
	}
	if opts.validate != nil {
		if err := opts.validate(); err != nil {
			return ctx, authorizedSubject{}, err
		}
	}
	if auth.FromContext(ctx) == nil && principal != nil {
		ctx = auth.WithPrincipal(ctx, principal)
	}

	fullAdmin := isFullPeopleAdmin(ctx, principal)
	isAdmin := principal.IsAdmin()
	includeNoteOnly := fullAdmin
	canRead := viewerCanReadChannel(ctx, principal)
	baseDetail, err := s.store.IdentityForViewer(ctx, canonical, includeNoteOnly, canRead)
	if err != nil {
		return ctx, authorizedSubject{}, err
	}
	canonical = baseDetail.IdentityURI

	subj := authorizedSubject{
		canonical:        canonical,
		scope:            scope,
		isAdmin:          isAdmin,
		canRead:          canRead,
		baseDetail:       baseDetail,
		sameSubjectSet:   map[string]bool{canonical: true},
		allVisibleURIs:   []string{canonical},
		scopeVisibleURIs: []string{canonical},
	}

	var authorizedPersonAccounts []model.PersonAccount
	if scope == model.IdentityAnnotateScopeAll || opts.needPersonInAccountScope || opts.needPersonView {
		person, personAccounts, pErr := s.store.PersonByIdentityURI(ctx, canonical)
		if pErr != nil {
			return ctx, authorizedSubject{}, pErr
		}
		if person != nil && len(personAccounts) > 0 {
			subj.person = person
			for _, acc := range personAccounts {
				subj.sameSubjectSet[acc.IdentityURI] = true
			}
			for _, acc := range personAccounts {
				_, ref, parseErr := uri.NormalizeIdentityURI(acc.IdentityURI)
				if parseErr != nil {
					continue
				}
				if canRead != nil && !canRead(ref.ChannelID) {
					continue
				}
				authorizedPersonAccounts = append(authorizedPersonAccounts, acc)
			}
			if fullAdmin || len(authorizedPersonAccounts) >= 2 {
				seen := map[string]bool{canonical: true}
				for _, acc := range authorizedPersonAccounts {
					if !seen[acc.IdentityURI] {
						seen[acc.IdentityURI] = true
						subj.allVisibleURIs = append(subj.allVisibleURIs, acc.IdentityURI)
					}
				}
			}
		}
	}

	if scope == model.IdentityAnnotateScopeAll {
		subj.scopeVisibleURIs = subj.allVisibleURIs
	}

	if opts.needAccounts || opts.needPersonView {
		loadURIs := subj.scopeVisibleURIs
		if opts.needPersonView && subj.person != nil && (fullAdmin || len(authorizedPersonAccounts) >= 2) {
			loadURIs = subj.allVisibleURIs
		}
		loaded, aErr := s.store.IdentityAccountProfilesForViewer(ctx, loadURIs, includeNoteOnly, canRead)
		if aErr != nil {
			return ctx, authorizedSubject{}, aErr
		}
		profileByURI := make(map[string]model.IdentityAccountProfile, len(loaded))
		for i, prof := range loaded {
			profileByURI[loadURIs[i]] = prof
			if prof.IdentityURI != loadURIs[i] {
				profileByURI[prof.IdentityURI] = prof
			}
		}
		if opts.needAccounts {
			if len(loadURIs) == len(subj.scopeVisibleURIs) {
				subj.accounts = loaded
			} else {
				subj.accounts = make([]model.IdentityAccountProfile, 0, len(subj.scopeVisibleURIs))
				for _, u := range subj.scopeVisibleURIs {
					if prof, ok := profileByURI[u]; ok {
						subj.accounts = append(subj.accounts, prof)
					}
				}
			}
		}
		if opts.needPersonView && subj.person != nil && (fullAdmin || len(authorizedPersonAccounts) >= 2) {
			views := make([]model.PersonAccountView, 0, len(authorizedPersonAccounts))
			for _, acc := range authorizedPersonAccounts {
				_, ref, parseErr := uri.NormalizeIdentityURI(acc.IdentityURI)
				if parseErr != nil {
					continue
				}
				prof := profileByURI[acc.IdentityURI]
				var addedAt *time.Time
				if !acc.AddedAt.IsZero() {
					t := acc.AddedAt
					addedAt = &t
				}
				views = append(views, model.PersonAccountView{
					IdentityURI: acc.IdentityURI,
					ChannelID:   base.ChannelID(ref.ChannelID),
					ChannelType: prof.ChannelType,
					SourceID:    ref.SourceID,
					Name:        cmp.Or(prof.Name, ref.SourceID),
					AvatarURL:   prof.AvatarURL,
					AddedAt:     addedAt,
				})
			}
			pv := &model.PersonView{
				ID:       subj.person.ID,
				Accounts: views,
			}
			if isAdmin {
				pv.DisplayName = subj.person.DisplayName
				pv.Note = subj.person.Note
				pv.CreatedAt = subj.person.CreatedAt
				pv.UpdatedAt = subj.person.UpdatedAt
			}
			subj.personView = pv
		}
	}

	return ctx, subj, nil
}

func aggregateAccountProfiles(accounts []model.IdentityAccountProfile) *model.IdentityAggregatedProfile {
	if len(accounts) == 0 {
		return nil
	}
	agg := &model.IdentityAggregatedProfile{}
	seenPhones := make(map[string]bool)
	seenEmails := make(map[string]bool)
	seenAliases := make(map[string]bool)
	seenEnterprises := make(map[string]bool)
	for _, a := range accounts {
		if agg.Gender == "" && a.Gender != "" {
			agg.Gender = a.Gender
		}
		for _, p := range a.Phones {
			if p != "" && !seenPhones[p] {
				seenPhones[p] = true
				agg.Phones = append(agg.Phones, p)
			}
		}
		for _, em := range a.Emails {
			low := strings.ToLower(em)
			if em != "" && !seenEmails[low] {
				seenEmails[low] = true
				agg.Emails = append(agg.Emails, em)
			}
		}
		if agg.Company == "" && a.Company != "" {
			agg.Company = a.Company
		}
		if agg.Department == "" && a.Department != "" {
			agg.Department = a.Department
		}
		if agg.Job == "" && a.Job != "" {
			agg.Job = a.Job
		}
		if agg.Country == "" && a.Country != "" {
			agg.Country = a.Country
		}
		if agg.Province == "" && a.Province != "" {
			agg.Province = a.Province
		}
		if agg.City == "" && a.City != "" {
			agg.City = a.City
		}
		if agg.Signature == "" && a.Signature != "" {
			agg.Signature = a.Signature
		}
		if agg.Remark == "" && a.Remark != "" {
			agg.Remark = a.Remark
		}
		if agg.RemarkDescription == "" && a.RemarkDescription != "" {
			agg.RemarkDescription = a.RemarkDescription
		}
		if a.Alias != "" && !seenAliases[a.Alias] {
			seenAliases[a.Alias] = true
			agg.Aliases = append(agg.Aliases, a.Alias)
		}
		if a.EnterpriseName != "" && !seenEnterprises[a.EnterpriseName] {
			seenEnterprises[a.EnterpriseName] = true
			agg.EnterpriseNames = append(agg.EnterpriseNames, a.EnterpriseName)
		}
	}
	return agg
}

// GetRichDetail returns complete multi-account profile data, group announcement, overview metrics,
// and coverage disclosure with strict M11 field allowlisting for non-administrators.
func (s *Service) GetRichDetail(ctx context.Context, principal *auth.Principal, rawURI, rawScope string) (model.IdentityRichDetail, error) {
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		needPersonInAccountScope: true,
		needPersonView:           true,
		needAccounts:             true,
	})
	if err != nil {
		return model.IdentityRichDetail{}, err
	}

	canonical := subj.canonical
	scope := subj.scope
	isAdmin := subj.isAdmin
	accounts := subj.accounts
	personForView := subj.personView
	visibleURIs := subj.scopeVisibleURIs

	var totalRefs int64
	var maxAct *time.Time
	var maxPinned *time.Time
	labelSet := make(map[string]struct{})
	for _, acc := range accounts {
		totalRefs += acc.RefCount
		if acc.LastActivityAt != nil && !acc.LastActivityAt.IsZero() {
			if maxAct == nil || acc.LastActivityAt.After(*maxAct) {
				t := *acc.LastActivityAt
				maxAct = &t
			}
		}
		if acc.PinnedAt != nil && !acc.PinnedAt.IsZero() {
			if maxPinned == nil || acc.PinnedAt.After(*maxPinned) {
				t := *acc.PinnedAt
				maxPinned = &t
			}
		}
		for _, l := range acc.Labels {
			labelSet[l] = struct{}{}
		}
	}
	mergedLabels := make([]string, 0, len(labelSet))
	for l := range labelSet {
		mergedLabels = append(mergedLabels, l)
	}
	slices.Sort(mergedLabels)

	detail := subj.baseDetail
	detail.Labels = mergedLabels
	detail.RefCount = totalRefs
	detail.LastActivityAt = maxAct
	detail.Pinned = maxPinned != nil && !maxPinned.IsZero()
	detail.PinnedAt = maxPinned
	if s.channels != nil {
		detail.ChannelOnline = s.channels.IsOnline(detail.ChannelID)
	}
	if detail.AvatarURL == "" {
		for _, acc := range accounts {
			if acc.AvatarURL != "" {
				detail.AvatarURL = acc.AvatarURL
				break
			}
		}
	}

	if !isAdmin {
		detail.Note = ""
		detail.NoteSource = ""
		detail.NoteUpdatedAt = nil
		detail.ProfileOverrides = nil
		detail.FirstSeen = nil
		detail.UpdatedAt = nil
		for i := range accounts {
			accounts[i].ProfileOverrides = nil
		}
		if len(accounts) > 0 && accounts[0].Name != "" {
			detail.Name = accounts[0].Name
		}
		if personForView != nil {
			if len(personForView.Accounts) < 2 {
				personForView = nil
			} else {
				personForView.DisplayName = accounts[0].Name
				personForView.Note = ""
				personForView.CreatedAt = time.Time{}
				personForView.UpdatedAt = time.Time{}
			}
		}
	} else if scope == model.IdentityAnnotateScopeAll && personForView != nil && strings.TrimSpace(personForView.DisplayName) != "" {
		detail.Name = strings.TrimSpace(personForView.DisplayName)
	}

	out := model.IdentityRichDetail{
		Details:  detail,
		IsAdmin:  isAdmin,
		Scope:    scope,
		Person:   personForView,
		Accounts: accounts,
		Stats: model.IdentityDetailStats{
			LastActivityAt: maxAct,
			RefCount:       totalRefs,
			RelationCount:  0,
		},
	}

	if detail.Kind == model.IdentityKindGroup {
		gp, err := s.store.IdentityGroupProfile(ctx, detail.ChannelID, detail.SourceID)
		if err != nil {
			return model.IdentityRichDetail{}, err
		}
		out.GroupProfile = gp
		if gp != nil {
			out.Stats.GroupCount = gp.MemberCount
		}
	} else {
		out.AggregatedProfile = aggregateAccountProfiles(accounts)
		groups, err := s.store.IdentityGroups(ctx, visibleURIs)
		if err != nil {
			return model.IdentityRichDetail{}, err
		}
		out.Stats.GroupCount = len(groups)
	}

	if s.channels != nil {
		msgCount, approx, pending, cov, statsErr := s.computeMessageCount30d(ctx, accounts, detailOnlineStatsBudget)
		if statsErr != nil {
			return model.IdentityRichDetail{}, statsErr
		}
		out.Stats.MessageCount30d = msgCount
		out.Stats.MessageCount30dApprox = approx
		out.Stats.MessageCount30dPending = pending
		out.Coverage = cov
	}

	if relRes, relErr := s.listRelationsForSubject(ctx, principal, subj); relErr != nil {
		return model.IdentityRichDetail{}, relErr
	} else {
		out.Stats.RelationCount = relRes.Total
	}

	if isFullPeopleAdmin(ctx, principal) && detail.Kind == model.IdentityKindContact {
		if sugs, sErr := s.store.SuggestPersonMergesFiltered(ctx, canonical, 20); sErr == nil {
			out.PendingSuggestions = sugs
		}
		if exs, eErr := s.store.ListPersonLinkExclusions(ctx, canonical); eErr == nil {
			out.DismissedPairs = exs
		}
	}

	return out, nil
}

// ListIdentityGroups lists groups containing the target contact (or its visible linked accounts for scope=all).
func (s *Service) ListIdentityGroups(ctx context.Context, principal *auth.Principal, rawURI, rawScope string, after string, limit int) (model.IdentityGroupsResult, error) {
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		validate: func() error {
			if limit > 500 {
				return errors.ErrInvalidArgument.New("limit must be between 1 and 500")
			}
			return nil
		},
	})
	if err != nil {
		return model.IdentityGroupsResult{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	all, err := s.store.IdentityGroups(ctx, subj.scopeVisibleURIs)
	if err != nil {
		return model.IdentityGroupsResult{}, err
	}
	total := len(all)
	if after != "" {
		idx := -1
		for i, g := range all {
			if g.GroupURI == after {
				idx = i
				break
			}
		}
		if idx >= 0 {
			all = all[idx+1:]
		} else {
			all = nil
		}
	}
	if len(all) > limit {
		all = all[:limit]
	}
	return model.IdentityGroupsResult{Items: all, Total: total}, nil
}

func (s *Service) accountCommonGroups(ctx context.Context, acc model.IdentityAccountProfile) ([]model.EntityGroupRef, error) {
	if acc.Kind == model.IdentityKindGroup {
		return nil, nil
	}
	groups, err := s.store.IdentityGroups(ctx, []string{acc.IdentityURI})
	if err != nil {
		return nil, err
	}
	refs := make([]model.EntityGroupRef, 0, len(groups))
	for _, grp := range groups {
		refs = append(refs, model.EntityGroupRef{ID: grp.GroupID, Name: grp.GroupName})
	}
	return refs, nil
}

func compareIdentityMessageItemDesc(a, b model.IdentityMessageItem) int {
	aT, bT := a.Time.UTC(), b.Time.UTC()
	if !aT.Equal(bT) {
		if aT.After(bT) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(string(b.ChannelID), string(a.ChannelID)); c != 0 {
		return c
	}
	if c := cmp.Compare(b.MessageID, a.MessageID); c != 0 {
		return c
	}
	return cmp.Compare(b.SessionID, a.SessionID)
}

func identityMessageStrictlyAfterDesc(item model.IdentityMessageItem, after model.IdentityMessageCursorKey) bool {
	mT, aT := item.Time.UTC(), after.Time.UTC()
	if !mT.Equal(aT) {
		return mT.Before(aT)
	}
	if c := cmp.Compare(string(item.ChannelID), string(after.ChannelID)); c != 0 {
		return c < 0
	}
	if c := cmp.Compare(item.MessageID, after.ID); c != 0 {
		return c < 0
	}
	return cmp.Compare(item.SessionID, after.SessionID) < 0
}

func recordDetailCoverage(
	channelID base.ChannelID,
	cov model.IdentityChannelCoverage,
	pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet map[base.ChannelID]bool,
) {
	if cov.IndexPending && pendingSet != nil {
		pendingSet[channelID] = true
	}
	if cov.Unbacked && unbackedSet != nil {
		unbackedSet[channelID] = true
	}
	if cov.Live && liveSet != nil {
		liveSet[channelID] = true
	}
	if cov.Unavailable && unavailableSet != nil {
		unavailableSet[channelID] = true
	}
	if cov.Incomplete && incompleteSet != nil {
		incompleteSet[channelID] = true
	}
}

func buildDetailCoverage(pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet map[base.ChannelID]bool) model.IdentityDetailCoverage {
	return model.IdentityDetailCoverage{
		IndexPending:        sortChannelSet(pendingSet),
		UnbackedChannels:    sortChannelSet(unbackedSet),
		LiveChannels:        sortChannelSet(liveSet),
		UnavailableChannels: sortChannelSet(unavailableSet),
		IncompleteChannels:  sortChannelSet(incompleteSet),
	}
}

// ListIdentityMessages merges cross-session messages for an identity across authorized local backups
// and online unbacked channels (DM and common group sessions up to 12 most recently active sessions with watermark pruning and senderID filtering)
// in strict descending 4-tuple order (time DESC, channel_id DESC, id DESC, session_id DESC) with zero writes on read.
func (s *Service) ListIdentityMessages(ctx context.Context, principal *auth.Principal, rawURI, rawScope, sessionKind, afterCursor string, limit int) (model.IdentityMessagesResult, error) {
	sessionKind = strings.TrimSpace(sessionKind)
	if sessionKind == "" {
		sessionKind = "all"
	}
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		validate: func() error {
			if sessionKind != "all" && sessionKind != "dm" && sessionKind != "group" {
				return errors.ErrInvalidArgument.New("sessionKind must be all, dm, or group")
			}
			if limit > 500 {
				return errors.ErrInvalidArgument.New("limit must be between 1 and 500")
			}
			return nil
		},
	})
	if err != nil {
		return model.IdentityMessagesResult{}, err
	}
	if limit <= 0 {
		limit = 30
	}

	canonical := subj.canonical
	scope := subj.scope
	visibleURIs := subj.scopeVisibleURIs
	memberHash := model.MemberSetHash(visibleURIs)
	visibleChannels := make(map[base.ChannelID]bool, len(visibleURIs))
	for _, u := range visibleURIs {
		if _, ref, parseErr := uri.NormalizeIdentityURI(u); parseErr == nil {
			visibleChannels[base.ChannelID(ref.ChannelID)] = true
		}
	}

	var afterKey *model.IdentityMessageCursorKey
	if afterCursor != "" {
		dec, err := model.DecodeIdentityMessageCursor(s.cursorSecret, afterCursor, canonical, scope, sessionKind, memberHash, visibleChannels)
		if err != nil {
			return model.IdentityMessagesResult{}, err
		}
		afterKey = &model.IdentityMessageCursorKey{
			Time:      time.UnixMicro(*dec.TimeUnixMicro).UTC(),
			ChannelID: dec.ChannelID,
			ID:        dec.ID,
			SessionID: dec.SessionID,
		}
	}

	if s.channels == nil {
		return model.IdentityMessagesResult{Items: []model.IdentityMessageItem{}}, nil
	}

	if vs := model.ViewScopeFromContext(ctx); vs != nil && vs.Kind == model.ViewScopeKindPlugin && !vs.HasPermission(model.PluginPermChannelsRead) {
		return model.IdentityMessagesResult{}, errors.ErrPermissionDenied.New("Plugin requires channels.read permission for identity messages")
	}
	accounts, err := s.store.IdentityAccountProfilesForViewer(ctx, visibleURIs, isFullPeopleAdmin(ctx, principal), subj.canRead)
	if err != nil {
		return model.IdentityMessagesResult{}, err
	}

	var merged []model.IdentityMessageItem
	pendingSet := make(map[base.ChannelID]bool)
	unbackedSet := make(map[base.ChannelID]bool)
	liveSet := make(map[base.ChannelID]bool)
	unavailableSet := make(map[base.ChannelID]bool)
	incompleteSet := make(map[base.ChannelID]bool)
	wantCommonGroups := sessionKind == "all" || sessionKind == "group"

	for _, acc := range accounts {
		var commonGroups []model.EntityGroupRef
		if wantCommonGroups && acc.Kind != model.IdentityKindGroup {
			commonGroups, err = s.accountCommonGroups(ctx, acc)
			if err != nil {
				return model.IdentityMessagesResult{}, err
			}
		}
		res, readErr := s.channels.IdentityMessages(ctx, model.IdentityMessagesRequest{
			ChannelID:    acc.ChannelID,
			ChannelType:  acc.ChannelType,
			IdentityURI:  acc.IdentityURI,
			Kind:         acc.Kind,
			SourceID:     acc.SourceID,
			Name:         acc.Name,
			SessionKind:  sessionKind,
			CommonGroups: commonGroups,
			After:        afterKey,
			Limit:        limit + 1,
		})
		if readErr != nil {
			return model.IdentityMessagesResult{}, readErr
		}
		recordDetailCoverage(acc.ChannelID, res.Coverage, pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet)
		merged = append(merged, res.Items...)
	}

	slices.SortFunc(merged, compareIdentityMessageItemDesc)

	type msgKey struct {
		ch  base.ChannelID
		sid string
		id  string
	}
	seen := make(map[msgKey]bool, len(merged))
	items := make([]model.IdentityMessageItem, 0, min(len(merged), limit))
	hasMore := false
	for _, m := range merged {
		if afterKey != nil && !identityMessageStrictlyAfterDesc(m, *afterKey) {
			continue
		}
		k := msgKey{m.ChannelID, m.SessionID, m.MessageID}
		if seen[k] {
			continue
		}
		seen[k] = true
		if len(items) >= limit {
			hasMore = true
			break
		}
		items = append(items, m)
	}

	out := model.IdentityMessagesResult{
		Items:        items,
		HasMoreAfter: hasMore,
		Coverage:     buildDetailCoverage(pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet),
	}
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		out.AfterCursor = model.EncodeIdentityMessageCursor(s.cursorSecret, canonical, scope, sessionKind, memberHash, last.Time, last.ChannelID, last.MessageID, last.SessionID)
	}
	return out, nil
}

// ListIdentitySessions lists sessions belonging to an identity purely read-only from indexed local backups
// and online filter-capable channels without writing activity updates.
func (s *Service) ListIdentitySessions(ctx context.Context, principal *auth.Principal, rawURI, rawScope string, limit int) (model.IdentitySessionsResult, error) {
	ctx, subj, err := s.loadAuthorizedSubject(ctx, principal, rawURI, rawScope, subjectLoadOpts{
		needAccounts: true,
		validate: func() error {
			if limit > 200 {
				return errors.ErrInvalidArgument.New("limit must be between 1 and 200")
			}
			return nil
		},
	})
	if err != nil {
		return model.IdentitySessionsResult{}, err
	}
	if limit <= 0 {
		limit = 20
	}
	accounts := subj.accounts

	type sessKey struct {
		ch  base.ChannelID
		sid string
	}
	indexByKey := make(map[sessKey]int)
	items := make([]model.IdentitySessionItem, 0)
	pendingSet := make(map[base.ChannelID]bool)
	unbackedSet := make(map[base.ChannelID]bool)
	liveSet := make(map[base.ChannelID]bool)
	unavailableSet := make(map[base.ChannelID]bool)
	incompleteSet := make(map[base.ChannelID]bool)

	if s.channels != nil {
		for _, acc := range accounts {
			res, readErr := s.channels.IdentitySessions(ctx, model.IdentitySessionsRequest{
				ChannelID:   acc.ChannelID,
				ChannelType: acc.ChannelType,
				IdentityURI: acc.IdentityURI,
				Kind:        acc.Kind,
				SourceID:    acc.SourceID,
				Name:        acc.Name,
				AvatarURL:   acc.AvatarURL,
				Limit:       limit,
			})
			if readErr != nil {
				return model.IdentitySessionsResult{}, readErr
			}
			recordDetailCoverage(acc.ChannelID, res.Coverage, pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet)
			for _, cand := range res.Items {
				k := sessKey{cand.ChannelID, cand.SessionID}
				if idx, exists := indexByKey[k]; exists {
					if shouldReplaceIdentitySession(items[idx], cand) {
						items[idx] = cand
					}
					continue
				}
				indexByKey[k] = len(items)
				items = append(items, cand)
			}
		}
	}

	slices.SortFunc(items, func(a, b model.IdentitySessionItem) int {
		aNull := a.LastMessageTime == nil || a.LastMessageTime.IsZero()
		bNull := b.LastMessageTime == nil || b.LastMessageTime.IsZero()
		if aNull != bNull {
			if aNull {
				return 1
			}
			return -1
		}
		if !aNull && !a.LastMessageTime.Equal(*b.LastMessageTime) {
			if a.LastMessageTime.After(*b.LastMessageTime) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(string(a.ChannelID), string(b.ChannelID)); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	if len(items) > limit {
		items = items[:limit]
	}

	return model.IdentitySessionsResult{
		Items:    items,
		Coverage: buildDetailCoverage(pendingSet, unbackedSet, liveSet, unavailableSet, incompleteSet),
	}, nil
}
