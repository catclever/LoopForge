package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestArtifactEditUpdatesWorkspaceHistoryAndRejectsUnsafePaths(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	workspaceRoot := workspace
	workspace = filepath.Join(workspaceRoot, "artifact-edit-run")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workspace, "report.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	runID, artifactID := "artifact-edit-run", "artifact-edit-artifact"
	if err := store.PutRun(domain.Run{ID: runID, Status: "succeeded", WorkspaceRoot: workspaceRoot, Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	oldSum := sha256.Sum256([]byte("before"))
	if err := store.DB.Create(&runArtifactRow{ID: artifactID, RunID: runID, Path: "report.txt", Name: "report", MediaType: "text/plain", Content: "before", SHA256: hex.EncodeToString(oldSum[:]), SizeBytes: 6}).Error; err != nil {
		t.Fatal(err)
	}
	updated, history, err := store.EditArtifact(context.Background(), runID, artifactID, hex.EncodeToString(oldSum[:]), "after")
	if err != nil {
		t.Fatal(err)
	}
	if updated.SHA256 == hex.EncodeToString(oldSum[:]) || updated.Size != 5 || updated.MediaType == "" {
		t.Fatalf("updated artifact = %+v", updated)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "after" {
		t.Fatalf("workspace body=%q err=%v", body, err)
	}
	if history.Source != "manual_edit" {
		t.Fatalf("history source=%q", history.Source)
	}
	var count int64
	if err := store.DB.Table("run_artifact_history").Where("artifact_id = ?", artifactID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("history count=%d", count)
	}
	if _, _, err := store.EditArtifact(context.Background(), runID, artifactID, "wrong", "clobber"); !errors.Is(err, ErrArtifactEditConflict) {
		t.Fatalf("conflict error=%v", err)
	}
	if _, err := safeArtifactPath(workspace, "", "../escape"); !errors.Is(err, ErrArtifactPathUnsafe) {
		t.Fatalf("traversal error=%v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := safeArtifactPath(workspace, "", "link/file"); !errors.Is(err, ErrArtifactPathUnsafe) {
		t.Fatalf("symlink error=%v", err)
	}
}

func TestArtifactEditLargeContentCreatesNewBlob(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	workspaceRoot := workspace
	workspace = filepath.Join(workspaceRoot, "artifact-large-run")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workspace, "large.bin")
	old := []byte("old external")
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	runID, artifactID := "artifact-large-run", "artifact-large"
	if err := store.PutRun(domain.Run{ID: runID, Status: "succeeded", WorkspaceRoot: workspaceRoot, Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	oldBlob, err := store.SaveArtifactBlob(context.Background(), runID, "old-blob", bytes.NewReader(old))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(old)
	if err := store.DB.Create(&runArtifactRow{ID: artifactID, RunID: runID, Path: "large.bin", Name: "large", Content: "", BlobID: oldBlob.ID, SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(old))}).Error; err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("x", artifactInlineLimit+1)
	updated, _, err := store.EditArtifact(context.Background(), runID, artifactID, hex.EncodeToString(sum[:]), content)
	if err != nil {
		t.Fatal(err)
	}
	if updated.BlobID == "" || updated.BlobID == oldBlob.ID {
		t.Fatalf("blob id=%q", updated.BlobID)
	}
	if _, err := store.ArtifactBlob(context.Background(), runID, oldBlob.ID); err != nil {
		t.Fatalf("old blob missing: %v", err)
	}
	_, body, err := store.OpenArtifactBlob(context.Background(), runID, updated.BlobID)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil || len(got) != len(content) {
		t.Fatalf("new blob len=%d err=%v", len(got), err)
	}
}

func TestArtifactEditSharedOwnerRepositoryAndRestore(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "owner", "repo", "nested")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "result.txt")
	if err := os.WriteFile(file, []byte("old"), 0750); err != nil {
		t.Fatal(err)
	}
	for _, run := range []domain.Run{
		{ID: "owner", Status: "succeeded", WorkspaceRoot: root, ExecutionContext: domain.TelemetryContext{ProjectID: "project"}},
		{ID: "child", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "project", WorkspaceRunID: "owner"}},
	} {
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("old"))
	base := hex.EncodeToString(sum[:])
	if err := store.DB.Create(&runArtifactRow{ID: "shared-art", RunID: "child", RepositoryDir: "repo", Path: "nested/result.txt", Content: "old", SHA256: base, SizeBytes: 3}).Error; err != nil {
		t.Fatal(err)
	}
	current, history, err := store.EditArtifact(context.Background(), "child", "shared-art", base, "new body")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "new body" {
		t.Fatalf("file=%q err=%v", data, err)
	}
	info, _ := os.Stat(file)
	if info.Mode().Perm() != 0750 {
		t.Fatalf("permissions=%v", info.Mode())
	}
	restored, _, err := store.RestoreArtifactVersion(context.Background(), "child", "shared-art", history.ID, current.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if restored.SHA256 != base {
		t.Fatalf("restore sha=%s", restored.SHA256)
	}
	versions, err := store.ArtifactVersions(context.Background(), "child", "shared-art")
	if err != nil || len(versions) != 2 {
		t.Fatalf("history=%v err=%v", versions, err)
	}
	data, _ = os.ReadFile(file)
	if string(data) != "old" {
		t.Fatalf("restored file=%q", data)
	}
}

func TestArtifactEditRejectsRunnerAndLeafSymlink(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := t.TempDir()
	run := domain.Run{ID: "runner-run", Status: "succeeded", WorkspaceRoot: root, ExecutionContext: domain.TelemetryContext{ExecutionRunnerID: "runner"}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Create(&runArtifactRow{ID: "runner-art", RunID: run.ID, Path: "file", SHA256: "base"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.EditArtifact(context.Background(), run.ID, "runner-art", "base", "new"); !errors.Is(err, ErrArtifactWorkspaceUnavailable) {
		t.Fatalf("runner err=%v", err)
	}
	target := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(target, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := safeArtifactPath(root, "", "link"); !errors.Is(err, ErrArtifactPathUnsafe) {
		t.Fatalf("leaf symlink err=%v", err)
	}
}
