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
	path := filepath.Join(workspace, "report.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	runID, artifactID := "artifact-edit-run", "artifact-edit-artifact"
	if err := store.PutRun(domain.Run{ID: runID, Status: "succeeded", WorkspaceRoot: workspace, Nodes: map[string]*domain.NodeRun{}}); err != nil {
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
	path := filepath.Join(workspace, "large.bin")
	old := []byte("old external")
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	runID, artifactID := "artifact-large-run", "artifact-large"
	if err := store.PutRun(domain.Run{ID: runID, Status: "succeeded", WorkspaceRoot: workspace, Nodes: map[string]*domain.NodeRun{}}); err != nil {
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
