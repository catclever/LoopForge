package repo

import (
	"errors"
	"testing"
	"time"
)

func TestStorageReclaimProtectsOptionalArtifactHistoryBlob(t *testing.T) {
	s, id, plan, _ := migrationFixture(t, false)
	// Keep the history schema optional, matching PR7's additive migration.
	if err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS run_artifact_history (id TEXT PRIMARY KEY, run_id TEXT, artifact_id TEXT, blob_id TEXT, created_at DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec(`INSERT INTO run_artifact_history(id,run_id,artifact_id,blob_id) VALUES(?,?,?,?)`, "h1", id, "artifact", "legacy").Error; err != nil {
		t.Fatal(err)
	}
	var artifact StoragePlan
	for _, e := range plan.Entries {
		if e.Kind == "artifact" {
			artifact.Entries = append(artifact.Entries, e)
		}
	}
	artifact.ID = "history-plan"
	artifact.Version = plan.Version
	artifact.StoreID = plan.StoreID
	artifact.Operation = "reclaim"
	if len(artifact.Entries) != 1 {
		t.Fatal("fixture artifact missing")
	}
	held, herr := artifactBlobHistoryHeld(s.DB, id, artifact.Entries[0].ArtifactID)
	if herr != nil || !held {
		t.Fatalf("history hold not detected: entry=%+v held=%v err=%v", artifact.Entries[0], held, herr)
	}
	if _, err := s.StorageReclaim(t.Context(), artifact, StorageOptions{Apply: true, Batch: 10}); !errors.Is(err, ErrStorageBusy) {
		t.Fatal("history reference was reclaimed", err)
	}
	var chunks int64
	s.DB.Model(&runArtifactBlobChunk{}).Where("run_id=? AND blob_id=?", id, "legacy").Count(&chunks)
	if chunks == 0 {
		t.Fatal("history-protected chunks deleted")
	}
}

func TestStorageReclaimWithoutArtifactHistoryTableKeepsLegacyBehavior(t *testing.T) {
	s, id, plan, _ := migrationFixture(t, false)
	if err := s.DB.Migrator().DropTable("run_artifact_history"); err != nil {
		t.Fatal(err)
	}
	var artifact StoragePlan
	for _, e := range plan.Entries {
		if e.Kind == "artifact" {
			artifact.Entries = append(artifact.Entries, e)
		}
	}
	artifact.ID = "no-history-plan"
	artifact.Version = plan.Version
	artifact.StoreID = plan.StoreID
	artifact.Operation = "reclaim"
	if _, err := s.StorageReclaim(t.Context(), artifact, StorageOptions{Apply: true, Batch: 10}); err != nil {
		t.Fatal(err)
	}
	var blobs int64
	s.DB.Model(&runArtifactBlobRow{}).Where("run_id=? AND id=?", id, "legacy").Count(&blobs)
	if blobs != 1 {
		t.Fatal("legacy behavior changed")
	}
}

func TestStorageReclaimHistoryProtectsExternalObject(t *testing.T) {
	s, id, plan, _ := migrationFixture(t, false)
	if err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS run_artifact_history (id TEXT PRIMARY KEY, run_id TEXT, artifact_id TEXT, blob_id TEXT, created_at DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorageMigrate(t.Context(), plan, StorageOptions{Apply: true, Batch: 10, Observation: time.Hour}); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.StorageInventory(t.Context(), id, 100)
	if err != nil {
		t.Fatal(err)
	}
	var a StorageEntry
	for _, e := range fresh.Entries {
		if e.Kind == "artifact" {
			a = e
		}
	}
	if a.ObjectID == "" {
		t.Fatal("artifact did not migrate")
	}
	if err := s.DB.Exec(`INSERT INTO run_artifact_history(id,run_id,artifact_id,blob_id) VALUES(?,?,?,?)`, "h2", id, "artifact", a.ArtifactID).Error; err != nil {
		t.Fatal(err)
	}
	rp, err := s.StorageReclaimPlan(t.Context(), id, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rp.Entries {
		if e.Kind == "artifact" {
			if _, err := s.StorageReclaim(t.Context(), StoragePlan{ID: "object-history", Version: rp.Version, StoreID: rp.StoreID, Operation: "reclaim", Entries: []StorageEntry{e}}, StorageOptions{Apply: true, Batch: 1}); !errors.Is(err, ErrStorageBusy) {
				t.Fatal("history-protected object reclaimed", err)
			}
		}
	}
}
