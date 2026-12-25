package http

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type TableFieldHeaderResp struct {
	ID   string `json:"id" binding:"required"`
	Name string `json:"name" binding:"required"`
	Kind string `json:"kind" binding:"required"`
}

func tableFieldHeaderResponse(value model.TableFieldHeader) TableFieldHeaderResp {
	return TableFieldHeaderResp{
		ID:   string(value.ID),
		Name: value.Name,
		Kind: value.Kind,
	}
}

type IdentityRefSummaryResp struct {
	Kind        string `json:"kind" binding:"required"`
	Name        string `json:"name" binding:"required"`
	ChannelID   string `json:"channelID" binding:"required"`
	ChannelName string `json:"channelName,omitempty"`
	SourceID    string `json:"sourceID" binding:"required"`
	AvatarURL   string `json:"avatarURL,omitempty"`
}

type SessionRefSummaryResp struct {
	ChannelID   string `json:"channelID" binding:"required"`
	SessionID   string `json:"sessionID" binding:"required"`
	Name        string `json:"name,omitempty"`
	ChannelName string `json:"channelName,omitempty"`
}

type FileRefSummaryResp struct {
	Path string `json:"path" binding:"required"`
	Kind string `json:"kind" binding:"required"`
}

type AttachmentRefSummaryResp struct {
	ID       string `json:"id" binding:"required"`
	Name     string `json:"name,omitempty"`
	Ext      string `json:"ext,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Size     int64  `json:"size,omitzero"`
	Status   string `json:"status" binding:"required" enums:"success,pending,failed,missing"`
	Kind     string `json:"kind" binding:"required" enums:"image,video,audio,document,other"`
	URL      string `json:"url" binding:"required"`
	ThumbURL string `json:"thumbUrl,omitempty"`
}

type RowRefSummaryResp struct {
	TableID string `json:"tableID" binding:"required"`
	Title   string `json:"title" binding:"required"`
}

type PrincipalRefSummaryResp struct {
	Name string `json:"name" binding:"required"`
}

type WorkspaceRefsResp struct {
	Identities  map[string]IdentityRefSummaryResp   `json:"identities,omitempty"`
	Sessions    map[string]SessionRefSummaryResp    `json:"sessions,omitempty"`
	Files       map[string]FileRefSummaryResp       `json:"files,omitempty"`
	Attachments map[string]AttachmentRefSummaryResp `json:"attachments,omitempty"`
	Rows        map[string]RowRefSummaryResp        `json:"rows,omitempty"`
	Options     map[string]TableOptionResp          `json:"options,omitempty"`
	Principals  map[string]PrincipalRefSummaryResp  `json:"principals,omitempty"`
}

func workspaceRefsResponse(value *model.WorkspaceRefs) *WorkspaceRefsResp {
	if value == nil || value.Empty() {
		return nil
	}
	out := &WorkspaceRefsResp{}
	if len(value.Identities) > 0 {
		out.Identities = make(map[string]IdentityRefSummaryResp, len(value.Identities))
		for k, v := range value.Identities {
			out.Identities[k] = IdentityRefSummaryResp{
				Kind:        v.Kind,
				Name:        v.Name,
				ChannelID:   string(v.ChannelID),
				ChannelName: v.ChannelName,
				SourceID:    v.SourceID,
				AvatarURL:   v.AvatarURL,
			}
		}
	}
	if len(value.Sessions) > 0 {
		out.Sessions = make(map[string]SessionRefSummaryResp, len(value.Sessions))
		for k, v := range value.Sessions {
			out.Sessions[k] = SessionRefSummaryResp{
				ChannelID:   v.ChannelID,
				SessionID:   v.SessionID,
				Name:        v.Name,
				ChannelName: v.ChannelName,
			}
		}
	}
	if len(value.Files) > 0 {
		out.Files = make(map[string]FileRefSummaryResp, len(value.Files))
		for k, v := range value.Files {
			out.Files[string(k)] = FileRefSummaryResp{
				Path: v.Path,
				Kind: v.Kind,
			}
		}
	}
	if len(value.Attachments) > 0 {
		out.Attachments = make(map[string]AttachmentRefSummaryResp, len(value.Attachments))
		for k, v := range value.Attachments {
			out.Attachments[string(k)] = AttachmentRefSummaryResp{
				ID:       string(v.ID),
				Name:     v.Name,
				Ext:      v.Ext,
				MimeType: v.MimeType,
				Size:     v.Size,
				Status:   v.Status,
				Kind:     v.Kind,
				URL:      v.URL,
				ThumbURL: v.ThumbURL,
			}
		}
	}
	if len(value.Rows) > 0 {
		out.Rows = make(map[string]RowRefSummaryResp, len(value.Rows))
		for k, v := range value.Rows {
			out.Rows[string(k)] = RowRefSummaryResp{
				TableID: string(v.TableID),
				Title:   v.Title,
			}
		}
	}
	if len(value.Options) > 0 {
		out.Options = make(map[string]TableOptionResp, len(value.Options))
		for k, v := range value.Options {
			out.Options[string(k)] = tableOptionResponse(v)
		}
	}
	if len(value.Principals) > 0 {
		out.Principals = make(map[string]PrincipalRefSummaryResp, len(value.Principals))
		for k, v := range value.Principals {
			out.Principals[k] = PrincipalRefSummaryResp{Name: v.Name}
		}
	}
	return out
}

type ResolveRefsReq struct {
	URIs []string `json:"uris" binding:"required,max=200" extensions:"x-closed-parent"`
}

// handleResolveRefs batch-resolves canonical morning:// URIs into a deduplicated WorkspaceRefs dictionary.
//
//	@Summary		Batch-resolve workspace and entity references
//	@Description	Resolve up to 200 canonical morning:// URIs (identities, sessions, messages, files, rows) under the caller's read scope. Unauthorized Channel URIs are silently omitted.
//	@ID				resolveWorkspaceRefs
//	@Tags			Workspace
//	@Accept			json
//	@Param			body	body	ResolveRefsReq	true	"URIs to resolve"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceRefsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter"
//	@Failure		401		{object}	basehttp.Response	"Authentication required"
//	@Failure		403		{object}	basehttp.Response	"Permission denied"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/refs [post]
func (s *Service) handleResolveRefs(c *gin.Context) {
	var req ResolveRefsReq
	if !readJSON(c, &req) {
		return
	}
	refs, err := s.workspace.ResolveRefs(c.Request.Context(), req.URIs)
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	resp := workspaceRefsResponse(&refs)
	if resp == nil {
		resp = &WorkspaceRefsResp{}
	}
	basehttp.Success(c, resp)
}

func resolveAvatarRedirectURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "media://") {
		if ref, err := mediaref.Parse(trimmed); err == nil {
			return "/files/" + ref.FilePath()
		}
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
		return trimmed
	}
	return ""
}

// handleIdentityAvatar redirects to the synced avatar URL for an authorized deterministic identity URI.
//
//	@Summary		Get identity avatar redirect
//	@Description	Resolve an authorized deterministic identity URI to its avatar URL via 302 Found with private caching. Returns 404 when unauthorized, invalid, or no avatar exists.
//	@ID				getIdentityAvatar
//	@Tags			Entity
//	@Param			uri	query	string	true	"Deterministic identity URI"
//	@Success		302	"Redirect to avatar URL"
//	@Failure		401	{object}	basehttp.Response	"Authentication required"
//	@Failure		403	{object}	basehttp.Response	"Permission denied"
//	@Failure		404	{object}	basehttp.Response	"Avatar or identity not found"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/identities/avatar [get]
func (s *Service) handleIdentityAvatar(c *gin.Context) {
	rawURI := strings.TrimSpace(c.Query("uri"))
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil || base.ChannelID(ref.ChannelID).Validate() != nil {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	principal := auth.FromContext(c.Request.Context())
	vs := model.ViewScopeFromContext(c.Request.Context())
	if principal == nil || (!principal.IsAdmin() && !principal.CanReadChannel(ref.ChannelID)) || (vs != nil && !vs.CanReadChannel(ref.ChannelID)) {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	row, err := s.entities.Get(c.Request.Context(), canonical)
	if err != nil {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	location := resolveAvatarRedirectURL(row.AvatarURL)
	if location == "" {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	c.Header("Cache-Control", "private, max-age=300")
	c.Redirect(http.StatusFound, location)
}
