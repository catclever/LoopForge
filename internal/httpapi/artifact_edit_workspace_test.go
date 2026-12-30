package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
)

func TestArtifactEditWorkspaceUsesWorkspaceFileOwnerResolution(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	root := f.e.RunWorkspace("artifact-owner")
	if err := os.MkdirAll(filepath.Join(root, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "repo", "result.txt")
	if err := os.WriteFile(file, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("before"))
	base := hex.EncodeToString(sum[:])
	for _, run := range []domain.Run{
		{ID: "artifact-owner", Status: "succeeded", WorkspaceRoot: filepath.Dir(root), WorkspaceHost: host, ExecutionContext: domain.TelemetryContext{ProjectID: "platform"}},
		{ID: "artifact-child", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", WorkspaceRunID: "artifact-owner"}, Artifacts: []domain.Artifact{{ID: "artifact-child-result", Name: "result", Path: "result.txt", RepositoryDir: "repo", Content: "before", SHA256: base, Size: 6}}},
	} {
		if err := f.s.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	res := cvBRequest(t, f, http.MethodPut, "/api/runs/artifact-child/artifact-edit/artifact-child-result/content", map[string]any{"base_sha256": base, "content": "after"}, true)
	if res.Code != 200 {
		t.Fatalf("save %d: %s", res.Code, res.Body)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "after" {
		t.Fatalf("file=%q err=%v", data, err)
	}
	art, ok := f.s.Artifact("artifact-child", "artifact-child-result")
	if !ok || art.Content != "after" || art.SHA256 == base {
		t.Fatalf("artifact=%+v", art)
	}
	owner, ok := f.s.Run("artifact-owner")
	if !ok {
		t.Fatal("missing owner")
	}
	owner.WorkspaceHost = "different-instance"
	if err := f.s.DB.Table("runs").Where("id = ?", owner.ID).Update("workspace_host", owner.WorkspaceHost).Error; err != nil {
		t.Fatal(err)
	}
	rejected := cvBRequest(t, f, http.MethodPut, "/api/runs/artifact-child/artifact-edit/artifact-child-result/content", map[string]any{"base_sha256": art.SHA256, "content": "wrong host"}, true)
	if rejected.Code != 409 {
		t.Fatalf("foreign host status=%d", rejected.Code)
	}
	owner.WorkspaceHost = host
	if err := f.s.DB.Table("runs").Where("id = ?", owner.ID).Update("workspace_host", host).Error; err != nil {
		t.Fatal(err)
	}
	owner.ExecutionContext.ExecutionRunnerID = "remote-runner"
	owner.ExecutionContext.ExecutionMode = domain.ExecutionModeRunner
	if err := f.s.PutRun(owner); err != nil {
		t.Fatal(err)
	}
	rejected = cvBRequest(t, f, http.MethodPut, "/api/runs/artifact-child/artifact-edit/artifact-child-result/content", map[string]any{"base_sha256": art.SHA256, "content": "wrong runner"}, true)
	if rejected.Code != 409 {
		t.Fatalf("remote runner status=%d", rejected.Code)
	}
	data, _ = os.ReadFile(file)
	if string(data) != "after" {
		t.Fatalf("rejected write changed file: %q", data)
	}

}
