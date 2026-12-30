package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *runsHandlers) workspaceCheckpoint(c *gin.Context) {
	run, ok := h.repo.RunState(c.Param("id"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在"})
		return
	}
	user, allowed := h.projectRunUser(c, run.ExecutionContext.ProjectID)
	if !allowed {
		return
	}
	if !h.workspaceEditAllowed(c.Request, run, user.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无工作区写权限"})
		return
	}
	if !run.WorkspaceCleanedAt.IsZero() {
		c.JSON(http.StatusGone, gin.H{"error": "工作区已清理"})
		return
	}
	if run.Status == "running" || run.Status == "queued" || run.Status == "pending" {
		c.JSON(http.StatusConflict, gin.H{"error": "运行仍在执行，不能手动保存工作区"})
		return
	}
	if err := h.engine.SaveConversationWorkspaceNow(c.Request.Context(), run.ID); err != nil {
		c.JSON(http.StatusConflict, gin.H{"runID": run.ID, "status": "failed", "error": err.Error()})
		return
	}
	meta, _ := h.engine.ConversationWorkspaceStatus(run.ID)
	c.JSON(http.StatusOK, gin.H{"runID": run.ID, "status": "saved", "storage_object_id": meta.StorageObjectID, "generation": meta.StorageGeneration, "sha256": meta.SHA256, "bytes": meta.ArchiveBytes})
}
