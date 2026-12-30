package repo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorageReclaimLegacyAndExternalPlanApplyIdempotency(t *testing.T) {
	for _, external := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "external"}[external], func(t *testing.T) {
			s, id, _, _ := migrationFixture(t, true)
			if external {
				plan, err := s.StorageInventory(t.Context(), id, 100)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.StorageMigrate(t.Context(), plan, StorageOptions{Apply: true, Batch: 10, Observation: time.Hour}); err != nil {
					t.Fatal(err)
				}
				s.DB.Model(&storageTransferRow{}).Where("run_id = ?", id).Update("retain_until", time.Now().UTC().Add(-time.Hour))
			}

			plan, err := s.StorageReclaimPlan(t.Context(), id, 100)
			if err != nil {
				t.Fatal(err)
			}
			var before int64
			s.DB.Model(&storageReclaimRow{}).Count(&before)
			if _, err := s.StorageReclaim(t.Context(), plan, StorageOptions{}); err != nil {
				t.Fatal(err)
			}
			var after int64
			s.DB.Model(&storageReclaimRow{}).Count(&after)
			if before != after {
				t.Fatal("dry-run mutated audit")
			}
			if _, err := s.StorageReclaim(t.Context(), plan, StorageOptions{Apply: true, Batch: 10}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.WorkspaceCheckpointArchive(id); !errors.Is(err, ErrStorageReclaimed) {
				t.Fatal("checkpoint still recoverable", err)
			}
			if _, err := s.ArtifactBlob(t.Context(), id, "legacy"); !errors.Is(err, ErrStorageReclaimed) {
				t.Fatal("artifact still valid", err)
			}
			cp, _ := s.WorkspaceCheckpoint(id)
			if cp.SavedAt != nil || cp.SHA256 != "" || cp.StorageReclaimedAt == nil {
				t.Fatal("legacy validity markers retained")
			}
			for _, entry := range plan.Entries {
				if entry.ObjectID != "" {
					suffix := workspaceCheckpointFileSuffix
					if entry.Kind == "artifact" {
						suffix = runArtifactFileSuffix
					}
					if _, err := os.Stat(filepath.Join(s.checkpointDir, entry.ObjectID+suffix)); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("file retained", err)
					}
				}
			}
			if _, err := s.StorageReclaim(t.Context(), plan, StorageOptions{Apply: true, Batch: 10}); err != nil {
				t.Fatal("idempotency", err)
			}
			// A stale applied plan cannot erase a newly captured generation.
			token, err := s.BeginWorkspaceUse(id, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			data := []byte("new generation")
			if err := s.SaveWorkspaceCheckpoint(id, token, time.Now(), data); err != nil {
				t.Fatal(err)
			}
			s.FinishWorkspaceUse(id, token, time.Now(), nil, "")
			if _, err := s.StorageReclaim(t.Context(), plan, StorageOptions{Apply: true, Batch: 10}); err != nil {
				t.Fatal(err)
			}
			got, err := s.WorkspaceCheckpointArchive(id)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("stale plan erased new generation", err)
			}
		})
	}
}
func TestStorageReclaimRefusesReadersRestoresHoldsAndMigration(t *testing.T) {
	s, id, plan, _ := migrationFixture(t, false)
	plan.Operation = "reclaim"
	opt := StorageOptions{Apply: true, Batch: 10}
	reader, err := s.OpenWorkspaceCheckpointArchive(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorageReclaim(t.Context(), plan, opt); err == nil {
		t.Fatal("read pin ignored")
	}
	reader.Close()
	s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("restore_status", "restoring")
	if _, err := s.StorageReclaim(t.Context(), plan, opt); err == nil {
		t.Fatal("restore ignored")
	}
	s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("restore_status", "")
	job := storageJobRow{ID: "backup-hold", Kind: "backup", OwnerID: id, Phase: "active"}
	s.DB.Create(&job)
	if _, err := s.StorageReclaim(t.Context(), plan, opt); err == nil {
		t.Fatal("backup ignored")
	}
	s.DB.Model(&job).Update("phase", "closed")
	transfer := storageTransferRow{ID: "copy-in-flight", RunID: id, State: "copying"}
	s.DB.Create(&transfer)
	if _, err := s.StorageReclaim(t.Context(), plan, opt); err == nil {
		t.Fatal("migration ignored")
	}
	s.DB.Model(&transfer).Update("state", "cancelled")
	stale := plan
	stale.Entries = append([]StorageEntry(nil), plan.Entries...)
	stale.Entries[0].Generation++
	if _, err := s.StorageReclaim(t.Context(), stale, opt); err == nil {
		t.Fatal("stale plan ignored")
	}
}
