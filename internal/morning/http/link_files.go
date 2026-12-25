package http

import (
	"encoding/json/v2"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/channelclient"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func (s *Service) handleLinkFileQuery(c *gin.Context) {
	var q model.FileQuery
	if !readJSON(c, &q) {
		return
	}
	if s.files == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	items, err := s.files.QueryFiles(c.Request.Context(), q)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, struct {
		Items []model.FileLocation `json:"items"`
	}{items})
}

func (s *Service) handleLinkChannelFile(c *gin.Context) {
	id := base.ChannelID(c.Param("channelID"))
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	ref, ok := fileReference(c, "/channel-files/"+string(id)+"/")
	if !ok {
		return
	}
	response, err := s.channels.GetFile(c.Request.Context(), id, c.Request.Method, ref, c.Request.Header)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.copyFileResponse(c, response)
}

func (s *Service) handleLinkChannelDiscovery(c *gin.Context) {
	id := base.ChannelID(c.Param("channelID"))
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	var input channelclient.ToolRequest
	if !readJSON(c, &input) {
		return
	}
	var args channelclient.FileResolveReq
	if input.Name != channelclient.ToolFileResolve || json.Unmarshal(input.Arguments, &args) != nil || len(args.Refs) == 0 || len(args.Refs) > 100 {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	refs := make([]mediaref.Reference, len(args.Refs))
	for i, raw := range args.Refs {
		ref, err := mediaref.Parse(raw)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		refs[i] = ref
	}
	var answers []model.FileAddress
	switch c.Query("known") {
	case "":
		answers = s.channels.DiscoverChannelFiles(c.Request.Context(), id, refs)
	case "true":
		var err error
		answers, err = s.channels.ResolveFiles(c.Request.Context(), id, refs)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
	default:
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	result := channelclient.FileResolveResp{Items: make([]channelclient.FileResolveItem, len(refs))}
	for i, answer := range answers {
		result.Items[i] = channelclient.FileResolveItem{Ref: args.Refs[i], Error: answer.Error, URL: answer.URL, Probed: answer.Probed}
		if !answer.ExpiresAt.IsZero() {
			result.Items[i].ExpiresAt = answer.ExpiresAt.Format(time.RFC3339)
		}
	}
	basehttp.Success(c, result)
}

func (s *Service) initLinkFiles(engine *gin.Engine) {
	engine.POST("/files/query", s.handleLinkFileQuery)
	engine.GET("/files/*path", s.handlePublicFile)
	engine.HEAD("/files/*path", s.handlePublicFileHead)
	engine.POST("/channel-files/:channelID", s.handleLinkChannelDiscovery)
	engine.GET("/channel-files/:channelID/*path", s.handleLinkChannelFile)
	engine.HEAD("/channel-files/:channelID/*path", s.handleLinkChannelFile)
}
