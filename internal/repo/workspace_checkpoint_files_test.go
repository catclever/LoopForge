package repo

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestExternalCheckpointAndArtifactRoundTripKeepsSQLPayloadEmpty(t *testing.T) {
	s, err := OpenTest()
	if err != nil { t.Fatal(err) }
	defer s.Close()
	dir := t.TempDir()
	if err := s.RunsRepo.ConfigureWorkspaceCheckpointDirectory(dir, ""); err != nil { t.Fatal(err) }
	run := domain.Run{ID: "external-roundtrip", Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}
	if err := s.PutRun(run); err != nil { t.Fatal(err) }
	defer s.DeleteRun(run.ID)
	now := time.Now().UTC().Truncate(time.Millisecond)
	token, err := s.BeginWorkspaceUse(run.ID, now)
	if err != nil { t.Fatal(err) }
	data := []byte("external checkpoint")
	if err := s.SaveCapturedWorkspaceCheckpoint(t.Context(), run.ID, token, func(f *os.File) error { _, e := f.Write(data); return e }); err != nil { t.Fatal(err) }
	meta, ok := s.WorkspaceCheckpoint(run.ID)
	if !ok || meta.StorageObjectID == "" { t.Fatalf("external manifest: %+v", meta) }
	if len(meta.Archive) != 0 { t.Fatal("external save wrote SQL archive") }
	var chunks int64
	if err := s.DB.Model(&workspaceCheckpointChunk{}).Where("run_id = ?", run.ID).Count(&chunks).Error; err != nil { t.Fatal(err) }
	if chunks != 0 { t.Fatalf("external save wrote %d SQL chunks", chunks) }
	r, err := s.OpenWorkspaceCheckpointArchive(run.ID); if err != nil { t.Fatal(err) }
	got, err := io.ReadAll(r); r.Close(); if err != nil || !bytes.Equal(got, data) { t.Fatalf("checkpoint read: %v %q", err, got) }
	blob, err := s.SaveArtifactBlob(t.Context(), run.ID, "artifact", bytes.NewReader([]byte("artifact body"))); if err != nil { t.Fatal(err) }
	if blob.Size == 0 { t.Fatal("empty artifact manifest") }
	var stored runArtifactBlobRow; if err := s.DB.Where("run_id = ? AND id = ?", run.ID, "artifact").Take(&stored).Error; err != nil { t.Fatal(err) }
	if stored.StorageObjectID == "" { t.Fatal("artifact did not publish external pointer") }
	var artifactChunks int64; s.DB.Model(&runArtifactBlobChunk{}).Where("run_id = ?", run.ID).Count(&artifactChunks)
	if artifactChunks != 0 { t.Fatalf("external artifact wrote %d SQL chunks", artifactChunks) }
	_, body, err := s.OpenArtifactBlob(t.Context(), run.ID, "artifact"); if err != nil { t.Fatal(err) }
	got, err = io.ReadAll(body); body.Close(); if err != nil || string(got) != "artifact body" { t.Fatalf("artifact read: %v %q", err, got) }
	if _, err := os.Stat(filepath.Join(dir, meta.StorageObjectID+workspaceCheckpointFileSuffix)); err != nil { t.Fatal(err) }
}

func TestLegacyCheckpointStillReadsWhenExternalStorageConfigured(t *testing.T) {
	s, err := OpenTest(); if err != nil { t.Fatal(err) }; defer s.Close()
	dir := t.TempDir(); if err := s.RunsRepo.ConfigureWorkspaceCheckpointDirectory(dir, ""); err != nil { t.Fatal(err) }
	run := domain.Run{ID: "legacy-read", Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}; if err := s.PutRun(run); err != nil { t.Fatal(err) }; defer s.DeleteRun(run.ID)
	now := time.Now().UTC(); token, err := s.BeginWorkspaceUse(run.ID, now); if err != nil { t.Fatal(err) }
	legacy := []byte("legacy sql archive")
	if err := s.SaveWorkspaceCheckpoint(run.ID, token, now, legacy); err != nil { t.Fatal(err) }
	meta, _ := s.WorkspaceCheckpoint(run.ID); if meta.StorageObjectID != "" { t.Fatal("legacy fixture unexpectedly external") }
	r, err := s.OpenWorkspaceCheckpointArchive(run.ID); if err != nil { t.Fatal(err) }; got, err := io.ReadAll(r); r.Close(); if err != nil || !bytes.Equal(got, legacy) { t.Fatalf("legacy read: %v %q", err, got) }
}
