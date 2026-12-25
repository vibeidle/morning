package http

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initIdentityRouter(api *gin.RouterGroup) {
	identities := api.Group("/identities", s.requireEntities)
	identities.GET("/labels", s.handleIdentityLabels)
	identities.PUT("/note", s.handleUpdateIdentityNote)
	identities.POST("/annotate", s.handleAnnotateIdentities)
	identities.POST("/relations", s.handleCreateIdentityRelation)
	identities.DELETE("/relations/:relationID", s.handleDeleteIdentityRelation)
}

func (s *Service) requireEntities(c *gin.Context) {
	if s.entities == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

func localTimePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.Local()
	return &v
}

func profileOverridesResp(v *model.ProfileOverrides) *ProfileOverridesResp {
	if v == nil || v.Empty() {
		return nil
	}
	return &ProfileOverridesResp{
		Remark:            v.Remark,
		Gender:            v.Gender,
		Phones:            v.Phones,
		Emails:            v.Emails,
		Company:           v.Company,
		Department:        v.Department,
		Job:               v.Job,
		Country:           v.Country,
		Province:          v.Province,
		City:              v.City,
		Signature:         v.Signature,
		RemarkDescription: v.RemarkDescription,
	}
}

func profileOverridesPatchModel(in *ProfileOverridesPatchReq) *model.ProfileOverridesPatch {
	if in == nil {
		return nil
	}
	return &model.ProfileOverridesPatch{
		Remark:            in.Remark,
		Gender:            in.Gender,
		Phones:            in.Phones,
		Emails:            in.Emails,
		Company:           in.Company,
		Department:        in.Department,
		Job:               in.Job,
		Country:           in.Country,
		Province:          in.Province,
		City:              in.City,
		Signature:         in.Signature,
		RemarkDescription: in.RemarkDescription,
	}
}

func identityDetailResponse(row model.IdentityDetails) IdentityDetailResp {
	out := IdentityDetailResp{
		IdentityURI:       row.IdentityURI,
		Name:              row.Name,
		Kind:              row.Kind,
		ChannelID:         string(row.ChannelID),
		ChannelName:       row.ChannelName,
		SourceID:          row.SourceID,
		AvatarURL:         row.AvatarURL,
		Summary:           row.Summary,
		Note:              row.Note,
		NoteSource:        row.NoteSource,
		NoteUpdatedAt:     localTimePtr(row.NoteUpdatedAt),
		Pinned:            row.Pinned,
		PinnedAt:          localTimePtr(row.PinnedAt),
		ProfileOverrides:  profileOverridesResp(row.ProfileOverrides),
		Labels:            row.Labels,
		RefCount:          row.RefCount,
		LastActivityAt:    localTimePtr(row.LastActivityAt),
		Orphaned:          row.Orphaned,
		ArchiveReason:     row.ArchiveReason,
		ChannelRemote:     row.ChannelRemote,
		OriginMorningName: row.OriginMorningName,
		ChannelOnline:     row.ChannelOnline,
		ConnectionState:   row.ConnectionState,
		HistoryReadable:   row.HistoryReadable,
		FirstSeen:         localTimePtr(row.FirstSeen),
		UpdatedAt:         localTimePtr(row.UpdatedAt),
	}
	if row.Kind == model.IdentityKindGroup {
		out.GroupID = row.SourceID
	} else {
		out.ContactID = row.SourceID
	}
	return out
}

func detailCoverageResp(c model.IdentityDetailCoverage) IdentityDetailCoverageResp {
	toStrings := func(ids []base.ChannelID) []string {
		if len(ids) == 0 {
			return nil
		}
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = string(id)
		}
		return out
	}
	return IdentityDetailCoverageResp{
		IndexPending:        toStrings(c.IndexPending),
		UnbackedChannels:    toStrings(c.UnbackedChannels),
		LiveChannels:        toStrings(c.LiveChannels),
		UnavailableChannels: toStrings(c.UnavailableChannels),
		IncompleteChannels:  toStrings(c.IncompleteChannels),
	}
}

func detailPersonResp(v *model.PersonView, isAdmin bool) *IdentityDetailPersonResp {
	if v == nil {
		return nil
	}
	accounts := make([]PersonAccountResp, 0, len(v.Accounts))
	for _, acc := range v.Accounts {
		item := personAccountResp(acc)
		if !isAdmin {
			item.AddedAt = nil
		}
		accounts = append(accounts, item)
	}
	out := &IdentityDetailPersonResp{
		PersonID:     string(v.ID),
		DisplayName:  v.DisplayName,
		AccountCount: len(accounts),
		Accounts:     accounts,
	}
	if isAdmin {
		out.ID = string(v.ID)
		out.Note = v.Note
		out.CreatedAt = localTimePtr(&v.CreatedAt)
		out.UpdatedAt = localTimePtr(&v.UpdatedAt)
	}
	return out
}

func richDetailResponse(row model.IdentityRichDetail) IdentityDetailResp {
	resp := identityDetailResponse(row.Details)
	resp.Scope = row.Scope
	resp.Person = detailPersonResp(row.Person, row.IsAdmin)
	if len(row.Accounts) > 0 {
		resp.Accounts = make([]IdentityAccountProfileResp, 0, len(row.Accounts))
		for _, a := range row.Accounts {
			resp.Accounts = append(resp.Accounts, IdentityAccountProfileResp{
				IdentityURI:       a.IdentityURI,
				ChannelID:         string(a.ChannelID),
				ChannelType:       a.ChannelType,
				ChannelName:       a.ChannelName,
				Kind:              a.Kind,
				SourceID:          a.SourceID,
				Name:              a.Name,
				NickName:          a.NickName,
				Remark:            a.Remark,
				AvatarURL:         a.AvatarURL,
				Gender:            a.Gender,
				Phones:            a.Phones,
				Emails:            a.Emails,
				Company:           a.Company,
				Department:        a.Department,
				Job:               a.Job,
				Country:           a.Country,
				Province:          a.Province,
				City:              a.City,
				Signature:         a.Signature,
				RemarkDescription: a.RemarkDescription,
				Alias:             a.Alias,
				EnterpriseName:    a.EnterpriseName,
				Labels:            a.Labels,
				IsFriend:          a.IsFriend,
				Orphaned:          a.Orphaned,
				Pinned:            a.Pinned,
				PinnedAt:          localTimePtr(a.PinnedAt),
				LastActivityAt:    localTimePtr(a.LastActivityAt),
				OverriddenFields:  a.OverriddenFields,
				SourceValues: ProfileOverridesResp{
					Remark:            a.SourceValues.Remark,
					Gender:            a.SourceValues.Gender,
					Phones:            a.SourceValues.Phones,
					Emails:            a.SourceValues.Emails,
					Company:           a.SourceValues.Company,
					Department:        a.SourceValues.Department,
					Job:               a.SourceValues.Job,
					Country:           a.SourceValues.Country,
					Province:          a.SourceValues.Province,
					City:              a.SourceValues.City,
					Signature:         a.SourceValues.Signature,
					RemarkDescription: a.SourceValues.RemarkDescription,
				},
				ProfileOverrides: profileOverridesResp(a.ProfileOverrides),
			})
		}
	}
	if row.AggregatedProfile != nil {
		ap := row.AggregatedProfile
		resp.AggregatedProfile = &IdentityAggregatedProfileResp{
			Gender:            ap.Gender,
			Phones:            ap.Phones,
			Emails:            ap.Emails,
			Company:           ap.Company,
			Department:        ap.Department,
			Job:               ap.Job,
			Country:           ap.Country,
			Province:          ap.Province,
			City:              ap.City,
			Signature:         ap.Signature,
			Remark:            ap.Remark,
			RemarkDescription: ap.RemarkDescription,
			Aliases:           ap.Aliases,
			EnterpriseNames:   ap.EnterpriseNames,
		}
	}
	if row.GroupProfile != nil {
		gp := row.GroupProfile
		resp.GroupProfile = &IdentityGroupProfileResp{
			OwnerID:                 gp.OwnerID,
			OwnerName:               gp.OwnerName,
			OwnerURI:                gp.OwnerURI,
			MemberCount:             gp.MemberCount,
			Announcement:            gp.Announcement,
			AnnouncementEditor:      gp.AnnouncementEditor,
			AnnouncementPublishTime: localTimePtr(gp.AnnouncementPublishTime),
			Remark:                  gp.Remark,
		}
	}
	resp.Stats = &IdentityDetailStatsResp{
		MessageCount30d:        row.Stats.MessageCount30d,
		MessageCount30dApprox:  row.Stats.MessageCount30dApprox,
		MessageCount30dPending: row.Stats.MessageCount30dPending,
		LastActivityAt:         localTimePtr(row.Stats.LastActivityAt),
		GroupCount:             row.Stats.GroupCount,
		RefCount:               row.Stats.RefCount,
		RelationCount:          row.Stats.RelationCount,
	}
	if len(row.PendingSuggestions) > 0 {
		resp.PendingSuggestions = make([]PersonMergeSuggestionResp, 0, len(row.PendingSuggestions))
		for _, item := range row.PendingSuggestions {
			accs := make([]PersonAccountResp, 0, len(item.Accounts))
			for _, acc := range item.Accounts {
				accs = append(accs, personAccountResp(acc))
			}
			resp.PendingSuggestions = append(resp.PendingSuggestions, PersonMergeSuggestionResp{
				Confidence:     item.Confidence,
				Reason:         item.Reason,
				MatchedValue:   item.MatchedValue,
				TargetPersonID: string(item.TargetPersonID),
				Accounts:       accs,
			})
		}
	}
	if len(row.DismissedPairs) > 0 {
		resp.DismissedPairs = make([]PersonExclusionResp, 0, len(row.DismissedPairs))
		for _, ex := range row.DismissedPairs {
			resp.DismissedPairs = append(resp.DismissedPairs, PersonExclusionResp{
				URIA:        ex.URIA,
				URIB:        ex.URIB,
				Reason:      ex.Reason,
				DismissedBy: ex.DismissedBy,
				CreatedAt:   ex.CreatedAt.Local(),
			})
		}
	}
	cov := detailCoverageResp(row.Coverage)
	if len(cov.IndexPending) > 0 || len(cov.UnbackedChannels) > 0 || len(cov.LiveChannels) > 0 || len(cov.UnavailableChannels) > 0 || len(cov.IncompleteChannels) > 0 {
		resp.Coverage = &cov
	}
	return resp
}

// handleIdentityDetail gets rich aggregated details for a deterministic identity URI.
//
//	@Summary		Get identity detail
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403; unauthorized channels return 404). Returns complete multi-account profile data, aggregated profile, group profile (with full announcement), 5 overview metrics, and coverage disclosure. Non-administrators receive a strict field allowlist omitting notes, generic firstSeen/updatedAt, merge suggestions, and global Person metadata. Never writes on read.
//	@ID				getIdentityDetail
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Success		200		{object}	SuccessResp[IdentityDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/detail [get]
func (s *Service) handleIdentityDetail(c *gin.Context) {
	var q IdentityDetailQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	principal := auth.FromContext(c.Request.Context())
	row, err := s.entities.GetRichDetail(c.Request.Context(), principal, q.URI, q.Scope)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if meta, ok := s.channelSourceMeta(c.Request.Context(), []base.ChannelID{row.Details.ChannelID})[row.Details.ChannelID]; ok && meta.known {
		row.Details.ChannelOnline = meta.online
		row.Details.ConnectionState = meta.connectionState
		row.Details.HistoryReadable = meta.historyReadable
	}
	basehttp.Success(c, richDetailResponse(row))
}

// handleIdentityStats computes lightweight asynchronous 30-day message stats for an identity purely read-only.
//
//	@Summary		Get identity stats
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403; unauthorized channels return 404). Computes 30-day message count across authorized local backups and online unbacked channels purely read-only (zero tool_calls or business DB writes).
//	@ID				getIdentityStats
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Success		200		{object}	SuccessResp[IdentityStatsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/stats [get]
func (s *Service) handleIdentityStats(c *gin.Context) {
	var q IdentityDetailQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.GetIdentityStats(c.Request.Context(), principal, q.URI, q.Scope)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, IdentityStatsResp{
		MessageCount30d:       res.MessageCount30d,
		MessageCount30dApprox: res.MessageCount30dApprox,
		Coverage:              detailCoverageResp(res.Coverage),
	})
}

// handleIdentityGroups lists groups containing a contact identity (or its visible linked accounts for scope=all).
//
//	@Summary		List identity groups
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403). Lists groups containing this contact (including group-member strangers) with role, group nickname, member count, and last activity time. Never writes on read.
//	@ID				listIdentityGroups
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Param			after	query		string	false	"Return groups after this groupURI"				maxlength(8192)
//	@Param			limit	query		int		false	"Maximum number of items to return"				default(100)	minimum(1)	maximum(500)
//	@Success		200		{object}	SuccessResp[IdentityGroupsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/groups [get]
func (s *Service) handleIdentityGroups(c *gin.Context) {
	uriVal := c.Query("uri")
	if uriVal == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("uri is required"))
		return
	}
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 500 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 500"))
			return
		}
		limit = v
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.ListIdentityGroups(c.Request.Context(), principal, uriVal, c.Query("scope"), c.Query("after"), limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentityGroupItemResp, 0, len(res.Items))
	for _, g := range res.Items {
		items = append(items, IdentityGroupItemResp{
			GroupURI:       g.GroupURI,
			ChannelID:      string(g.ChannelID),
			ChannelType:    g.ChannelType,
			GroupID:        g.GroupID,
			GroupName:      g.GroupName,
			AvatarURL:      g.AvatarURL,
			Role:           g.Role,
			MemberNickName: g.MemberNickName,
			MemberCount:    g.MemberCount,
			LastActivityAt: localTimePtr(g.LastActivityAt),
			ViaAccountURI:  g.ViaAccountURI,
		})
	}
	basehttp.Success(c, IdentityGroupsResp{Items: items, Total: res.Total})
}

// handleIdentityMessages merges cross-session messages for an identity from local backups and online unbacked channels without writes.
//
//	@Summary		List identity messages
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403). Reads backed-up messages across direct and/or group sessions in descending time order using read-only backup handles (zero DDL), and falls back read-only to online unbacked channels (DM sessions plus up to 8 most recently active groups filtered by senderID, zero tool_calls writes). Discloses pending backup indexes, offline unbacked channels, live online reads, unavailable channels, and incomplete fan-out/pagination in coverage.
//	@ID				listIdentityMessages
//	@Tags			Entity
//	@Produce		json
//	@Param			uri			query		string	true	"Deterministic identity URI"
//	@Param			scope		query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Param			sessionKind	query		string	false	"Session kind filter: all (default), dm, group"	Enums(all,dm,group)
//	@Param			after		query		string	false	"Opaque cursor from a previous page"			maxlength(8192)
//	@Param			limit		query		int		false	"Maximum number of items to return"				default(30)	minimum(1)	maximum(500)
//	@Success		200			{object}	SuccessResp[IdentityMessagesResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Permission denied"
//	@Failure		404			{object}	basehttp.Response	"Object not found"
//	@Failure		default		{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/messages [get]
func (s *Service) handleIdentityMessages(c *gin.Context) {
	uriVal := c.Query("uri")
	if uriVal == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("uri is required"))
		return
	}
	limit := 30
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 500 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 500"))
			return
		}
		limit = v
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.ListIdentityMessages(c.Request.Context(), principal, uriVal, c.Query("scope"), c.Query("sessionKind"), c.Query("after"), limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentityMessageItemResp, 0, len(res.Items))
	for _, m := range res.Items {
		items = append(items, IdentityMessageItemResp{
			MessageURI:    m.MessageURI,
			ChannelID:     string(m.ChannelID),
			ChannelType:   m.ChannelType,
			SessionID:     m.SessionID,
			SessionName:   m.SessionName,
			SessionKind:   m.SessionKind,
			MessageID:     m.MessageID,
			SenderID:      m.SenderID,
			SenderName:    m.SenderName,
			IsSelf:        m.IsSelf,
			Time:          m.Time.Local(),
			Type:          m.Type,
			Content:       m.Content,
			SubsessionID:  m.SubsessionID,
			ViaAccountURI: m.ViaAccountURI,
			HasMedia:      m.HasMedia,
		})
	}
	basehttp.Success(c, IdentityMessagesResp{
		Items:        items,
		HasMoreAfter: res.HasMoreAfter,
		AfterCursor:  res.AfterCursor,
		Coverage:     detailCoverageResp(res.Coverage),
	})
}

// handleIdentitySessions lists sessions belonging to an identity purely read-only.
//
//	@Summary		List identity sessions
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403). Lists direct or group sessions belonging to the identity purely read-only from indexed local backups and online channels without writing activity updates.
//	@ID				listIdentitySessions
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Param			limit	query		int		false	"Maximum number of items to return"				default(20)	minimum(1)	maximum(200)
//	@Success		200		{object}	SuccessResp[IdentitySessionsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/sessions [get]
func (s *Service) handleIdentitySessions(c *gin.Context) {
	uriVal := c.Query("uri")
	if uriVal == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("uri is required"))
		return
	}
	limit := 20
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
			return
		}
		limit = v
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.ListIdentitySessions(c.Request.Context(), principal, uriVal, c.Query("scope"), limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentitySessionItemResp, 0, len(res.Items))
	for _, sItem := range res.Items {
		items = append(items, IdentitySessionItemResp{
			SessionURI:      sItem.SessionURI,
			ChannelID:       string(sItem.ChannelID),
			ChannelType:     sItem.ChannelType,
			SessionID:       sItem.SessionID,
			Name:            sItem.Name,
			AvatarURL:       sItem.AvatarURL,
			Kind:            sItem.Kind,
			LastMessageTime: localTimePtr(sItem.LastMessageTime),
			Content:         sItem.Content,
			FromBackup:      sItem.FromBackup,
			ViaAccountURI:   sItem.ViaAccountURI,
		})
	}
	basehttp.Success(c, IdentitySessionsResp{
		Items:    items,
		Coverage: detailCoverageResp(res.Coverage),
	})
}

// handleUpdateIdentityNote upserts the administrator-maintained human note on an identity.
//
//	@Summary		Update identity note
//	@Description	Administrator only. Create or update the identity observation row with a human-authored summary note; explicit null note is rejected.
//	@ID				updateIdentityNote
//	@Tags			Entity
//	@Produce		json
//	@Accept			json
//	@Param			body	body		UpdateIdentityNoteReq	true	"Identity note update"
//	@Success		200		{object}	SuccessResp[IdentityDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/note [put]
func (s *Service) handleUpdateIdentityNote(c *gin.Context) {
	var in UpdateIdentityNoteReq
	if !readConfigJSON(c, &in) {
		return
	}
	if in.URI == "" || in.Note == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide uri and note"))
		return
	}
	row, err := s.entities.UpdateNote(c.Request.Context(), in.URI, *in.Note)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := identityDetailResponse(row)
	principal := auth.FromContext(c.Request.Context())
	if person, pErr := s.entities.PersonForIdentity(c.Request.Context(), principal, row.IdentityURI); pErr == nil && person != nil {
		resp.Person = detailPersonResp(person, principal == nil || principal.IsAdmin())
	}
	basehttp.Success(c, resp)
}

// handleAnnotateIdentities updates note and/or organizational labels on one or more identities.
//
//	@Summary		Annotate identities
//	@Description	Administrator only. Update summary note and/or add/remove organizational labels on one (uri) or up to 200 (uris) deterministic identity URIs. Omitting note leaves existing notes untouched and never creates identities rows when only labels change.
//	@ID				annotateIdentities
//	@Tags			Entity
//	@Produce		json
//	@Accept			json
//	@Param			body	body		AnnotateIdentitiesReq	true	"Identity annotation update"
//	@Success		200		{object}	SuccessResp[AnnotateIdentitiesResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/annotate [post]
func (s *Service) handleAnnotateIdentities(c *gin.Context) {
	var in AnnotateIdentitiesReq
	if !readConfigJSON(c, &in) {
		return
	}
	if in.URI != "" && len(in.URIs) > 0 {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide either uri or uris, not both"))
		return
	}
	var targets []string
	if in.URI != "" {
		targets = []string{in.URI}
	} else if len(in.URIs) > 0 {
		targets = in.URIs
	} else {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide uri or uris"))
		return
	}
	input := model.IdentityAnnotateInput{
		URIs:             targets,
		Scope:            in.Scope,
		Note:             in.Note,
		AddLabels:        in.AddLabels,
		RemoveLabels:     in.RemoveLabels,
		Pinned:           in.Pinned,
		ProfileOverrides: profileOverridesPatchModel(in.ProfileOverrides),
		Source:           model.IdentityNoteSourceHuman,
	}
	if !input.HasEffectiveMutation() {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Provide at least one of note, addLabels, removeLabels, pinned, or profileOverrides"))
		return
	}
	res, err := s.entities.AnnotateWithResult(c.Request.Context(), input)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	principal := auth.FromContext(c.Request.Context())
	items := make([]IdentityDetailResp, 0, len(res.Details))
	for _, row := range res.Details {
		resp := identityDetailResponse(row)
		if person, pErr := s.entities.PersonForIdentity(c.Request.Context(), principal, row.IdentityURI); pErr == nil && person != nil {
			resp.Person = detailPersonResp(person, principal == nil || principal.IsAdmin())
		}
		items = append(items, resp)
	}
	basehttp.Success(c, AnnotateIdentitiesResp{Items: items, WrittenURIs: res.WrittenURIs})
}

// handleIdentityLabels lists distinct organizational labels and counts visible to the caller.
//
//	@Summary		List identity labels
//	@Description	Administrator only. List distinct organizational labels with counts across identities.
//	@ID				listIdentityLabels
//	@Tags			Entity
//	@Produce		json
//	@Success		200		{object}	SuccessResp[IdentityLabelsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/labels [get]
func (s *Service) handleIdentityLabels(c *gin.Context) {
	principal := auth.FromContext(c.Request.Context())
	rows, err := s.entities.ListLabels(c.Request.Context(), principal)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentityLabelItemResp, 0, len(rows))
	for _, r := range rows {
		items = append(items, IdentityLabelItemResp{Label: r.Label, Count: r.Count})
	}
	basehttp.Success(c, IdentityLabelsResp{Items: items})
}

// handleIdentityReferences lists Library documents and table rows referencing an identity URI.
//
//	@Summary		List identity references
//	@Description	Requires administrator authority or an API key with workspaceRead and read access to the URI's Channel (instance links are denied). Unauthorized Channels return 404 to avoid disclosing existence. Authorizes directly from the parsed identity URI without requiring a persisted identities row. List Library documents and table rows referencing this identity, paginated stably by (nodeID, fieldID, rowID). When includePerson=true and the identity belongs to a Person, aggregates references across all caller-authorized linked accounts of that Person.
//	@ID				listIdentityReferences
//	@Tags			Entity
//	@Produce		json
//	@Param			uri				query		string	true	"Deterministic identity URI"
//	@Param			includePerson	query		bool	false	"Aggregate references across all caller-authorized accounts linked to the same Person"
//	@Param			after			query		string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query		string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query		int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Success		200				{object}	SuccessResp[IdentityReferencesResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Permission denied"
//	@Failure		404				{object}	basehttp.Response	"Object not found"
//	@Failure		default			{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/references [get]
func (s *Service) handleIdentityReferences(c *gin.Context) {
	if s.workspace == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	var q IdentityReferencesQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	canonical, _, err := uri.NormalizeIdentityURI(q.URI)
	if err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New(err.Error()))
		return
	}
	page, ok := parseListPage(c, model.ValidIdentityRefPosition)
	if !ok {
		return
	}
	targetURIs := []string{canonical}
	if q.IncludePerson && s.entities != nil {
		principal := auth.FromContext(c.Request.Context())
		if person, pErr := s.entities.PersonForIdentity(c.Request.Context(), principal, canonical); pErr == nil && person != nil {
			for _, acc := range person.Accounts {
				if acc.IdentityURI != canonical {
					targetURIs = append(targetURIs, acc.IdentityURI)
				}
			}
		}
	}
	rows, pagination, err := readList(c, page, func(p model.Page) ([]model.IdentityReference, error) {
		if len(targetURIs) == 1 {
			return s.workspace.IdentityReferences(c.Request.Context(), canonical, p)
		}
		return s.workspace.IdentityReferencesMany(c.Request.Context(), targetURIs, p)
	}, func(v model.IdentityReference) string {
		return model.IdentityRefPosition(v.NodeID, v.FieldID, v.RowID)
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentityReferenceResp, 0, len(rows))
	for _, row := range rows {
		var previews []IdentityReferencePreviewFieldResp
		if len(row.PreviewFields) > 0 {
			previews = make([]IdentityReferencePreviewFieldResp, 0, len(row.PreviewFields))
			for _, pf := range row.PreviewFields {
				previews = append(previews, IdentityReferencePreviewFieldResp{
					Name:        pf.Name,
					Kind:        pf.Kind,
					Value:       pf.Value,
					OptionColor: pf.OptionColor,
				})
			}
		}
		items = append(items, IdentityReferenceResp{
			Kind:             row.Kind,
			NodeID:           string(row.NodeID),
			Path:             row.Path,
			Title:            row.Title,
			FieldID:          string(row.FieldID),
			FieldName:        row.FieldName,
			FieldNames:       row.FieldNames,
			RowID:            string(row.RowID),
			RowTitle:         row.RowTitle,
			SourceMessageURI: row.SourceMessageURI,
			PreviewFields:    previews,
			Reference:        row.Reference,
		})
	}
	basehttp.Success(c, IdentityReferencesResp{Pagination: pagination, Items: items})
}

func contentCoverageResp(c model.IdentityContentCoverage) IdentityContentCoverageResp {
	toStrings := func(ids []base.ChannelID) []string {
		if len(ids) == 0 {
			return nil
		}
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = string(id)
		}
		return out
	}
	return IdentityContentCoverageResp{
		IndexPending:           toStrings(c.IndexPending),
		UnbackedChannels:       toStrings(c.UnbackedChannels),
		UnknownSessionBindings: toStrings(c.UnknownSessionBindings),
	}
}

// handleIdentityContent aggregates cross-module content linked to an identity across up to 6 sources.
//
//	@Summary		List identity related content
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403; unauthorized channels return 404). Aggregates deduplicated related content across documents, table rows (requires workspaceRead), built-in chats (admin only), live runs (admin only), automations (admin only), and backed-up files. Authorization and redaction projections run before keyword filtering and pagination. Never writes on read.
//	@ID				listIdentityContent
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Param			kind	query		string	false	"Content category filter"						Enums(all,document,table_row,chat,run,automation,file)
//	@Param			keyword	query		string	false	"Case-insensitive keyword matched only against authorized visible text"
//	@Param			after	query		string	false	"Opaque cursor from a previous page"	maxlength(8192)
//	@Param			limit	query		int		false	"Maximum number of items to return"		default(30)	minimum(1)	maximum(200)
//	@Success		200		{object}	SuccessResp[IdentityContentResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/content [get]
func (s *Service) handleIdentityContent(c *gin.Context) {
	uriVal := c.Query("uri")
	if uriVal == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("uri is required"))
		return
	}
	limit := 30
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
			return
		}
		limit = v
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.ListIdentityContent(c.Request.Context(), principal, model.IdentityContentQuery{
		URI:     uriVal,
		Scope:   c.Query("scope"),
		Kind:    c.Query("kind"),
		Keyword: c.Query("keyword"),
		After:   c.Query("after"),
		Limit:   limit,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]IdentityContentItemResp, 0, len(res.Items))
	for _, it := range res.Items {
		var previews []IdentityReferencePreviewFieldResp
		if len(it.PreviewFields) > 0 {
			previews = make([]IdentityReferencePreviewFieldResp, 0, len(it.PreviewFields))
			for _, pf := range it.PreviewFields {
				previews = append(previews, IdentityReferencePreviewFieldResp{
					Name:        pf.Name,
					Kind:        pf.Kind,
					Value:       pf.Value,
					OptionColor: pf.OptionColor,
				})
			}
		}
		via := it.ViaAccountURIs
		if via == nil {
			via = []string{}
		}
		items = append(items, IdentityContentItemResp{
			Kind:              it.Kind,
			ResourceKey:       it.ResourceKey,
			Title:             it.Title,
			Subtitle:          it.Subtitle,
			Summary:           it.Summary,
			UpdatedAt:         it.UpdatedAt.Local(),
			ViaAccountURIs:    via,
			NodeID:            string(it.NodeID),
			Path:              it.Path,
			RowID:             string(it.RowID),
			FieldNames:        it.FieldNames,
			PreviewFields:     previews,
			SourceMessageURI:  it.SourceMessageURI,
			ChatSessionID:     it.ChatSessionID,
			RunID:             string(it.RunID),
			RunStatus:         it.RunStatus,
			AutomationID:      string(it.AutomationID),
			AutomationTrigger: it.AutomationTrigger,
			AutomationEnabled: it.AutomationEnabled,
			FileURL:           it.FileURL,
			FileName:          it.FileName,
			FileMIMEType:      it.FileMIMEType,
			FileSize:          it.FileSize,
			ChannelID:         string(it.ChannelID),
			Reference:         it.Reference,
		})
	}
	basehttp.Success(c, IdentityContentResp{
		Scope: res.Scope,
		Items: items,
		Counts: IdentityContentCountsResp{
			All:        res.Counts.All,
			Document:   res.Counts.Document,
			TableRow:   res.Counts.TableRow,
			Chat:       res.Counts.Chat,
			Run:        res.Counts.Run,
			Automation: res.Counts.Automation,
			File:       res.Counts.File,
		},
		UnscopedCount: res.UnscopedCount,
		HasMoreAfter:  res.HasMoreAfter,
		AfterCursor:   res.AfterCursor,
		Coverage:      contentCoverageResp(res.Coverage),
	})
}

// handleIdentityRelations lists visible bidirectional relations for an identity.
//
//	@Summary		List identity relations
//	@Description	Requires administrator authority or an API key with read access to the URI's Channel (instance links are rejected with 403; unauthorized channels return 404). Authorizes both raw endpoints of every edge before self-loop exclusion, peer folding, deduplication, and counting. Non-administrators omit relation notes and see only peer metadata derived from visible accounts. Never writes on read.
//	@ID				listIdentityRelations
//	@Tags			Entity
//	@Produce		json
//	@Param			uri		query		string	true	"Deterministic identity URI"
//	@Param			scope	query		string	false	"Perspective scope: all (default) or account"	Enums(all,account)
//	@Success		200		{object}	SuccessResp[IdentityRelationsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		404		{object}	basehttp.Response	"Object not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/relations [get]
func (s *Service) handleIdentityRelations(c *gin.Context) {
	uriVal := c.Query("uri")
	if uriVal == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("uri is required"))
		return
	}
	principal := auth.FromContext(c.Request.Context())
	res, err := s.entities.ListRelations(c.Request.Context(), principal, uriVal, c.Query("scope"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]EntityRelationItemResp, 0, len(res.Items))
	for _, r := range res.Items {
		ids := make([]string, len(r.RelationIDs))
		for i, id := range r.RelationIDs {
			ids[i] = string(id)
		}
		items = append(items, EntityRelationItemResp{
			RelationIDs:  ids,
			Category:     r.Category,
			Direction:    r.Direction,
			Label:        r.Label,
			ReverseLabel: r.ReverseLabel,
			Note:         r.Note,
			CreatedBy:    r.CreatedBy,
			CreatedAt:    r.CreatedAt.Local(),
			UpdatedAt:    r.UpdatedAt.Local(),
			Peer: EntityRelationPeerResp{
				IdentityURI:  r.Peer.IdentityURI,
				PersonID:     string(r.Peer.PersonID),
				Kind:         r.Peer.Kind,
				ChannelID:    string(r.Peer.ChannelID),
				ChannelType:  r.Peer.ChannelType,
				SourceID:     r.Peer.SourceID,
				Name:         r.Peer.Name,
				AvatarURL:    r.Peer.AvatarURL,
				AccountCount: r.Peer.AccountCount,
			},
			ViaAccountURI: r.ViaAccountURI,
		})
	}
	basehttp.Success(c, IdentityRelationsResp{
		Scope: res.Scope,
		Items: items,
		Total: res.Total,
	})
}

// handleCreateIdentityRelation creates one lightweight bidirectional relation between two distinct identities.
//
//	@Summary		Create identity relation
//	@Description	Administrator only. Creates a normalized bidirectional relation between two distinct identities (rejecting same identity or two accounts belonging to the same Person with 400).
//	@ID				createIdentityRelation
//	@Tags			Entity
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CreateIdentityRelationReq	true	"Entity relation creation input"
//	@Success		200		{object}	SuccessResp[EntityRelationResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		409		{object}	basehttp.Response	"Relation already exists"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/relations [post]
func (s *Service) handleCreateIdentityRelation(c *gin.Context) {
	var in CreateIdentityRelationReq
	if !readConfigJSON(c, &in) {
		return
	}
	row, err := s.entities.CreateRelation(c.Request.Context(), model.EntityRelationCreateInput{
		SourceURI:    in.SourceURI,
		TargetURI:    in.TargetURI,
		Category:     in.Category,
		ForwardLabel: in.ForwardLabel,
		ReverseLabel: in.ReverseLabel,
		Note:         in.Note,
		CreatedBy:    model.IdentityNoteSourceHuman,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, EntityRelationResp{
		ID:           string(row.ID),
		SourceURI:    row.SourceURI,
		TargetURI:    row.TargetURI,
		Category:     row.Category,
		ForwardLabel: row.ForwardLabel,
		ReverseLabel: row.ReverseLabel,
		Note:         row.Note,
		CreatedBy:    row.CreatedBy,
		CreatedAt:    row.CreatedAt.Local(),
		UpdatedAt:    row.UpdatedAt.Local(),
	})
}

// handleDeleteIdentityRelation deletes one persisted bidirectional entity relation by ID.
//
//	@Summary		Delete identity relation
//	@Description	Administrator only. Deletes a persisted bidirectional entity relation by its rel_ ID.
//	@ID				deleteIdentityRelation
//	@Tags			Entity
//	@Produce		json
//	@Param			relationID	path		string	true	"Relation ID (rel_ prefix)"
//	@Success		200			{object}	basehttp.Response
//	@Failure		400			{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Permission denied"
//	@Failure		404			{object}	basehttp.Response	"Relation not found"
//	@Failure		default		{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/relations/{relationID} [delete]
func (s *Service) handleDeleteIdentityRelation(c *gin.Context) {
	relID := base.RelationID(c.Param("relationID"))
	if err := relID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	if err := s.entities.DeleteRelation(c.Request.Context(), relID); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}
