package http

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	objstore "github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// initStorageRouter registers admin storage configuration operations.
func (s *Service) initStorageRouter(admin *gin.RouterGroup) {
	admin.GET("/storages", s.requireStorages, s.handleStorages)
	admin.POST("/storages", s.requireStorages, s.handleCreateStorage)
	admin.GET("/storages/:storageID", s.requireStorages, s.handleStorage)
	admin.PUT("/storages/:storageID", s.requireStorages, s.handleUpdateStorage)
	admin.DELETE("/storages/:storageID", s.requireStorages, s.handleDeleteStorage)
	admin.POST("/storages/:storageID/test", s.requireStorages, s.handleTestStorage)
	admin.GET("/storage-settings", s.requireStorages, s.handleStorageSettings)
	admin.PUT("/storage-settings", s.requireStorages, s.handleUpdateStorageSettings)
}

func (s *Service) requireStorages(c *gin.Context) {
	if s.storages == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Storage service is not configured."))
		return
	}
	c.Next()
}

// storageConfig decodes the request config object into a map preserving raw numbers.
func storageConfig(raw jsontext.Value) (map[string]any, error) {
	return objstore.DecodeConfig(raw)
}

func storageResp(v model.StorageInfo) (StorageResp, error) {
	config, err := jsonv1.Marshal(v.Config)
	if err != nil {
		return StorageResp{}, err
	}
	if v.Config == nil {
		config = []byte(`{}`)
	}
	out := StorageResp{ID: v.Storage.ID, Type: v.Storage.Type, Name: v.Storage.Name, PublicDomain: v.Storage.PublicDomain, Config: config, Source: v.Storage.Source, Active: v.Active, Files: v.Files, Bytes: v.Bytes, CreatedAt: v.Storage.CreatedAt.Local(), UpdatedAt: v.Storage.UpdatedAt.Local()}
	if v.Test != nil {
		t := storageTestResp(*v.Test)
		out.Test = &t
	}
	return out, nil
}

func storageTestResp(t model.StorageTest) StorageTestResp {
	return StorageTestResp{OK: t.OK, Error: t.Error, TestedAt: t.TestedAt.Local()}
}

func sendStorage(c *gin.Context, v model.StorageInfo, err error) {
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out, err := storageResp(v)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, out)
}

func storagePath(c *gin.Context) (string, bool) {
	var uri StorageURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Storage ID is required."))
		return "", false
	}
	return uri.StorageID, true
}

// handleStorages lists storage configurations.
//
//	@Summary		List storage configurations
//	@Description	Admin reads only; list all storage configurations by ID with source, write-target flag, referenced file count and total bytes, and this process's latest write probe. Return credential fields only masked.
//	@ID				listStorages
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[StoragesResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages [get]
func (s *Service) handleStorages(c *gin.Context) {
	rows, err := s.storages.List(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := StoragesResp{Items: []StorageResp{}}
	for _, row := range rows {
		v, err := storageResp(row)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		out.Items = append(out.Items, v)
	}
	basehttp.Success(c, out)
}

// handleStorage gets a storage configuration.
//
//	@Summary		Get a storage configuration
//	@Description	Admin reads only; return one storage configuration and reference statistics; return credential fields only masked.
//	@ID				getStorage
//	@Tags			System
//	@Produce		json
//	@Param			storageID	path		string	true	"Storage reference name"
//	@Success		200			{object}	SuccessResp[StorageResp]
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Admin required"
//	@Failure		404			{object}	basehttp.Response	"Storage not found"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages/{storageID} [get]
func (s *Service) handleStorage(c *gin.Context) {
	id, ok := storagePath(c)
	if !ok {
		return
	}
	v, err := s.storages.Get(c.Request.Context(), id)
	sendStorage(c, v, err)
}

// handleCreateStorage creates a storage configuration.
//
//	@Summary		Create a storage configuration
//	@Description	Admin only; strictly validate connection parameters by type and construct the backend before saving. Immediately available for reads without changing the write target. Credentials are stored in plaintext in the database and returned only masked. Duplicate IDs return 409.
//	@ID				createStorage
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CreateStorageReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[StorageResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid field or connection parameter"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin required"
//	@Failure		409		{object}	basehttp.Response	"Storage ID already exists"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages [post]
func (s *Service) handleCreateStorage(c *gin.Context) {
	var req CreateStorageReq
	if !readJSON(c, &req) {
		return
	}
	config, err := storageConfig(req.Config)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	v, err := s.storages.Create(c.Request.Context(), req.ID, model.StorageInput{Type: req.Type, Name: req.Name, PublicDomain: req.PublicDomain, Config: config})
	sendStorage(c, v, err)
}

// handleUpdateStorage updates a storage configuration.
//
//	@Summary		Update a storage configuration
//	@Description	Admin only; fully replace UI-managed storage configuration; credential fields omitted from config or retaining the mask reuse saved values. Changing endpoint requires resupplying credentials. source=env storage is read-only and returns 409; type cannot change while files reference it. On success, clear the latest probe result and atomically replace the running backend without restart.
//	@ID				updateStorage
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			storageID	path		string				true	"Storage reference name"
//	@Param			body		body		UpdateStorageReq	true	"Request body"
//	@Success		200			{object}	SuccessResp[StorageResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid field or connection parameter"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Admin required"
//	@Failure		404			{object}	basehttp.Response	"Storage not found"
//	@Failure		409			{object}	basehttp.Response	"Environment-injected storage is read-only, or files reference the type"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages/{storageID} [put]
func (s *Service) handleUpdateStorage(c *gin.Context) {
	id, ok := storagePath(c)
	if !ok {
		return
	}
	var req UpdateStorageReq
	if !readJSON(c, &req) {
		return
	}
	config, err := storageConfig(req.Config)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	v, err := s.storages.Update(c.Request.Context(), id, model.StorageInput{Type: req.Type, Name: req.Name, PublicDomain: req.PublicDomain, Config: config})
	sendStorage(c, v, err)
}

// handleDeleteStorage deletes a storage configuration.
//
//	@Summary		Delete a storage configuration
//	@Description	Admin only; delete configuration, not objects. Return 409 if files still reference it, it is the current write target, or source=env.
//	@ID				deleteStorage
//	@Tags			System
//	@Produce		json
//	@Param			storageID	path		string	true	"Storage reference name"
//	@Success		200			{object}	basehttp.Response
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Admin required"
//	@Failure		404			{object}	basehttp.Response	"Storage not found"
//	@Failure		409			{object}	basehttp.Response	"Storage is referenced, is the write target, or was injected from the environment"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages/{storageID} [delete]
func (s *Service) handleDeleteStorage(c *gin.Context) {
	id, ok := storagePath(c)
	if !ok {
		return
	}
	if err := s.storages.Delete(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleTestStorage probes storage writes.
//
//	@Summary		Test storage
//	@Description	Admin only; upload a small probe object with saved configuration, verify its size with Stat, then delete it, within 30 seconds. Probe failure still returns 200 with ok=false and a reason; results are retained only in this process and appear in the list.
//	@ID				testStorage
//	@Tags			System
//	@Produce		json
//	@Param			storageID	path		string	true	"Storage reference name"
//	@Success		200			{object}	SuccessResp[StorageTestResp]
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Admin required"
//	@Failure		404			{object}	basehttp.Response	"Storage not found"
//	@Failure		default		{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storages/{storageID}/test [post]
func (s *Service) handleTestStorage(c *gin.Context) {
	id, ok := storagePath(c)
	if !ok {
		return
	}
	v, err := s.storages.Test(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, storageTestResp(v))
}

func sendStorageSettings(c *gin.Context, v model.StorageSettings, err error) {
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, StorageSettingsResp{ActiveStorageID: v.ActiveStorageID})
}

// handleStorageSettings gets storage settings.
//
//	@Summary		Get storage settings
//	@Description	Admin reads only; return the write target for new files.
//	@ID				getStorageSettings
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[StorageSettingsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storage-settings [get]
func (s *Service) handleStorageSettings(c *gin.Context) {
	v, err := s.storages.Settings(c.Request.Context())
	sendStorageSettings(c, v, err)
}

// handleUpdateStorageSettings updates storage settings.
//
//	@Summary		Update storage settings
//	@Description	Admin only; omitted fields retain their values. Probe writes before switching write targets; failure returns 409 without switching. A successful switch takes effect immediately; existing files remain readable from their own storage. On the next startup, MORNING_STORAGE_DEFAULT overrides this selection if it differs from the previously injected value.
//	@ID				updateStorageSettings
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		UpdateStorageSettingsReq	true	"Fields to partially update"
//	@Success		200		{object}	SuccessResp[StorageSettingsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin required"
//	@Failure		404		{object}	basehttp.Response	"Storage not found"
//	@Failure		409		{object}	basehttp.Response	"Write probe failed"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/storage-settings [put]
func (s *Service) handleUpdateStorageSettings(c *gin.Context) {
	var req UpdateStorageSettingsReq
	if !readConfigJSON(c, &req) {
		return
	}
	v, err := s.storages.UpdateSettings(c.Request.Context(), req.ActiveStorageID)
	sendStorageSettings(c, v, err)
}
