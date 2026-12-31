package http

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// newEngine configures Gin logging, error recovery, and trusted proxy policy.
func newEngine(logs *xlog.Loggers, trustedProxies []string) *gin.Engine {
	engine := gin.New()
	engine.UseRawPath = true
	engine.UnescapePathValues = false
	engine.HandleMethodNotAllowed = true
	engine.RedirectTrailingSlash = false
	engine.RedirectFixedPath = false
	if len(trustedProxies) > 0 {
		engine.ForwardedByClientIP = true
		_ = engine.SetTrustedProxies(trustedProxies)
	} else {
		engine.ForwardedByClientIP = false
		_ = engine.SetTrustedProxies(nil)
	}
	engine.Use(basehttp.Middleware(logs))
	return engine
}

// initRouter organizes routes into public resources, external APIs, Channel access, and fallbacks.
// Register static file endpoints separately after APIs; they must not handle unknown APIs or unsupported methods.
func (s *Service) initRouter() {
	s.engine.GET("/api/link", s.requireLinks, s.handleLink)
	s.initPublicRouter()
	s.initAPIRouter()
	s.initMCPEndpointRouter()
	s.initChannelRouter(s.engine)
	s.initFallbackRouter()
}

// initPublicRouter registers public endpoints such as health checks, docs, and immutable view-kit assets.
func (s *Service) initPublicRouter() {
	s.engine.GET("/health", s.handleHealth)
	s.engine.HEAD("/health", s.handleHealthHead)
	s.initDocsRouter()
	s.initViewKitAssetsRouter()
}

// initAPIRouter registers authentication groups for business APIs and connects resource routes.
func (s *Service) initAPIRouter() {
	base := s.engine.Group("/api/v1", s.auth.Middleware(), toolCaller, s.renewSession, s.enforceViewPolicy)
	s.initSharedRouter(base)
	admin := base.Group("", s.requireAdmin)
	admin.GET("/mcp/skill", noStore, s.handleGetMCPSkill)
	s.initAccountRouter(admin.Group("", s.requireAccounts))
	api := admin.Group("", s.requireServices)
	api.POST("/analyze/summarize", s.requestTimeout, s.requireAnalyze, s.handleAnalyzeSummarize)
	s.initChatRouter(api.Group("/chat", s.requireChat))
	remote := api.Group("/remotes", s.requireLinks, s.requestTimeout)
	remote.GET("", s.handleRemotes)
	remote.POST("", s.handleAddRemote)
	remote.GET("/:ref", s.handleGetRemote)
	remote.PUT("/:ref", s.handleRemoteAlias)
	remote.PUT("/:ref/shares", s.handleRemoteShares)
	remote.POST("/:ref/allow-shares", s.handleAllowShares)
	remote.POST("/:ref/disconnect", s.handleDisconnectRemote)
	remote.POST("/:ref/connect", s.handleConnectRemote)
	remote.POST("/:ref/replace-preview", s.handleReplaceRemotePreview)
	remote.POST("/:ref/replace", s.handleReplaceRemote)
	remote.GET("/:ref/removal-preview", s.handleRemovalPreview)
	remote.GET("/:ref/channels", s.handlePeerChannels)
	remote.PATCH("/:ref/channels", s.handlePatchPeerChannels)
	remote.DELETE("/:ref", s.handleRemoveRemote)
	claims := api.Group("/channel-claims", s.requireLinks, s.requestTimeout)
	claims.GET("", s.handleListChannelClaims)
	claims.POST("/:id/resolve", s.handleResolveChannelClaim)
	api.GET("/morning", s.handleMorning)
	api.PUT("/morning", s.handleRenameMorning)
	api.GET("/local-agents", s.requestTimeout, s.handleLocalAgents)
	api.PUT("/local-agents/:agent", s.handleUpdateLocalAgent)
	api.GET("/sessions/:channelID/:sessionID/context", s.requestTimeout, s.requireAutomations, s.handleSessionContext)
	api.GET("/plugin-settings", s.requestTimeout, s.handleGetPluginSettings)
	api.PATCH("/plugin-settings", s.requestTimeout, s.handlePatchPluginSettings)
	api.GET("/plugins", s.requestTimeout, s.handleListPlugins)
	api.GET("/plugins/catalog", s.requestTimeout, s.handleListPluginCatalog)
	api.POST("/plugins/migrate-dashboard", s.requestTimeout, s.handleMigrateLegacyDashboard)
	api.GET("/plugins/:name", s.requestTimeout, s.handleGetPluginDetail)
	api.GET("/plugins/:name/docs", s.requestTimeout, s.handleGetPluginDocs)
	api.GET("/plugins/:name/files", s.requestTimeout, s.handleGetPluginFiles)
	api.GET("/plugins/:name/runtime", s.requestTimeout, s.handleGetPluginRuntime)
	api.GET("/plugins/:name/versions", s.handleListPluginVersions)
	api.POST("/plugins/:name/switch-version", s.handleSwitchPluginVersion)
	api.PUT("/plugins/:name/preferences", s.requestTimeout, s.handleUpdatePluginPreferences)
	api.GET("/plugins/:name/in-use", s.requestTimeout, s.handleGetPluginInUse)
	api.POST("/plugins/:name/export", s.requestTimeout, s.handleExportPlugin)
	api.PUT("/plugins/:name/board/:pageID", s.requestTimeout, s.handlePutPluginBoard)
	api.POST("/plugins/:name/board/:pageID/convert-to-code", s.requestTimeout, s.handleConvertPluginBoardToCode)
	api.GET("/plugins/:name/logs", s.requestTimeout, s.handleListPluginLogs)
	api.POST("/plugins/:name/logs", s.requestTimeout, s.handleRecordPluginLog)
	api.GET("/plugins/:name/config", s.requestTimeout, s.handleGetPluginConfig)
	api.PUT("/plugins/:name/config", s.requestTimeout, s.handleUpdatePluginConfig)
	api.PATCH("/plugins/:name/config", s.requestTimeout, s.handlePatchPluginConfig)
	api.POST("/plugins/:name/approve", s.requestTimeout, s.handleApprovePlugin)
	api.POST("/plugins/:name/fork", s.requestTimeout, s.handleForkPlugin)
	api.POST("/plugins/:name/undo", s.requestTimeout, s.handleUndoPlugin)
	api.PUT("/plugins/:name/pin", s.requestTimeout, s.handleUpdatePluginPin)
	api.PUT("/plugins/:name/mounts", s.requestTimeout, s.handleUpdatePluginMounts)
	api.DELETE("/plugins/:name", s.requestTimeout, s.handleUninstallPlugin)
	api.POST("/plugins/validate", s.handleValidatePlugin)
	api.POST("/plugins/resolve-source", s.handleResolvePluginSource)
	api.POST("/plugins/install", s.handleInstallPluginSource)
	api.POST("/plugins/check-updates", s.handleCheckPluginUpdates)
	api.POST("/plugins/update", s.handleApplyPluginUpdates)
	api.GET("/plugins/jobs", s.requestTimeout, s.handleListPluginJobs)
	api.POST("/plugins/:name/jobs/:jobID/kill", s.handleKillPluginJob)
	api.GET("/plugin-services", s.requestTimeout, s.handleListPluginServices)
	api.POST("/plugins/:name/services/:service/stop", s.handleStopPluginService)
	api.POST("/plugins/:name/services/:service/restart", s.handleRestartPluginService)
	api.GET("/toolcatalog", s.handleSearchTools)
	api.POST("/call", s.handleCallFunction)
	api.GET("/toolcalls", s.handleToolCalls)
	api.GET("/toolcalls/:callID", s.handleToolCall)
	s.initMCPRouter(api)
	resources := api.Group("/channels/:channelID")
	resources.GET("/access", s.requestTimeout, s.handleChannelAccess)
	resources.GET("/directory", s.requestTimeout, s.handleChannelDirectoryState)
	resources.GET("/delete-preview", s.requestTimeout, s.handleChannelDeletePreview)
	resources.POST("/sync", s.handleSync)
	resources.POST("/directory/sync", s.handleSyncChannelDirectory)
	resources.POST("/reassign-id", s.requestTimeout, s.handleReassignChannelID)
	resources.DELETE("/directory/cache", s.requestTimeout, s.handleDeleteChannelDirectoryCache)
	resources.PUT("", s.requestTimeout, s.handleUpdateChannel)
	resources.DELETE("", s.requestTimeout, s.handleDeleteRemoteChannel)
	resources.DELETE("/messagebackup", s.requestTimeout, s.handleDeleteMessageBackup)
}

func (s *Service) initSharedRouter(base *gin.RouterGroup) {
	s.engine.POST("/api/v1/login", s.enforceViewPolicy, s.requireAccounts, s.handleLogin)
	s.engine.POST("/api/v1/fileaction/upload", s.fileTransfer, s.requireFiles, s.authenticateUpload, s.enforceViewPolicy, s.authorizeUpload, s.handleUploadFile)
	base.POST("/logout", s.requireAccounts, s.handleLogout)
	base.GET("/me", s.requireAccounts, s.handleMe)
	base.GET("/identities/references", s.requireLibraryRead, s.requireAccounts, s.requireEntities, s.handleIdentityReferences)
	base.GET("/identities/avatar", s.requireLibraryRead, s.requireEntities, s.handleIdentityAvatar)
	identities := base.Group("/identities", s.requireEntities, noStore)
	identities.GET("/detail", s.handleIdentityDetail)
	identities.GET("/stats", s.handleIdentityStats)
	identities.GET("/groups", s.handleIdentityGroups)
	identities.GET("/messages", s.handleIdentityMessages)
	identities.GET("/sessions", s.handleIdentitySessions)
	identities.GET("/content", s.handleIdentityContent)
	identities.GET("/relations", s.handleIdentityRelations)
	base.POST("/refs", s.requireLibraryRead, s.requireLibrary, s.handleResolveRefs)
	api := base.Group("", s.requireServices)
	api.GET("/events", s.handleEvents)
	api.GET("/resolve", s.requestTimeout, s.handleResolve)
	api.GET("/channels", s.requestTimeout, s.handleChannels)
	api.GET("/directory", s.requestTimeout, s.requireEntities, s.handleDirectory)
	api.GET("/directory/summary", s.requestTimeout, s.requireEntities, s.handleDirectorySummary)
	api.POST("/messages/search", s.requestTimeout, s.handleSearchMessages)
	api.GET("/channeltools", s.handleChannelTools)
	s.initLibraryRouter(api)
	s.initViewRouter(api)
	api.GET("/plugins/:name/board/:pageID", s.requestTimeout, s.handleGetPluginBoard)
	resources := api.Group("/channels/:channelID")
	resources.POST("/messages", s.handleSend)
	resources.POST("/call", s.handleCallTool)
	resources.GET("/tools", s.handleChannelToolSpecs)
	resources.GET("/tools/:name", s.handleChannelToolSpec)
	resources.Use(s.requestTimeout)

	resources.GET("", s.handleChannel)
	resources.GET("/tasks", s.handleChannelTasks)
	s.initContactGroupRouter(resources)
	s.initMessageRouter(resources)
}

func toolCaller(c *gin.Context) {
	if principal := auth.FromContext(c.Request.Context()); principal != nil {
		kind, id := principal.Kind, principal.Subject
		if principal.APIKeyID != "" {
			kind, id = "apikey", principal.APIKeyID
		}
		c.Request = c.Request.WithContext(model.WithToolCaller(c.Request.Context(), kind, id))
	}
	c.Next()
}

// initChannelRouter registers upstream and tunnel endpoints protected by Channel sessions.
func (s *Service) initChannelRouter(engine *gin.Engine) {
	api := engine.Group("/api/channel", s.requireServices)
	api.POST("", s.requestTimeout, s.handleRegisterChannel)
	session := api.Group("", s.channelSession)
	session.POST("/heartbeat", s.requestTimeout, s.handleHeartbeat)
	session.GET("/tunnel", s.handleTunnel)
	session.POST("/events", s.requestTimeout, s.handleReportEvent)
	session.POST("/tasks", s.requestTimeout, s.handleReportChannelTasks)
}

// initContactGroupRouter registers business read APIs for contacts and groups.
func (s *Service) initContactGroupRouter(r *gin.RouterGroup) {
	r.GET("/contacts", s.handleContacts)
	r.GET("/contacts/:contactID", s.handleContact)
	r.GET("/groups", s.handleGroups)
	r.GET("/groups/:groupID", s.handleGroup)
	r.GET("/groups/:groupID/members", s.handleMembers)
}

// initMessageRouter registers session message queries and sends; file reads are centralized under /files.
func (s *Service) initMessageRouter(r *gin.RouterGroup) {
	r.GET("/sessions", s.handleSessions)
	r.GET("/sessions/search", s.handleSearchSessions)
	r.POST("/sessions/:sessionID/cancel", s.handleCancelSession)
	r.GET("/sessions/:sessionID", s.handleSourceSession)
	r.GET("/sessions/:sessionID/messages", s.handleMessages)
	r.GET("/sessions/:sessionID/messages/estimate", s.handleMessageEstimate)
	r.GET("/messages", s.handleChannelMessages)
	r.GET("/messages/search", s.handleChannelMessageSearch)
	r.GET("/sessions/:sessionID/messages/:messageID", s.handleMessage)
	r.GET("/sessions/:sessionID/messages/:messageID/context", s.handleMessageContext)
	r.GET("/sessions/:sessionID/messages/:messageID/submessages", s.handleSubmessages)
	r.GET("/sessions/:sessionID/subsessions/:subID", s.handleSubsession)
}

func noStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Next()
}

// requireServices checks that Channel and access-control services are injected.
func (s *Service) requireServices(c *gin.Context) {
	if s.channels == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Application services are not configured."))
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Next()
}

// requestTimeout binds the business call deadline to the request context.
func (s *Service) requestTimeout(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), s.callTimeout)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	c.Next()
}

// initFallbackRouter sends unmatched paths to the embedded console and returns uniform errors for the rest.
func (s *Service) initFallbackRouter() {
	s.engine.NoRoute(s.handleWeb)
	s.engine.NoMethod(func(c *gin.Context) {
		basehttp.AbortWithCode(c, http.StatusMethodNotAllowed, "common.method_not_allowed", "The HTTP method is not supported for this endpoint.")
	})
}

// initAccountRouter registers administrator APIs backed by account services.
func (s *Service) initAccountRouter(api *gin.RouterGroup) {
	s.initAPIKeyRouter(api)
	api.GET("/system-settings", s.handleSettings)
	api.POST("/system/update-check", s.handleCheckSystemUpdate)
	api.GET("/lan-sharing", s.handleLANSharing)
	api.PUT("/lan-sharing", s.handleUpdateLANSharing)
	api.GET("/system-settings/:key", s.handleSetting)
	api.PUT("/system-settings", s.handleUpdateSettings)
	api.POST("/system-settings/:key/reset", s.handleResetSetting)
	s.initStorageRouter(api)
	s.initAIRouter(api)
	s.initExecutionRouter(api)
	s.initAgentRouter(api)
	s.initBotRouter(api)
	s.initAutomationRouter(api)
	s.initPipelineRouter(api)
	s.initEventsHubRouter(api)
	s.initIdentityRouter(api)
	s.initPersonRouter(api)
	s.initFileRouter(api)
	s.initOutboxRouter(api)
	s.initPendingActionRouter(api)
	s.initAttentionRouter(api)
}

// initAPIKeyRouter registers credential management operations under the current authentication group.
func (s *Service) initAPIKeyRouter(r *gin.RouterGroup) {
	r.GET("/apikeys", s.handleListAPIKeys)
	r.POST("/apikeys", s.handleCreateAPIKey)
	r.GET("/apikeys/:apiKeyID", s.handleGetAPIKey)
	r.PUT("/apikeys/:apiKeyID", s.handleUpdateAPIKey)
	r.DELETE("/apikeys/:apiKeyID", s.handleDeleteAPIKey)
	r.PUT("/apikeys/:apiKeyID/key", s.handleReplaceAPIKey)
}

// channelHandler mounts the same Channel routes on socket and reverse connections.
func (s *Service) channelHandler() http.Handler {
	engine := newEngine(s.logs, nil)
	engine.Use(func(c *gin.Context) {
		if err := s.channels.AuthorizeBound(c.Request.Context()); err != nil {
			basehttp.Fail(c, err)
			return
		}
		c.Next()
	})
	s.initChannelRouter(engine)
	engine.POST("/files", s.requireFiles, s.handleResolveFiles)
	engine.GET("/files/*path", s.handlePublicFile)
	engine.HEAD("/files/*path", s.handlePublicFileHead)
	engine.NoRoute(func(c *gin.Context) { basehttp.Fail(c, errors.ErrNotFound) })
	return engine
}
