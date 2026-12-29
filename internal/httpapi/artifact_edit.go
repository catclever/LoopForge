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
	art, v, err := h.repo.EditArtifact(c.Request.Context(), runID, aid, strings.TrimSpace(req.BaseSHA256), req.Content)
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
	a, v, err := h.repo.RestoreArtifactVersion(c.Request.Context(), c.Param("id"), c.Param("artifactId"), c.Param("versionId"), req.BaseSHA256)
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"artifact": a, "history_id": v.ID, "affected": "future_downstream_only", "warning": "现有 gate/approval 未绑定 artifact hash；恢复后需重新审批"})
}
