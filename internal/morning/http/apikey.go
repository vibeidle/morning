package http

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type apiKeyAssociationReader interface {
	Associations(context.Context, []base.APIKeyID) (map[base.APIKeyID][]model.APIKeyLinkedDevice, map[base.APIKeyID][]model.APIKeyRegisteredChannel, error)
}

func (s *Service) attachKeyAssociations(ctx context.Context, items []APIKeyResp) {
	reader, ok := s.keys.(apiKeyAssociationReader)
	if !ok || len(items) == 0 {
		return
	}
	ids := make([]base.APIKeyID, 0, len(items))
	for _, item := range items {
		ids = append(ids, base.APIKeyID(item.ID))
	}
	devices, channels, err := reader.Associations(ctx, ids)
	if err != nil {
		return
	}
	for i := range items {
		kid := base.APIKeyID(items[i].ID)
		if devs := devices[kid]; len(devs) > 0 {
			items[i].LinkedDevices = make([]APIKeyLinkedDeviceResp, 0, len(devs))
			for _, d := range devs {
				items[i].LinkedDevices = append(items[i].LinkedDevices, APIKeyLinkedDeviceResp{ID: string(d.ID), Name: d.Name})
			}
		}
		if chs := channels[kid]; len(chs) > 0 {
			items[i].RegisteredChannels = make([]APIKeyRegisteredChannelResp, 0, len(chs))
			for _, ch := range chs {
				items[i].RegisteredChannels = append(items[i].RegisteredChannels, APIKeyRegisteredChannelResp{ID: string(ch.ID), Name: ch.Name, Type: ch.ChannelType})
			}
		}
	}
}

// keyResp outputs credential metadata, including the raw key.
func keyResp(k *model.APIKey) (APIKeyResp, error) {
	grants, err := k.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return APIKeyResp{}, err
	}
	return APIKeyResp{Admin: k.Admin, ReadOnly: k.ReadOnly, ChannelPermissions: grants, AllChannels: k.AllChannels, AllChannelsReadOnly: k.AllChannelsReadOnly, ChannelAccess: k.ChannelAccess, MorningAccess: k.MorningAccess, WorkspaceRead: k.WorkspaceRead, ID: string(k.ID), Name: k.Name, Key: k.Key, Status: k.Status, LastUsedAt: k.LastUsedAt, CreatedAt: k.CreatedAt, UpdatedAt: k.UpdatedAt}, nil
}

// authorizedKey reads an instance credential after route-level administrator authorization.
func (s *Service) authorizedKey(c *gin.Context) (*model.APIKey, bool) {
	var uri APIKeyURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return nil, false
	}
	key, err := s.keys.Get(c.Request.Context(), base.APIKeyID(uri.APIKeyID))
	if err != nil {
		basehttp.Fail(c, err)
		return nil, false
	}

	return key, true
}

// handleListAPIKeys lists API Keys.
//
//	@Summary		List API Keys
//	@Description	Administrator-only instance credential management. Return the raw Key.
//
//	@Description	Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listAPIKeys
//	@Tags			APIKey
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Param			status	query		int	false	"Credential status"	Enums(1,2)
//	@Success		200		{object}	SuccessResp[APIKeysResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Access denied"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/apikeys [get]
func (s *Service) handleListAPIKeys(c *gin.Context) {
	var q APIKeyListQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	filters := map[string]any{}
	if q.Status != nil {
		filters["status"] = *q.Status
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	var total int64
	rows, pagination, err := readList(c, page, func(page model.Page) ([]*model.APIKey, error) {
		rows, count, err := s.keys.List(c.Request.Context(), page, filters)
		total = count
		return rows, err
	}, func(v *model.APIKey) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result := APIKeysResp{Pagination: pagination, Items: []APIKeyResp{}, Total: total}
	for _, k := range rows {
		item, err := keyResp(k)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result.Items = append(result.Items, item)
	}
	s.attachKeyAssociations(c.Request.Context(), result.Items)
	basehttp.Success(c, result)
}

// handleCreateAPIKey creates an API Key.
//
//	@Summary		Create an API Key
//	@Description	Require a currently valid administrator; generate an instance API key; status defaults to active when omitted.
//	@ID				createAPIKey
//	@Tags			APIKey
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateAPIKeyReq	true	"Request body"
//	@Success		201		{object}	SuccessResp[APIKeyResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Access denied"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			201	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/apikeys [post]
func (s *Service) handleCreateAPIKey(c *gin.Context) {
	var req CreateAPIKeyReq
	if !readJSON(c, &req) {
		return
	}
	grants, err := sqltype.EncodeJSON(req.ChannelPermissions)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	status := model.APIKeyStatusActive
	if req.Status != nil {
		status = *req.Status
	}
	key, err := s.keys.Create(c.Request.Context(), &model.APIKey{Admin: req.Admin, ChannelPermissions: grants, AllChannels: req.AllChannels, AllChannelsReadOnly: req.AllChannelsReadOnly, ChannelAccess: req.ChannelAccess, MorningAccess: req.MorningAccess, WorkspaceRead: req.WorkspaceRead, Name: req.Name, Status: status})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeKey(c, http.StatusCreated, key)
}

// handleGetAPIKey gets an API Key.
//
//	@Summary		Get an API Key
//	@Description	Administrator-only instance credential management. Return the raw Key.
//	@ID				getAPIKey
//	@Tags			APIKey
//	@Produce		json
//	@Param			apiKeyID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[APIKeyResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Access denied"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/apikeys/{apiKeyID} [get]
func (s *Service) handleGetAPIKey(c *gin.Context) {
	if k, ok := s.authorizedKey(c); ok {
		s.writeKey(c, http.StatusOK, k)
	}
}

// handleUpdateAPIKey updates an API Key.
//
//	@Summary		Update an API Key
//	@Description	Require a currently valid administrator; update name, status, and permissions without changing the Key.
//	@ID				updateAPIKey
//	@Tags			APIKey
//	@Produce		json
//	@Accept			json
//	@Param			body		body		UpdateAPIKeyReq	true	"Request body"
//	@Param			apiKeyID	path		string			true	"Resource ID"
//	@Success		200			{object}	SuccessResp[APIKeyResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Access denied"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/apikeys/{apiKeyID} [put]
func (s *Service) handleUpdateAPIKey(c *gin.Context) {
	key, ok := s.authorizedKey(c)
	if !ok {
		return
	}
	var req UpdateAPIKeyReq
	if !readJSON(c, &req) {
		return
	}
	if req.Admin != nil {
		key.Admin = *req.Admin
	}
	if req.Name != nil {
		key.Name = *req.Name
	}
	if req.Status != nil {
		key.Status = *req.Status
	}
	if req.ChannelPermissions != nil {
		grants, err := sqltype.EncodeJSON(*req.ChannelPermissions)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		key.ChannelPermissions = grants
	}
	if req.AllChannels != nil {
		key.AllChannels = *req.AllChannels
	}
	if req.AllChannelsReadOnly != nil {
		key.AllChannelsReadOnly = *req.AllChannelsReadOnly
	}
	if req.MorningAccess != nil {
		key.MorningAccess = *req.MorningAccess
	}
	if req.ChannelAccess != nil {
		key.ChannelAccess = *req.ChannelAccess
	}
	if req.WorkspaceRead != nil {
		key.WorkspaceRead = *req.WorkspaceRead
	}

	key, err := s.keys.Update(c.Request.Context(), key)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeKey(c, http.StatusOK, key)
}

// handleDeleteAPIKey deletes an API Key.
//
//	@Summary		Delete an API Key
//	@Description	Require a currently valid administrator; physically delete credentials and revoke subsequent access.
//	@ID				deleteAPIKey
//	@Tags			APIKey
//	@Produce		json
//	@Param			apiKeyID	path		string	true	"Resource ID"
//	@Success		200			{object}	basehttp.Response
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Access denied"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/apikeys/{apiKeyID} [delete]
func (s *Service) handleDeleteAPIKey(c *gin.Context) {
	key, ok := s.authorizedKey(c)
	if !ok {
		return
	}
	if err := s.keys.Delete(c.Request.Context(), key.ID); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleReplaceAPIKey replaces an API Key.
//
//	@Summary		Update an API Key value
//	@Description	Administrator-only instance credential management. Return the raw Key; replacement uses key from the request, or generates an sk- key when empty, and preserves status.
//	@ID				replaceAPIKey
//	@Tags			APIKey
//	@Produce		json
//	@Param			apiKeyID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[APIKeyResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Access denied"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Accept			json
//	@Param			body	body	UpdateAPIKeyValueReq	true	"New key"
//	@Router			/api/v1/apikeys/{apiKeyID}/key [put]
func (s *Service) handleReplaceAPIKey(c *gin.Context) {
	key, ok := s.authorizedKey(c)
	if !ok {
		return
	}
	var req UpdateAPIKeyValueReq
	if !readJSON(c, &req) {
		return
	}
	key, err := s.keys.UpdateKey(c.Request.Context(), key.ID, req.Key)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeKey(c, http.StatusOK, key)
}

func (s *Service) writeKey(c *gin.Context, status int, key *model.APIKey) {
	result, err := keyResp(key)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := []APIKeyResp{result}
	s.attachKeyAssociations(c.Request.Context(), items)
	basehttp.JSON(c, status, items[0])
}
