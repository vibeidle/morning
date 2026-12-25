package http

import (
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent/tool"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func skillResp(row model.Skill) SkillResp {
	var createdAt, updatedAt time.Time
	if !row.CreatedAt.IsZero() {
		createdAt = row.CreatedAt.Local()
	}
	if !row.UpdatedAt.IsZero() {
		updatedAt = row.UpdatedAt.Local()
	}
	return SkillResp{
		ID:          string(row.ID),
		Name:        row.Name,
		Description: row.Description,
		Content:     row.Content,
		Source:      row.Source,
		Origin:      row.Origin,
		OriginID:    row.OriginID,
		ReadOnly:    row.ReadOnly,
		Offline:     row.Offline,
		Disabled:    row.Disabled,
		Overridden:  row.Overridden,
		CreatedAt:   createdAt,
		UpdatedAt:   updatedAt,
	}
}
func toolResp(value model.ToolResource) ToolResp {
	row := value.Tool
	config := row.Config.Bytes()
	if value.Builtin {
		config = []byte(`{}`)
	}
	return ToolResp{Domain: value.Domain, Kind: value.Kind, Format: toolFormatResp(value.Format), ID: string(row.ID), Template: row.Template, Name: row.Name, Description: row.Description, Config: config, CreatedAt: row.CreatedAt.Local(), UpdatedAt: row.UpdatedAt.Local(), Builtin: value.Builtin, InputSchema: value.InputSchema, ReadOnly: value.ReadOnly, ManagementOnly: value.ManagementOnly, ChatDirect: value.Builtin && slices.Contains(model.ChatTools, row.ID), TimeoutSeconds: value.TimeoutSeconds}
}
func templateResp(d tool.ToolDefinition) ToolTemplateResp {
	return ToolTemplateResp{ID: d.ID, Name: d.Name, Description: d.Description, ConfigSchema: d.ConfigSchema}
}
func aiPath(c *gin.Context) (string, bool) {
	var p AIResourceURI
	if c.ShouldBindUri(&p) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	return p.ID, true
}
func aiPage(c *gin.Context) (model.Page, bool) { return listPage(c) }
func (s *Service) requireAI(c *gin.Context) {
	if s.ai == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}
func (s *Service) initAIRouter(api *gin.RouterGroup) {
	read := api.Group("", s.requireAI)
	read.GET("/skills", s.handleSkills)
	read.GET("/skills/:id", s.handleSkill)
	read.GET("/tooltemplates", s.handleToolTemplates)
	read.GET("/tooltemplates/:id", s.handleToolTemplate)
	read.GET("/model-catalog", s.handleModelCatalog)
	write := api.Group("", s.requireAI)
	write.GET("/models", s.handleModels)
	write.GET("/models/*id", s.handleModel)
	write.GET("/modelpresets", s.handleModelPresets)
	write.POST("/model-discovery", s.handleModelDiscovery)
	write.POST("/model-check", s.handleModelCheck)
	write.GET("/modelproviders", s.handleProviders)
	write.POST("/modelproviders", s.handleCreateProvider)
	write.GET("/modelproviders/:id", s.handleProvider)
	write.PUT("/modelproviders/:id", s.handleUpdateProvider)
	write.DELETE("/modelproviders/:id", s.handleDeleteProvider)
	write.GET("/settings", s.handleBusinessSettings)
	write.PUT("/settings", s.handleUpdateBusinessSettings)
	write.POST("/skills", s.handleCreateSkill)
	write.PUT("/skills/:id", s.handleUpdateSkill)
	write.POST("/skills/:id/reset", s.handleResetSkill)
	write.POST("/skills/:id/detach", s.handleDetachSkill)
	write.DELETE("/skills/:id", s.handleDeleteSkill)
	write.GET("/tools", s.handleTools)
	write.GET("/tools/:id", s.handleTool)
	write.POST("/tools", s.handleCreateTool)
	write.PUT("/tools/:id", s.handleUpdateTool)
	write.DELETE("/tools/:id", s.handleDeleteTool)
}

// handleModelCatalog queries built-in model capabilities.
//
//	@Summary		List built-in model capabilities
//	@Description	Administrator only the built-in model capability catalog, excluding provider connections and credentials. contextWindow=0 means unknown; supply it through the model capability API or provider model configuration before use. There is no maxTokens setting or limit on model output tokens.
//	@ID				listModelCatalog
//	@Tags			Model
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ModelCatalogResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/model-catalog [get]
func (s *Service) handleModelCatalog(c *gin.Context) {
	resp := ModelCatalogResp{Items: []ModelInfoResp{}}
	for _, m := range llm.Catalog() {
		resp.Items = append(resp.Items, modelInfoResp(m))
	}
	basehttp.Success(c, resp)
}

// handleSkills queries Skills.
//
//	@Summary		List Skills
//	@Description	Administrator only. List this instance's Skills by ascending ID, default 100 and maximum 500 items. A Skill contains reusable instructions, steps, and examples for Agents.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listSkills
//	@Tags			Skill
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SkillsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills [get]
func (s *Service) handleSkills(c *gin.Context) {
	page, ok := aiPage(c)
	if !ok {
		return
	}
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.Skill, error) { return s.ai.Skills(c.Request.Context(), page) }, func(v model.Skill) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	var refCounts map[base.SkillID]int
	if s.plugins != nil {
		refCounts = s.plugins.SkillPluginReferenceCounts(c.Request.Context())
	}
	resp := SkillsResp{Pagination: pagination, Items: []SkillResp{}}
	for _, row := range rows {
		item := skillResp(row)
		item.PluginReferenceCount = refCounts[row.ID]
		resp.Items = append(resp.Items, item)
	}
	basehttp.Success(c, resp)
}

// handleSkill gets a Skill.
//
//	@Summary		Get a Skill
//	@Description	Administrator only the full content of a global Skill; it participates in execution only when selected by Chat or an installed method.
//	@ID				getSkill
//	@Tags			Skill
//	@Produce		json
//	@Param			id		path		string	true	"Semantic ID"
//	@Success		200		{object}	SuccessResp[SkillResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills/{id} [get]
func (s *Service) handleSkill(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	row, err := s.ai.Skill(c.Request.Context(), base.SkillID(id))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	item := skillResp(row)
	if s.plugins != nil {
		item.PluginReferenceCount = s.plugins.SkillPluginReferenceCounts(c.Request.Context())[row.ID]
	}
	basehttp.Success(c, item)
}

// handleCreateSkill creates a Skill.
//
//	@Summary		Create a Skill
//	@Description	Administrator only; IDs are globally unique, while display names may repeat. Skill content guides an Agent and is not a directly executable tool; Chat and installed methods can select it by ID after saving. Duplicate IDs return a conflict; top-level null is rejected.
//	@ID				createSkill
//	@Tags			Skill
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateSkillReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[SkillResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills [post]
func (s *Service) handleCreateSkill(c *gin.Context) {
	var req CreateSkillReq
	if !readConfigJSON(c, &req) {
		return
	}
	row := model.Skill{ID: base.SkillID(req.ID), Name: req.Name, Description: req.Description, Content: req.Content, Source: model.SkillSourceUser}
	if err := s.ai.CreateSkill(c.Request.Context(), &row); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, skillResp(row))
}

// handleUpdateSkill updates a Skill.
//
//	@Summary		Update a Skill
//	@Description	Administrator only; update only supplied top-level fields, preserve omitted fields, and reject null; the Skill ID is fixed. Supplying content replaces the full Skill content for subsequent executions; already started Runs use frozen content.
//	@ID				updateSkill
//	@Tags			Skill
//	@Produce		json
//	@Param			id	path	string	true	"Semantic ID"
//	@Accept			json
//	@Param			body	body		UpdateSkillReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[SkillResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills/{id} [put]
func (s *Service) handleUpdateSkill(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	var req UpdateSkillReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.ai.UpdateSkill(c.Request.Context(), base.SkillID(id), req.Name, req.Description, req.Content, req.Disabled)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, skillResp(row))
}

// handleResetSkill resets a built-in Skill to its default definition.
//
//	@Summary		Reset a built-in Skill
//	@Description	Administrator only; restore a built-in Skill's name, description, and content to its built-in defaults while preserving its disabled state. Returns 400 for non-builtin skills and 404 for nonexistent skills.
//	@ID				resetSkill
//	@Tags			Skill
//	@Produce		json
//	@Param			id		path		string	true	"Semantic ID"
//	@Success		200		{object}	SuccessResp[SkillResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills/{id}/reset [post]
func (s *Service) handleResetSkill(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	row, err := s.ai.ResetSkill(c.Request.Context(), base.SkillID(id))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, skillResp(row))
}

// handleDeleteSkill deletes a Skill.
//
//	@Summary		Delete a Skill
//	@Description	Administrator only; physically delete the resource. Launched executions use frozen content; subsequent references to this ID fail explicitly.
//	@ID				deleteSkill
//	@Tags			Skill
//	@Produce		json
//	@Param			id		path		string	true	"Semantic ID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills/{id} [delete]
func (s *Service) handleDeleteSkill(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	if err := s.ai.DeleteSkill(c.Request.Context(), base.SkillID(id)); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleDetachSkill detaches a plugin-provided Skill into an editable user copy and disables the original plugin Skill.
//
//	@Summary		Detach a plugin Skill
//	@Description	Administrator only. Copies an external plugin Skill into an editable user Skill (allocating a unique bare ID <= 64 chars) and writes a disabled overlay for the original plugin Skill in a single transaction. Allowed even when the owning plugin is disabled.
//	@ID				detachSkill
//	@Tags			Skill
//	@Produce		json
//	@Param			id		path		string	true	"Plugin Skill ID (<package>.<local>)"
//	@Success		200		{object}	SuccessResp[SkillDetachResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid ID or Skill is not from a plugin"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Skill not found"
//	@Failure		409		{object}	basehttp.Response	"ID allocation conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/skills/{id}/detach [post]
func (s *Service) handleDetachSkill(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	res, err := s.ai.DetachSkill(c.Request.Context(), base.SkillID(id))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, SkillDetachResp{
		Skill:              skillResp(res.Skill),
		DisabledOriginalID: string(res.DisabledOriginalID),
	})
}

// handleTools queries tools.
//
//	@Summary		List tools
//	@Description	Administrator only; list built-in and configured executable tools by ascending semantic ID, default 100 and maximum 500 items, with an exclusive after cursor. Return configuration without raw credentials. See /api/v1/tooltemplates for templates.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listTools
//	@Tags			Tool
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ToolsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tools [get]
func (s *Service) handleTools(c *gin.Context) {
	page, ok := aiPage(c)
	if !ok {
		return
	}
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.ToolResource, error) { return s.ai.Tools(c.Request.Context(), page) }, func(v model.ToolResource) string { return string(v.Tool.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := ToolsResp{Pagination: pagination, Items: []ToolResp{}}
	for _, row := range rows {
		resp.Items = append(resp.Items, toolResp(row))
	}
	basehttp.Success(c, resp)
}

// handleTool gets a tool.
//
//	@Summary		Get a tool
//	@Description	Administrator only; read a built-in or configured tool, including its invocation parameter schema; builtin=true forbids updates and deletion.
//	@ID				getTool
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"Semantic ID"
//	@Success		200		{object}	SuccessResp[ToolResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tools/{id} [get]
func (s *Service) handleTool(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	row, err := s.ai.Tool(c.Request.Context(), base.ToolID(id))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, toolResp(row))
}

// handleCreateTool creates a tool.
//
//	@Summary		Create a tool
//	@Description	Administrator only; create a tool from a template in /api/v1/tooltemplates. config must match its configSchema. IDs are globally unique and must not duplicate built-in definitions; display names are optional and default to the ID. Use built-in tools that need no configuration directly by ID without creating an instance.
//	@ID				createTool
//	@Tags			Tool
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateToolReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ToolResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tools [post]
func (s *Service) handleCreateTool(c *gin.Context) {
	var req CreateToolReq
	if !readConfigJSON(c, &req) {
		return
	}
	cfg, err := sqltype.ParseJSON(req.Config)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	row := model.Tool{ID: base.ToolID(req.ID), Template: req.Template, Name: req.Name, Description: req.Description, Config: cfg}
	if err := s.ai.CreateTool(c.Request.Context(), &row); err != nil {
		basehttp.Fail(c, err)
		return
	}
	value, err := s.ai.Tool(c.Request.Context(), row.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, toolResp(value))
}

// handleUpdateTool updates a tool instance.
//
//	@Summary		Update a tool
//	@Description	Administrator only; update only supplied top-level fields, preserve omitted fields, and reject null; the ID is fixed. A supplied configuration object replaces that object entirely.
//	@ID				updateTool
//	@Tags			Tool
//	@Produce		json
//	@Param			id	path	string	true	"Semantic ID"
//	@Accept			json
//	@Param			body	body		UpdateToolReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ToolResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tools/{id} [put]
func (s *Service) handleUpdateTool(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	var req UpdateToolReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.ai.UpdateTool(c.Request.Context(), base.ToolID(id), req.Name, req.Description, req.Config)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	value, err := s.ai.Tool(c.Request.Context(), row.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, toolResp(value))
}

// handleDeleteTool deletes a tool instance.
//
//	@Summary		Delete a tool
//	@Description	Administrator only; physically delete the resource. Launched executions use frozen content; subsequent references to this ID fail explicitly.
//	@ID				deleteTool
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"Semantic ID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Corresponding user permission required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Name or configuration conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tools/{id} [delete]
func (s *Service) handleDeleteTool(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	if err := s.ai.DeleteTool(c.Request.Context(), base.ToolID(id)); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

func toolFormatResp(format *llm.ToolFormat) *ToolFormatResp {
	if format == nil {
		return nil
	}
	return &ToolFormatResp{Type: format.Type, Syntax: format.Syntax, Definition: format.Definition}
}
