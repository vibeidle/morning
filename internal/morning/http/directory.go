package http

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleDirectory lists people and groups across readable Channels with ranking, pinyin search, and optional person collapse.
//
//	@Summary		List cross-channel directory
//	@Description	Query deduplicated contacts, groups, group members, and valued orphaned identities across local Channels readable by the caller (reusing CanReadChannel), ordered by the selected sort mode and all-ASC keyset pagination. Supports full pinyin and pinyin initials search with match provenance, unified labels, and optional same-person collapsing (collapsePersons=true; defaults to false for legacy pickers). Administrators also match and receive notePreview; non-administrators never match or receive notes. Instance links are rejected with 403. Authorized remote Channels without local directory tables are disclosed in coverage.excludedChannels.
//	@ID				listDirectory
//	@Tags			Entity
//	@Produce		json
//	@Param			kind			query		string		false	"Entry kind filter"	Enums(contact,group)
//	@Param			channelID		query		string		false	"Optional Channel ID filter"
//	@Param			morningID		query		string		false	"Optional owning Morning instance ID filter"
//	@Param			archiveReason	query		string		false	"Optional archive reason filter"																Enums(source_missing,channel_disabled,channel_removed)
//	@Param			keyword			query		string		false	"Substring, full pinyin, or initials matching name/remark/aliases (and note for admins only)"	maxlength(4096)
//	@Param			labels			query		[]string	false	"Filter to entries carrying all specified labels (repeatable)"									collectionFormat(multi)
//	@Param			includeMembers	query		boolean		false	"Include zero-value non-contact group members when keyword is empty"
//	@Param			strangersOnly	query		boolean		false	"Filter strictly to active non-friend contacts"
//	@Param			friendsOnly		query		boolean		false	"Filter strictly to active friend contacts"
//	@Param			recorded		query		boolean		false	"Filter to entries with persisted value (note, labels, Library references, pinned, or direct session activity)"
//	@Param			archived		query		boolean		false	"Filter strictly to archived/orphaned entries with retained value"
//	@Param			pinned			query		boolean		false	"Filter strictly to pinned entries"
//	@Param			collapsePersons	query		boolean		false	"Collapse linked accounts of the same Person into one row (default false)"
//	@Param			sort			query		string		false	"Sort order"																						Enums(default,activity,refs,name)
//	@Param			after			query		string		false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query		string		false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query		int			false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Success		200				{object}	SuccessResp[DirectoryResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Permission denied"
//	@Failure		default			{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/directory [get]
func (s *Service) handleDirectory(c *gin.Context) {
	var q DirectoryQuery
	if c.ShouldBindQuery(&q) != nil || !model.ValidIdentityKind(q.Kind) || !model.ValidDirectorySort(q.Sort) || !model.ValidArchiveReason(q.ArchiveReason) {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	includeMembers, ok := queryBool(c, "includeMembers")
	if !ok {
		return
	}
	recorded, ok := queryBool(c, "recorded")
	if !ok {
		return
	}
	collapsePersons, ok := queryBool(c, "collapsePersons")
	if !ok {
		return
	}
	strangersOnly, ok := queryBool(c, "strangersOnly")
	if !ok {
		return
	}
	friendsOnly, ok := queryBool(c, "friendsOnly")
	if !ok {
		return
	}
	archived, ok := queryBool(c, "archived")
	if !ok {
		return
	}
	pinned, ok := queryBool(c, "pinned")
	if !ok {
		return
	}
	page, ok := parseListPage(c, model.ValidCrossDirectoryPosition)
	if !ok {
		return
	}
	query := model.DirectoryQuery{
		Kind:            q.Kind,
		ChannelID:       base.ChannelID(q.ChannelID),
		MorningID:       base.MorningID(q.MorningID),
		ArchiveReason:   q.ArchiveReason,
		Keyword:         q.Keyword,
		Labels:          c.QueryArray("labels"),
		IncludeMembers:  includeMembers != nil && *includeMembers,
		StrangersOnly:   strangersOnly != nil && *strangersOnly,
		FriendsOnly:     friendsOnly != nil && *friendsOnly,
		Recorded:        recorded != nil && *recorded,
		Archived:        archived != nil && *archived,
		Pinned:          pinned != nil && *pinned,
		CollapsePersons: collapsePersons != nil && *collapsePersons,
		Sort:            q.Sort,
	}
	principal := auth.FromContext(c.Request.Context())
	var coverage model.DirectoryCoverage
	var resolvedFilter model.DirectoryFilter
	var total int
	firstFetch := true
	rows, pagination, err := readList(c, page, func(p model.Page) ([]model.DirectoryEntry, error) {
		res, err := s.entities.SearchDirectory(c.Request.Context(), principal, query, p)
		if err != nil {
			return nil, err
		}
		if firstFetch {
			coverage = res.Coverage
			resolvedFilter = res.Filter
			total = res.Total
			firstFetch = false
		}
		return res.Items, nil
	}, func(v model.DirectoryEntry) string {
		return model.CrossDirectoryPositionV2(resolvedFilter, v)
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]DirectoryItemResp, 0, len(rows))
	chIDs := make([]base.ChannelID, 0, len(rows))
	for _, row := range rows {
		chIDs = append(chIDs, row.ChannelID)
	}
	sourceMeta := s.channelSourceMeta(c.Request.Context(), chIDs)
	for _, row := range rows {
		meta := sourceMeta[row.ChannelID]
		chOnline := row.ChannelOnline
		if meta.known {
			chOnline = meta.online
		}
		items = append(items, DirectoryItemResp{
			IdentityURI:       row.IdentityURI,
			ChannelID:         string(row.ChannelID),
			ChannelType:       row.ChannelType,
			ChannelName:       row.ChannelName,
			Kind:              row.Kind,
			SourceID:          row.SourceID,
			Name:              row.Name,
			NickName:          row.NickName,
			Remark:            row.Remark,
			AvatarURL:         row.AvatarURL,
			Summary:           row.Summary,
			Country:           row.Country,
			Province:          row.Province,
			City:              row.City,
			Signature:         row.Signature,
			MemberCount:       row.MemberCount,
			Announcement:      row.Announcement,
			NotePreview:       row.NotePreview,
			Labels:            row.Labels,
			RefCount:          row.RefCount,
			LastActivityAt:    localTimePtr(row.LastActivityAt),
			Pinned:            row.Pinned,
			PinnedAt:          localTimePtr(row.PinnedAt),
			IsFriend:          row.IsFriend,
			IsGroupMemberOnly: row.IsGroupMemberOnly,
			Orphaned:          row.Orphaned,
			PersonID:          string(row.PersonID),
			AccountCount:      row.AccountCount,
			MatchedAccountURI: row.MatchedAccountURI,
			MatchField:        row.MatchField,
			MatchKind:         row.MatchKind,
			MatchValue:        row.MatchValue,
			Remote:            row.Remote,
			OriginMorningID:   string(row.OriginMorningID),
			OriginMorningName: row.OriginMorningName,
			DirectoryStatus:   row.DirectoryStatus,
			LastSyncedAt:      localTimePtr(row.LastSyncedAt),
			ChannelOnline:     chOnline,
			ConnectionState:   meta.connectionState,
			HistoryReadable:   meta.historyReadable,
			ArchiveReason:     row.ArchiveReason,
		})
	}
	excluded := make([]DirectoryExcludedChannelResp, 0, len(coverage.ExcludedChannels))
	for _, ex := range coverage.ExcludedChannels {
		excluded = append(excluded, DirectoryExcludedChannelResp{
			ChannelID:       string(ex.ChannelID),
			Reason:          ex.Reason,
			DirectoryStatus: ex.DirectoryStatus,
		})
	}
	basehttp.Success(c, DirectoryResp{
		Pagination: pagination,
		Items:      items,
		Total:      total,
		Coverage:   DirectoryCoverageResp{ExcludedChannels: excluded},
	})
}

// handleDirectorySummary returns aggregated sidebar counts, channels, unified labels, and pinned subjects.
//
//	@Summary		Get directory sidebar summary
//	@Description	Return aggregated visible counts, channel breakdown, unified labels, pinned subjects, and administrator pending merge suggestion count from the in-memory directory projection. Instance links are rejected with 403.
//	@ID				getDirectorySummary
//	@Tags			Entity
//	@Produce		json
//	@Param			collapsePersons	query		boolean	false	"Collapse linked accounts of the same Person when counting (default false)"
//	@Param			includeMembers	query		boolean	false	"Include non-friend group members in all, contact, and channel counts (default false)"
//	@Success		200				{object}	SuccessResp[DirectorySummaryResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Permission denied"
//	@Failure		default			{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/directory/summary [get]
func (s *Service) handleDirectorySummary(c *gin.Context) {
	collapsePersons, ok := queryBool(c, "collapsePersons")
	if !ok {
		return
	}
	includeMembers, ok := queryBool(c, "includeMembers")
	if !ok {
		return
	}
	principal := auth.FromContext(c.Request.Context())
	summary, err := s.entities.DirectorySummary(c.Request.Context(), principal, collapsePersons != nil && *collapsePersons, includeMembers != nil && *includeMembers)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	channels := make([]DirectorySummaryChannelResp, 0, len(summary.Channels))
	sumChIDs := make([]base.ChannelID, 0, len(summary.Channels))
	for _, ch := range summary.Channels {
		sumChIDs = append(sumChIDs, ch.ChannelID)
	}
	sumMeta := s.channelSourceMeta(c.Request.Context(), sumChIDs)
	for _, ch := range summary.Channels {
		meta := sumMeta[ch.ChannelID]
		online := ch.Online
		if meta.known {
			online = meta.online
		}
		channels = append(channels, DirectorySummaryChannelResp{
			ChannelID:         string(ch.ChannelID),
			ChannelType:       ch.ChannelType,
			Name:              ch.Name,
			DisplayName:       ch.DisplayName,
			Online:            online,
			ChannelOnline:     online,
			ConnectionState:   meta.connectionState,
			HistoryReadable:   meta.historyReadable,
			Count:             ch.Count,
			Remote:            ch.Remote,
			OriginMorningID:   string(ch.OriginMorningID),
			OriginMorningName: ch.OriginMorningName,
			DirectoryStatus:   ch.DirectoryStatus,
			LastSyncedAt:      localTimePtr(ch.LastSyncedAt),
			ArchiveReason:     ch.ArchiveReason,
		})
	}
	labels := make([]IdentityLabelItemResp, 0, len(summary.Labels))
	for _, l := range summary.Labels {
		labels = append(labels, IdentityLabelItemResp{Label: l.Label, Count: l.Count})
	}
	pinned := make([]DirectorySummaryPinnedResp, 0, len(summary.Pinned))
	for _, p := range summary.Pinned {
		pinned = append(pinned, DirectorySummaryPinnedResp{
			IdentityURI:  p.IdentityURI,
			PersonID:     string(p.PersonID),
			ChannelID:    string(p.ChannelID),
			ChannelType:  p.ChannelType,
			Kind:         p.Kind,
			SourceID:     p.SourceID,
			Name:         p.Name,
			AvatarURL:    p.AvatarURL,
			AccountCount: p.AccountCount,
			PinnedAt:     p.PinnedAt.Local(),
		})
	}
	basehttp.Success(c, DirectorySummaryResp{
		Counts: DirectorySummaryCountsResp{
			All:          summary.Counts.All,
			Recorded:     summary.Counts.Recorded,
			Friends:      summary.Counts.Friends,
			Contact:      summary.Counts.Contact,
			Group:        summary.Counts.Group,
			Strangers:    summary.Counts.Strangers,
			Archived:     summary.Counts.Archived,
			PendingMerge: summary.Counts.PendingMerge,
		},
		Channels: channels,
		Labels:   labels,
		Pinned:   pinned,
	})
}

type channelSourceMetaEntry struct {
	known           bool
	online          bool
	connectionState string
	historyReadable bool
}

func (s *Service) channelSourceMeta(ctx context.Context, ids []base.ChannelID) map[base.ChannelID]channelSourceMetaEntry {
	out := make(map[base.ChannelID]channelSourceMetaEntry)
	if s.links == nil || s.channels == nil || len(ids) == 0 {
		return out
	}
	seen := make(map[base.ChannelID]bool, len(ids))
	channels := make([]model.Channel, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ch, err := s.channels.GetChannel(ctx, string(id))
		if err != nil {
			continue
		}
		channels = append(channels, ch)
	}
	if len(channels) == 0 {
		return out
	}
	var metaViews map[base.ChannelID]model.ChannelMetadataEntry
	if s.links != nil {
		metaViews = s.links.ChannelMetadataViews(ctx, channels)
	}
	for _, ch := range channels {
		online := s.channels.IsOnline(ch.ID)
		entry := channelSourceMetaEntry{
			known:           true,
			online:          online,
			connectionState: "channel_offline",
			historyReadable: online || ch.MessageBackupEnabled || ch.HasOwnerBackup,
		}
		if online {
			entry.connectionState = "connected"
		}
		if meta, ok := metaViews[ch.ID]; ok && !meta.OwnerLocal && meta.Source != nil {
			entry.online = meta.Source.ConnectionState == "connected"
			entry.connectionState = meta.Source.ConnectionState
			entry.historyReadable = meta.Source.HistoryReadable
		}
		out[ch.ID] = entry
	}
	return out
}
