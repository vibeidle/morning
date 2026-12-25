package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type WorkspaceSubtreeReferenceResp struct {
	TargetName   string `json:"targetName" binding:"required"`
	TargetKind   string `json:"targetKind" binding:"required"`
	SourceNodeID string `json:"sourceNodeID" binding:"required"`
	SourcePath   string `json:"sourcePath" binding:"required"`
	FieldName    string `json:"fieldName" binding:"required"`
}

type WorkspaceSubtreeSampleResp struct {
	Name string `json:"name" binding:"required"`
	Kind string `json:"kind" binding:"required"`
}

type WorkspaceSubtreePreviewResp struct {
	Kind    string                         `json:"kind" binding:"required" enums:"preview"`
	NodeID  string                         `json:"nodeID" binding:"required"`
	Path    string                         `json:"path" binding:"required"`
	ETag    string                         `json:"etag" binding:"required"`
	Count   int                            `json:"count" binding:"required" minimum:"1"`
	Samples []WorkspaceSubtreeSampleResp   `json:"samples" binding:"required"`
	Blocker *WorkspaceSubtreeReferenceResp `json:"blocker,omitempty"`
}

func subtreeReferenceResponse(value model.WorkspaceSubtreeReference) WorkspaceSubtreeReferenceResp {
	return WorkspaceSubtreeReferenceResp{
		TargetName: value.TargetName, TargetKind: value.TargetKind, SourceNodeID: string(value.SourceNodeID),
		SourcePath: value.SourcePath, FieldName: value.FieldName,
	}
}

// handleWorkspaceDeleteSubtree previews or commits a guarded folder deletion.
//
//	@Summary		Delete a workspace folder and its descendants
//	@Description	Obtain the complete count (including the folder), up to five descendant names, and the first outside structured referrer with preview=true. To delete, pass the preview's root ETag as ifMatch; the guard covers nested changes. A write returns a durable receipt with one deleteSubtree item and the number of nodes deleted. Stale guards and outside references fail the whole receipt without deleting any nodes. Cookie writes require same origin.
//	@ID				deleteWorkspaceSubtree
//	@Tags			Workspace
//	@Param			nodeID			query	string	true	"Observed folder node ID"
//	@Param			expectedPath	query	string	true	"Observed absolute workspace path"
//	@Param			ifMatch			query	string	false	"Root ETag from the subtree preview, required for a write"
//	@Param			preview			query	boolean	false	"Read impact only, without writing a receipt"
//	@Param			Idempotency-Key	header	string	false	"Canonical UUIDv7 for write replay and receipt recovery"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceSubtreePreviewResp]
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid input"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required, or the Library root is protected"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Preview target not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Preview path or request identity conflict"
//	@Failure		503		{object}	basehttp.Response				"Service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files/subtree [delete]
func (s *Service) handleWorkspaceDeleteSubtree(c *gin.Context) {
	if _, ok := deleteConditions(c, "nodeID expectedPath ifMatch preview"); !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	input := model.WorkspaceSubtreeDelete{
		NodeID: base.WorkspaceNodeID(c.Query("nodeID")), ExpectedPath: c.Query("expectedPath"),
		IfMatch: c.Query("ifMatch"), Preview: c.Query("preview") == "true",
	}
	preview, receipt, err := s.workspace.DeleteSubtree(c.Request.Context(), input, key)
	if preview == nil || err != nil {
		s.workspaceWriteResponse(c, receipt, err)
		return
	}
	basehttp.Success(c, WorkspaceSubtreePreviewResp{
		Kind: "preview", NodeID: string(preview.NodeID), Path: preview.Path, ETag: preview.ETag, Count: preview.Count,
		Samples: tableList(preview.Samples, func(value model.WorkspaceSubtreeSample) WorkspaceSubtreeSampleResp {
			return WorkspaceSubtreeSampleResp(value)
		}),
		Blocker: tablePointer(preview.Blocker, subtreeReferenceResponse),
	})
}
