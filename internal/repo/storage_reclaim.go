package repo

import (
	"context"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"os"
	"time"
)

var ErrStorageReclaimed = errors.New("workspace snapshot or artifact was explicitly reclaimed and is not recoverable")

type storageReclaimRow struct {
	ID         string `gorm:"primaryKey;size:64"`
	PlanID     string `gorm:"size:64;index"`
	RunID      string `gorm:"size:64;index"`
	Kind       string `gorm:"size:32"`
	ArtifactID string `gorm:"size:64"`
	ObjectID   string `gorm:"size:64;index"`
	ArchiveID  string `gorm:"size:64"`
	SHA256     string `gorm:"size:64"`
	Bytes      int64
	State      string `gorm:"size:32;index"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (storageReclaimRow) TableName() string { return "run_storage_reclaims" }

func artifactHistoryTableAvailable(db *gorm.DB) bool {
	return db.Migrator().HasTable("run_artifact_history")
}

func artifactBlobHistoryHeld(tx *gorm.DB, runID, blobID string) (bool, error) {
	if blobID == "" || !artifactHistoryTableAvailable(tx) {
		return false, nil
	}
	var n int64
	err := tx.Table("run_artifact_history").Where("run_id = ? AND blob_id = ?", runID, blobID).Count(&n).Error
	return n > 0, err
}

func artifactObjectHistoryHeld(tx *gorm.DB, runID, objectID string) (bool, error) {
	if objectID == "" || !artifactHistoryTableAvailable(tx) {
		return false, nil
	}
	var ids []string
	if err := tx.Model(&runArtifactBlobRow{}).Where("run_id = ? AND storage_object_id = ?", runID, objectID).Pluck("id", &ids).Error; err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return false, nil
	}
	var n int64
	err := tx.Table("run_artifact_history").Where("run_id = ? AND blob_id IN ?", runID, ids).Count(&n).Error
	return n > 0, err
}

func (r *RunsRepo) reclaimArtifactHistoryGuard(tx *gorm.DB, e StorageEntry) error {
	if e.Kind != "artifact" {
		return nil
	}
	held, err := artifactBlobHistoryHeld(tx, e.RunID, e.ArtifactID)
	if e.ObjectID != "" {
		held, err = artifactObjectHistoryHeld(tx, e.RunID, e.ObjectID)
	}
	if err != nil {
		return err
	}
	if held {
		return fmt.Errorf("artifact blob %s is referenced by run_artifact_history: %w", e.ArtifactID, ErrStorageBusy)
	}
	return nil
}

// Reclaim planning does not acquire leases or mutate the database. The reviewed
// plan can be narrowed to selected entries; apply revalidates every fingerprint.
func (r *RunsRepo) StorageReclaimPlan(ctx context.Context, run string, limit int) (StoragePlan, error) {
	plan, err := r.StorageInventory(ctx, run, limit)
	plan.Operation = "reclaim"
	return plan, err
}
func (r *RunsRepo) StorageReclaim(ctx context.Context, plan StoragePlan, opt StorageOptions) ([]StorageResult, error) {
	if err := r.checkStoragePlan(plan, "reclaim"); err != nil {
		return nil, err
	}
	return r.runStorageEntries(ctx, plan, opt, func(e StorageEntry) error { return r.reclaimStorageEntry(ctx, plan.ID, e) })
}
func (r *RunsRepo) reclaimStorageEntry(ctx context.Context, planID string, e StorageEntry) error {
	id := e.key()
	var receipt storageReclaimRow
	err := r.DB.Where("id = ?", id).Take(&receipt).Error
	if err == nil && receipt.State == "complete" {
		return nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	guard, err := r.beginStorageGuard(ctx, e.RunID, "maintenance", e.ObjectID)
	if err != nil {
		return fmt.Errorf("reclaim owner guard: %w", err)
	}
	defer guard.Close()
	if receipt.State != "marked" {
		if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := guard.fence(tx); err != nil {
				return err
			}
			if err := r.validateStorageEntry(tx, e); err != nil {
				return err
			}
			if err := r.reclaimArtifactHistoryGuard(tx, e); err != nil {
				return err
			}
			now, err := storageClock(tx)
			if err != nil {
				return err
			}
			var busy int64
			if err := tx.Model(&storageTransferRow{}).Where("run_id = ? AND state = ?", e.RunID, "copying").Count(&busy).Error; err != nil {
				return err
			}
			if busy > 0 {
				return fmt.Errorf("reclaim gate 1: %w", ErrStorageBusy)
			}
			if err := tx.Model(&storageTransferRow{}).Where("run_id = ? AND ((state IN ?) OR (state = ? AND retain_until > ?))", e.RunID, []string{"copying", "purging"}, "published_dual", now).Count(&busy).Error; err != nil {
				return err
			}
			if busy > 0 {
				return fmt.Errorf("reclaim gate 2: %w", ErrStorageBusy)
			}

			if e.ObjectID != "" {
				if err := r.reclaimArtifactHistoryGuard(tx, e); err != nil {
					return err
				}
				// Only this exact current manifest may reference the object. Another
				// manifest, backup/transfer hold, or foreign object prevents deletion.
				var a, b int64
				if err := tx.Model(&WorkspaceCheckpoint{}).Where("storage_object_id = ?", e.ObjectID).Count(&a).Error; err != nil {
					return err
				}
				if err := tx.Model(&runArtifactBlobRow{}).Where("storage_object_id = ?", e.ObjectID).Count(&b).Error; err != nil {
					return err
				}
				if a+b != 1 {
					return fmt.Errorf("object reference count %d: %w", a+b, ErrStorageBusy)
				}
				if err := tx.Model(&storageTransferRow{}).Where("target_id = ? AND state <> ? AND retain_until > ?", e.ObjectID, "reclaimed", now).Count(&busy).Error; err != nil {
					return err
				}
				if busy > 0 {
					return fmt.Errorf("object rollback hold: %w", ErrStorageBusy)
				}
				var object storageObjectRow
				if err := r.locking(tx).Where("id = ?", e.ObjectID).Take(&object).Error; err != nil {
					return err
				}
				if object.StoreID != r.checkpointStoreID || object.Kind != e.Kind || object.SHA256 != e.SHA256 || object.CompressedBytes != e.Bytes || object.State != "live" {
					return ErrRunDecisionStale
				}
				if err := tx.Model(&object).Update("state", "reclaimed").Error; err != nil {
					return err
				}
			}
			if e.Kind == "checkpoint" {
				if e.ArchiveID == "" {
					if err := tx.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", e.RunID).Update("archive", nil).Error; err != nil {
						return err
					}
				} else {
					if err := tx.Where("run_id = ? AND archive_id = ?", e.RunID, e.ArchiveID).Delete(&workspaceCheckpointChunk{}).Error; err != nil {
						return err
					}
				}
				if !e.Retained {
					if err := tx.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", e.RunID).Updates(map[string]any{"storage_reclaimed_at": now, "storage_generation": e.Generation + 1, "saved_at": nil, "sha256": "", "restore_status": "failed", "restore_error": ErrStorageReclaimed.Error(), "error": ErrStorageReclaimed.Error()}).Error; err != nil {
						return err
					}
				}
			} else {
				if err := tx.Where("run_id = ? AND blob_id = ?", e.RunID, e.ArtifactID).Delete(&runArtifactBlobChunk{}).Error; err != nil {
					return err
				}
				if err := tx.Model(&runArtifactBlobRow{}).Where("run_id = ? AND id = ?", e.RunID, e.ArtifactID).Updates(map[string]any{"storage_reclaimed_at": now, "storage_generation": e.Generation + 1}).Error; err != nil {
					return err
				}
			}
			receipt = storageReclaimRow{ID: id, PlanID: planID, RunID: e.RunID, Kind: e.Kind, ArtifactID: e.ArtifactID, ObjectID: e.ObjectID, ArchiveID: e.ArchiveID, SHA256: e.SHA256, Bytes: e.Bytes, State: "marked", CreatedAt: now}
			if err := tx.Create(&receipt).Error; err != nil {
				return err
			}
			// Transfer history remains auditable but is never treated as recovery.
			return tx.Model(&storageTransferRow{}).Where("id = ? OR (target_id <> '' AND target_id = ?)", e.sourceKey(), e.ObjectID).Update("state", "reclaimed").Error
		}); err != nil {
			return err
		}
	}
	// A marked receipt survives unlink failure/crash. Reads already fail closed;
	// retry removes only the recorded immutable ID, never a newer generation.
	if e.ObjectID != "" {
		if err := guard.check(ctx); err != nil {
			return err
		}
		// Recheck immediately before unlink as well as before marking. This
		// covers a retry after a marked receipt and a history row committed
		// while the filesystem operation was interrupted.
		if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return r.reclaimArtifactHistoryGuard(tx, e)
		}); err != nil {
			return err
		}
		root, err := r.openStorageRoot()
		if err != nil {
			return err
		}
		defer root.Close()
		suffix := workspaceCheckpointFileSuffix
		prefix := workspaceCheckpointFilePrefix
		if e.Kind == "artifact" {
			suffix = runArtifactFileSuffix
			prefix = runArtifactFilePrefix
		}
		if !isStoredFileID(receipt.ObjectID, prefix) {
			return fmt.Errorf("invalid recorded object ID")
		}
		name := receipt.ObjectID + suffix
		info, err := root.Lstat(name)
		if err == nil && !storageRegularFile(info) {
			return fmt.Errorf("refusing non-regular reclaim target")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := syncStorageDirectory(root); err != nil {
				return err
			}
		}
	}
	if e.Kind == "artifact" {
		if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return r.reclaimArtifactHistoryGuard(tx, e) }); err != nil {
			return err
		}
	}
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guard.fence(tx); err != nil {
			return err
		}
		return tx.Model(&receipt).Update("state", "complete").Error
	})
}
