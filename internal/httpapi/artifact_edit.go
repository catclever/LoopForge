package httpapi

import (
	"agentflow/internal/repo"
	"errors"
	"github.com/gin-gonic/gin"
	"net/http"
	"strings"
)

type artifactEditRequest struct {
	BaseSHA256 string `json:"base_sha256"`
	Content    string `json:"content"`
}

func (h *runsHandlers) artifactEdit(c *gin.Context) {
	runID := c.Param("id")
	aid := c.Param("artifactId")
	var req artifactEditRequest
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"error": "invalid JSON"})
		return
	}
	root, ok := h.artifactWorkspace(c)
	if !ok {
		return
	}
	art, v, err := h.repo.EditArtifactWithOptions(c.Request.Context(), runID, aid, strings.TrimSpace(req.BaseSHA256), req.Content, repo.ArtifactEditOptions{Workspace: root})
	if err != nil {
		code := 409
		if errors.Is(err, repo.ErrArtifactWorkspaceUnavailable) {
			code = 409
		}
		if errors.Is(err, repo.ErrArtifactPathUnsafe) {
			code = 400
		}
		c.JSON(code, gin.H{"error": err.Error(), "code": "artifact_edit_failed"})
		return
	}
	c.JSON(200, gin.H{"artifact": art, "history_id": v.ID, "previous_sha256": v.SHA256, "affected": "future_downstream_only", "warning": "现有 gate/approval 未绑定 artifact hash；编辑后需重新审批", "message": "仅影响之后新启动的下游节点；已物化输入和 gate 不会自动变更"})
}
func (h *runsHandlers) artifactVersions(c *gin.Context) {
	v, err := h.repo.ArtifactVersions(c.Request.Context(), c.Param("id"), c.Param("artifactId"))
	if err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, v)
}
func (h *runsHandlers) artifactRestore(c *gin.Context) {
	var req struct {
		BaseSHA256 string `json:"base_sha256"`
	}
	_ = c.ShouldBindJSON(&req)
	root, ok := h.artifactWorkspace(c)
	if !ok {
		return
	}
	a, v, err := h.repo.RestoreArtifactVersionWithOptions(c.Request.Context(), c.Param("id"), c.Param("artifactId"), c.Param("versionId"), req.BaseSHA256, repo.ArtifactEditOptions{Workspace: root})
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"artifact": a, "history_id": v.ID, "affected": "future_downstream_only", "warning": "现有 gate/approval 未绑定 artifact hash；恢复后需重新审批"})
}

// Resolve through the same owner and host checks as the workspace file API.
// Remote Runner edits require a transactional Runner protocol; reject rather
// than touching a similarly named path on the control-plane host.
func (h *runsHandlers) artifactWorkspace(c *gin.Context) (string, bool) {
	run, ok := h.repo.RunState(c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "run not found"})
		return "", false
	}
	owner, ok := h.workspaceOwner(run)
	if !ok || !owner.WorkspaceCleanedAt.IsZero() || h.engine.RunExecutionRunner(owner) != "" {
		c.JSON(409, gin.H{"code": "artifact_edit_failed", "error": "artifact workspace unavailable: owner missing, cleaned, or remote Runner"})
		return "", false
	}
	if strings.TrimSpace(owner.WorkspaceRoot) == "" {
		owner.WorkspaceRoot, owner.WorkspaceHost = run.WorkspaceRoot, run.WorkspaceHost
	}
	root, reason := h.engine.LocalRunWorkspace(owner)
	if reason != "" {
		c.JSON(409, gin.H{"code": "artifact_edit_failed", "error": reason})
		return "", false
	}
	return root, true
}
