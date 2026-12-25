package http

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type channelDirectorySyncService interface {
	ExportDirectory(context.Context, base.ChannelID, func(model.DirectoryExportRecord) error) (model.DirectoryExportHeader, error)
	DirectoryState(context.Context, base.ChannelID) (model.ChannelDirectoryState, error)
	BatchDirectoryStates(context.Context, []model.Channel) (map[base.ChannelID]model.ChannelDirectoryState, error)
	SyncDirectory(context.Context, base.ChannelID, bool) (model.ChannelDirectoryState, error)
	PurgeRemoteDirectoryCache(context.Context, base.ChannelID) error
}

func directoryStateResp(st model.ChannelDirectoryState) DirectoryStateResp {
	return DirectoryStateResp{
		Status:         st.Status,
		ReceivedCount:  st.ReceivedCount,
		ContactsCount:  st.ContactsCount,
		GroupsCount:    st.GroupsCount,
		MembersCount:   st.MembersCount,
		LastSyncedAt:   localTimePtr(st.LastSyncedAt),
		Error:          st.Error,
		OwnerMorningID: string(st.OwnerMorningID),
		SyncEpoch:      st.SyncEpoch,
		Seq:            st.Seq,
	}
}

// handleLinkDirectoryExport streams strictly L1 local directory records over the instance link tunnel.
// It reads only local contacts, groups, group_members, and channel_sync_states without calling sync.pull.
func (s *Service) handleLinkDirectoryExport(c *gin.Context) {
	row, ok := s.toolResource(c, "")
	if !ok {
		return
	}
	syncSvc, ok := s.channels.(channelDirectorySyncService)
	if !ok {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(3*time.Minute + 5*time.Second))

	var records []model.DirectoryExportRecord
	hdr, err := syncSvc.ExportDirectory(c.Request.Context(), row.ID, func(rec model.DirectoryExportRecord) error {
		records = append(records, rec)
		return nil
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Status(http.StatusOK)
	bw := bufio.NewWriterSize(c.Writer, 32*1024)
	writeLine := func(v any) bool {
		raw, mErr := json.Marshal(v)
		if mErr != nil {
			return false
		}
		if _, wErr := bw.Write(raw); wErr != nil {
			return false
		}
		return bw.WriteByte('\n') == nil
	}
	if !writeLine(hdr) {
		return
	}
	if hdr.HasBaseline {
		for _, rec := range records {
			if !writeLine(rec) {
				return
			}
		}
		if !writeLine(model.DirectoryExportRecord{
			Type:     "trailer",
			Count:    int64(len(records)),
			Complete: true,
		}) {
			return
		}
	}
	_ = bw.Flush()
}

// handleChannelDirectoryState gets the L1 directory sync status and counts for a Channel.
//
//	@Summary		Get Channel directory state
//	@Description	Administrator only. Return live and persisted L1 directory synchronization state, counts, lastSyncedAt, error, and origin sync coordinates for a Channel.
//	@ID				getChannelDirectory
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[DirectoryStateResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks permission"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/directory [get]
func (s *Service) handleChannelDirectoryState(c *gin.Context) {
	row, _, ok := s.channelOrDetachedForAdmin(c)
	if !ok {
		return
	}
	syncSvc, ok := s.channels.(channelDirectorySyncService)
	if !ok {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	st, err := syncSvc.DirectoryState(c.Request.Context(), row.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, directoryStateResp(st))
}

// handleSyncChannelDirectory triggers an idempotent L1 directory synchronization for a local or remote Channel.
//
//	@Summary		Sync Channel directory
//	@Description	Administrator only. Synchronize the local L1 directory from the Channel source (local) or pinned owner/Hub link route (remote) with monotonic version protection.
//	@ID				syncChannelDirectory
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[DirectoryStateResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		409		{object}	basehttp.Response	"Sync conflict"
//	@Failure		503		{object}	basehttp.Response	"Owner offline or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/directory/sync [post]
func (s *Service) handleSyncChannelDirectory(c *gin.Context) {
	row, ok := s.resource(c)
	if !ok {
		return
	}
	syncSvc, ok := s.channels.(channelDirectorySyncService)
	if !ok {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(3*time.Minute + 5*time.Second))
	st, err := syncSvc.SyncDirectory(c.Request.Context(), row.ID, true)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, directoryStateResp(st))
}

// handleDeleteChannelDirectoryCache purges local L1 directory cache for a disabled remote Channel.
//
//	@Summary		Delete Channel directory cache
//	@Description	Administrator only. Allowed only for disabled remote Channels; purges local L1 contacts, groups, and members, freezes valued L2 identities as archived, and records a channel_disabled tombstone.
//	@ID				deleteChannelDirectoryCache
//	@Tags			Channel
//	@Param			channelID	path	string	true	"Remote Channel resource ID"
//	@Produce		json
//	@Success		200		{object}	basehttp.Response
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		409		{object}	basehttp.Response	"Channel is local or still enabled"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/directory/cache [delete]
func (s *Service) handleDeleteChannelDirectoryCache(c *gin.Context) {
	chID := base.ChannelID(c.Param("channelID"))
	if err := chID.Validate(); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.Wrap(err, "Invalid channel ID."))
		return
	}
	syncSvc, ok := s.channels.(channelDirectorySyncService)
	if !ok {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	if err := syncSvc.PurgeRemoteDirectoryCache(c.Request.Context(), chID); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}
