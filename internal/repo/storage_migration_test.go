package repo

import (
	"agentflow/internal/runtime"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"
	"time"
)

func migrationFixture(t *testing.T, chunked bool) (*Store, string, StoragePlan, []byte) {
	t.Helper()
	s, id, token := externalTestRun(t)
	archive := runtime.EmptyWorkspaceCheckpoint()
	if err := seedLegacyCheckpoint(s, id, archive, chunked); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWorkspaceUse(id, token, time.Now().UTC(), nil, ""); err != nil {
		t.Fatal(err)
	}
	body := []byte("legacy artifact")
	hash := sha256.Sum256(body)
	if err := s.DB.Create(&runArtifactBlobRow{RunID: id, ID: "legacy", Size: int64(len(body)), Digest: hex.EncodeToString(hash[:])}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&runArtifactBlobChunk{RunID: id, BlobID: "legacy", Data: body}).Error; err != nil {
		t.Fatal(err)
	}
	plan, err := s.StorageInventory(t.Context(), id, 100)
	if err != nil {
		t.Fatal(err)
	}
	return s, id, plan, archive
}
func TestStorageMigrationDryRunCopyVerifyAndExplicitPurge(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(map[bool]string{false: "inline", true: "chunked"}[chunked], func(t *testing.T) {
			s, id, plan, archive := migrationFixture(t, chunked)
			var before int64
			s.DB.Model(&storageJobRow{}).Count(&before)
			if _, err := s.StorageMigrate(t.Context(), plan, StorageOptions{}); err != nil {
				t.Fatal(err)
			}
			var after int64
			s.DB.Model(&storageJobRow{}).Count(&after)
			if before != after {
				t.Fatal("dry-run wrote jobs")
			}
			opt := StorageOptions{Apply: true, Batch: 10, Observation: time.Hour}
			if _, err := s.StorageMigrate(t.Context(), plan, opt); err != nil {
				t.Fatal(err)
			}
			if _, err := s.StorageMigrate(t.Context(), plan, opt); err != nil {
				t.Fatal("resume", err)
			}
			got, err := s.WorkspaceCheckpointArchive(id)
			if err != nil || !bytes.Equal(got, archive) {
				t.Fatal("bytes not identical", err)
			}
			published, _ := s.WorkspaceCheckpoint(id)
			if published.ArchiveChunks != 0 {
				t.Fatal("external manifest retained SQL chunk count")
			}
			_, reader, err := s.OpenArtifactBlob(t.Context(), id, "legacy")
			if err != nil {
				t.Fatal(err)
			}
			got, err = io.ReadAll(reader)
			reader.Close()
			if err != nil || string(got) != "legacy artifact" {
				t.Fatal(err)
			}
			if _, err := s.StorageVerify(t.Context(), plan, opt); err != nil {
				t.Fatal(err)
			}
			if _, err := s.StorageLegacyPurge(t.Context(), plan, opt); err == nil {
				t.Fatal("purge enabled by default")
			}
			opt.PurgeEnabled = true
			opt.BackupID = "test-paired-backup"
			if _, err := s.StorageLegacyPurge(t.Context(), plan, opt); err == nil {
				t.Fatal("purged before observation deadline")
			}
			past := time.Now().Add(-time.Hour)
			s.DB.Model(&storageTransferRow{}).Where("run_id = ?", id).Update("retain_until", past)
			if _, err := s.StorageLegacyPurge(t.Context(), plan, opt); err != nil {
				t.Fatal(err)
			}
			if _, err := s.StorageLegacyPurge(t.Context(), plan, opt); err != nil {
				t.Fatal("purge resume", err)
			}
			var cp WorkspaceCheckpoint
			s.DB.Where("run_id = ?", id).Take(&cp)
			if len(cp.Archive) != 0 {
				t.Fatal("inline not cleared")
			}
			for _, table := range []string{"run_workspace_checkpoint_chunks", "run_artifact_blob_chunks"} {
				var n int64
				s.DB.Table(table).Where("run_id = ?", id).Count(&n)
				if n != 0 {
					t.Fatal(table, n)
				}
			}
			got, err = s.WorkspaceCheckpointArchive(id)
			if err != nil || !bytes.Equal(got, archive) {
				t.Fatal("file recovery after purge", err)
			}
		})
	}
}
func TestStorageMigrationRejectsPinsLeaseHoldStaleAndCorruption(t *testing.T) {
	s, id, plan, _ := migrationFixture(t, false)
	opt := StorageOptions{Apply: true, Batch: 10, Observation: time.Hour}
	reader, err := s.OpenWorkspaceCheckpointArchive(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorageMigrate(t.Context(), plan, opt); err == nil {
		t.Fatal("migration ignored read pin")
	}
	reader.Close()
	now := time.Now().UTC()
	hold := storageJobRow{ID: "backup-test", Kind: "backup", OwnerID: id, Phase: "active", CreatedAt: now}
	s.DB.Create(&hold)
	if _, err := s.StorageMigrate(t.Context(), plan, opt); err == nil {
		t.Fatal("backup hold ignored")
	}
	s.DB.Model(&hold).Update("phase", "closed")
	token, err := s.BeginWorkspaceUse(id, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorageMigrate(t.Context(), plan, opt); err == nil {
		t.Fatal("workspace lease ignored")
	}
	s.FinishWorkspaceUse(id, token, now, nil, "")
	s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("archive", []byte("corrupt"))
	if _, err := s.StorageMigrate(t.Context(), plan, opt); err == nil {
		t.Fatal("corrupt source accepted")
	}
	var cp WorkspaceCheckpoint
	s.DB.Where("run_id = ?", id).Take(&cp)
	if cp.StorageObjectID != "" {
		t.Fatal("corrupt source published")
	}
	plan.StoreID = "other-store"
	if _, err := s.StorageMigrate(t.Context(), plan, opt); err == nil {
		t.Fatal("foreign plan accepted")
	}
}
func TestStorageMaintenanceFencesWritersAndExpiredReaders(t *testing.T) {
	s, id, _, _ := migrationFixture(t, true)
	guard, err := s.beginStorageGuard(t.Context(), id, "maintenance", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginWorkspaceUse(id, time.Now()); err == nil {
		t.Fatal("writer entered maintenance")
	}
	if _, err := s.OpenWorkspaceCheckpointArchive(id); err == nil {
		t.Fatal("reader entered maintenance")
	}
	guard.Close()
	reader, err := s.OpenWorkspaceCheckpointArchive(id)
	if err != nil {
		t.Fatal(err)
	}
	pin := reader.(*storagePinnedReader)
	pin.guard.deadline = time.Now().Add(-time.Second)
	if _, err := io.Copy(io.Discard, reader); err == nil {
		t.Fatal("expired pin read bytes")
	}
	reader.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.StorageInventory(ctx, id, 100); err == nil {
		t.Fatal("cancel ignored")
	}
}

func TestStorageMigrationExcludesRunnerLocalAndExpired(t *testing.T) {
	for _, locator := range []string{"rc1legacy-local", expiredCheckpoint} {
		t.Run(locator, func(t *testing.T) {
			s, id, plan, _ := migrationFixture(t, false)
			if err := s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("archive_id", locator).Error; err != nil {
				t.Fatal(err)
			}
			inventory, err := s.StorageInventory(t.Context(), id, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range inventory.Entries {
				if entry.Kind == "checkpoint" {
					t.Fatal("local checkpoint treated as SQL", entry)
				}
			}
			for i := range plan.Entries {
				if plan.Entries[i].Kind == "checkpoint" {
					plan.Entries[i].ArchiveID = locator
				}
			}
			if _, err := s.StorageMigrate(t.Context(), plan, StorageOptions{Apply: true, Batch: 10}); err == nil {
				t.Fatal("unsupported source migrated")
			}
		})
	}
}
