package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManualCheckpointPublishesAndReleasesLease(t *testing.T) {
	e, id := checkpointFixture(t)
	if err := e.SaveConversationWorkspaceNow(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	before, ok := e.repo.WorkspaceCheckpoint(id)
	if !ok || before.StorageObjectID == "" || before.SHA256 == "" || before.ArchiveBytes <= 0 || before.LeaseToken != "" {
		t.Fatalf("invalid saved manifest: %+v", before)
	}
	if err := os.WriteFile(filepath.Join(e.RunWorkspace(id), "README.md"), []byte("updated checkpoint"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.SaveConversationWorkspaceNow(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	after, _ := e.repo.WorkspaceCheckpoint(id)
	if after.SHA256 == before.SHA256 || after.StorageGeneration <= before.StorageGeneration {
		t.Fatalf("checkpoint not updated: before=%+v after=%+v", before, after)
	}
	token, err := e.BeginConversationWorkspaceUse(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SaveConversationWorkspaceNow(t.Context(), id); err == nil {
		t.Fatal("concurrent user lease accepted")
	}
	if err := e.EndConversationWorkspaceUse(t.Context(), id, token); err != nil {
		t.Fatal(err)
	}
}
