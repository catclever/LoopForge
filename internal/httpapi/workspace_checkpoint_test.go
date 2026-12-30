package httpapi

import (
	"agentflow/internal/domain"
	"bytes"
	"github.com/gin-gonic/gin"
	"net/http"
	"testing"
	"time"
)

func TestManualCheckpointRejectsUnsafeRequests(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	if err := h.repo.PutUser(domain.User{LoginName: "checkpoint-viewer"}); err != nil {
		t.Fatal(err)
	}
	viewer, _ := h.repo.UserByLoginName("checkpoint-viewer")
	project, _ := h.repo.Project("workbench")
	project.Members = []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}
	if err := h.repo.PutProject(project); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, status string
		cleaned      bool
		user         domain.User
		want         int
	}{
		{"viewer", "waiting", false, viewer, http.StatusForbidden},
		{"running", "running", false, owner, http.StatusConflict},
		{"queued", "queued", false, owner, http.StatusConflict},
		{"pending", "pending", false, owner, http.StatusConflict},
		{"cleaned", "waiting", true, owner, http.StatusGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := domain.Run{ID: "manual-" + tc.name, Status: tc.status, ExecutionContext: domain.TelemetryContext{ProjectID: project.ID}}
			if tc.cleaned {
				run.WorkspaceCleanedAt = time.Now()
			}
			if err := h.repo.PutRun(run); err != nil {
				t.Fatal(err)
			}
			c, w := workbenchContext(tc.user, http.MethodPost, "/", bytes.NewBuffer(nil))
			c.Params = gin.Params{{Key: "id", Value: run.ID}}
			(&runsHandlers{deps: h.deps}).workspaceCheckpoint(c)
			if w.Code != tc.want {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	c, w := workbenchContext(owner, http.MethodPost, "/", bytes.NewBuffer(nil))
	c.Params = gin.Params{{Key: "id", Value: "missing"}}
	(&runsHandlers{deps: h.deps}).workspaceCheckpoint(c)
	if w.Code != http.StatusNotFound {
		t.Fatal(w.Code, w.Body.String())
	}
}
