package repo

import (
	"agentflow/internal/domain"
	"agentflow/internal/runtime"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"io"
	"time"
)

type storageTransferRow struct {
	ID              string `gorm:"primaryKey;size:64"`
	Kind            string `gorm:"size:32"`
	RunID           string `gorm:"size:64;index"`
	ArtifactID      string `gorm:"size:64"`
	SourceArchiveID string `gorm:"size:64"`
	SourceSHA256    string `gorm:"size:64"`
	SourceBytes     int64
	SourceChunks    int
	TargetID        string `gorm:"size:64;index"`
	State           string `gorm:"size:32;index"`
	RetainUntil     time.Time
	VerifiedAt      *time.Time
	PurgedSequence  int
	BackupID        string `gorm:"size:128"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (storageTransferRow) TableName() string { return "run_storage_transfers" }

type StorageEntry struct {
	Kind       string `json:"kind"`
	RunID      string `json:"runId"`
	ArtifactID string `json:"artifactId,omitempty"`
	Generation int64  `json:"generation"`
	ObjectID   string `json:"objectId,omitempty"`
	ArchiveID  string `json:"archiveId,omitempty"`
	SHA256     string `json:"sha256"`
	Bytes      int64  `json:"bytes"`
	Chunks     int    `json:"chunks"`
	Retained   bool   `json:"retained,omitempty"`
}

func (e StorageEntry) key() string {
	b, _ := json.Marshal(e)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (e StorageEntry) sourceKey() string {
	e.Generation = 0
	e.ObjectID = ""
	e.Retained = false
	return e.key()
}

type StoragePlan struct {
	Version   int            `json:"version"`
	ID        string         `json:"id"`
	StoreID   string         `json:"storeId"`
	Operation string         `json:"operation"`
	CreatedAt time.Time      `json:"createdAt"`
	Entries   []StorageEntry `json:"entries"`
}
type StorageOptions struct {
	Apply        bool
	Batch        int
	RateBytes    int64
	Observation  time.Duration
	PurgeEnabled bool
	BackupID     string
}
type StorageResult struct {
	Entry  StorageEntry `json:"entry"`
	Status string       `json:"status"`
	Error  string       `json:"error,omitempty"`
}

// Inventory includes current manifests and retained legacy generations captured
// by PR1. Only metadata is materialized; payloads are never loaded for planning.
func (r *RunsRepo) StorageInventory(ctx context.Context, run string, limit int) (StoragePlan, error) {
	plan := StoragePlan{Version: 1, StoreID: r.checkpointStoreID, Operation: "migrate", CreatedAt: time.Now().UTC()}
	var err error
	plan.ID, err = storageID("plan-")
	if err != nil {
		return plan, err
	}
	if limit <= 0 || limit > 10000 {
		return plan, fmt.Errorf("inventory limit must be 1..10000")
	}
	q := r.DB.WithContext(ctx)
	if run != "" {
		q = q.Where("run_id = ?", run)
	}
	var checkpoints []WorkspaceCheckpoint
	if err := q.Omit("archive").Order("run_id").Limit(limit + 1).Find(&checkpoints).Error; err != nil {
		return plan, err
	}
	if len(checkpoints) > limit {
		return plan, fmt.Errorf("inventory exceeds limit; filter --run or raise --limit")
	}
	seen := map[string]bool{}
	add := func(e StorageEntry) {
		key := e.sourceKey()
		if !seen[key] {
			plan.Entries = append(plan.Entries, e)
			seen[key] = true
		}
	}
	for _, cp := range checkpoints {
		if cp.StorageReclaimedAt != nil || cp.SavedAt == nil || cp.SHA256 == "" || cp.RunnerLocal() || cp.Expired() {
			continue
		}
		size, err := storageCheckpointBytes(r.DB, cp)
		if err != nil {
			return plan, err
		}
		add(StorageEntry{Kind: "checkpoint", RunID: cp.RunID, Generation: cp.StorageGeneration, ObjectID: cp.StorageObjectID, ArchiveID: cp.ArchiveID, SHA256: cp.SHA256, Bytes: size, Chunks: cp.ArchiveChunks})
	}
	q = r.DB.WithContext(ctx)
	if run != "" {
		q = q.Where("run_id = ?", run)
	}
	var artifacts []runArtifactBlobRow
	if err := q.Order("run_id,id").Limit(limit + 1).Find(&artifacts).Error; err != nil {
		return plan, err
	}
	if len(artifacts) > limit {
		return plan, fmt.Errorf("artifact inventory exceeds limit")
	}
	for _, a := range artifacts {
		if a.StorageReclaimedAt != nil {
			continue
		}
		add(StorageEntry{Kind: "artifact", RunID: a.RunID, ArtifactID: a.ID, Generation: a.StorageGeneration, ObjectID: a.StorageObjectID, SHA256: a.Digest, Bytes: a.Size, Chunks: int((a.Size + artifactBlobChunkBytes - 1) / artifactBlobChunkBytes)})
	}
	var jobs []storageJobRow
	q = r.DB.WithContext(ctx).Where("owner_type = ? AND source_sha256 <> ?", "checkpoint", "")
	if run != "" {
		q = q.Where("owner_id = ?", run)
	}
	if err := q.Limit(limit + 1).Find(&jobs).Error; err != nil {
		return plan, err
	}
	if len(jobs) > limit {
		return plan, fmt.Errorf("retained inventory exceeds limit")
	}
	for _, j := range jobs {
		var count int64
		q := r.DB.Model(&workspaceCheckpointChunk{}).Where("run_id = ? AND archive_id = ?", j.OwnerID, j.SourceArchiveID)
		if j.SourceArchiveID != "" {
			if err := q.Count(&count).Error; err != nil {
				return plan, err
			}
		} else {
			if err := r.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ? AND LENGTH(archive) > 0", j.OwnerID).Count(&count).Error; err != nil {
				return plan, err
			}
		}
		if count > 0 {
			if j.SourceArchiveID == "" && j.SourceBytes == 0 {
				var size struct{ Bytes int64 }
				if err := r.DB.Model(&WorkspaceCheckpoint{}).Select("LENGTH(archive) AS bytes").Where("run_id = ?", j.OwnerID).Scan(&size).Error; err != nil {
					return plan, err
				}
				j.SourceBytes = size.Bytes
			}
			add(StorageEntry{Kind: "checkpoint", RunID: j.OwnerID, ArchiveID: j.SourceArchiveID, SHA256: j.SourceSHA256, Bytes: j.SourceBytes, Chunks: j.SourceChunks, Retained: true})
		}
	}
	if len(plan.Entries) > limit {
		return plan, fmt.Errorf("combined inventory exceeds limit")
	}
	return plan, nil
}
func (r *RunsRepo) checkStoragePlan(plan StoragePlan, operation string) error {
	if plan.Version != 1 || plan.StoreID == "" || plan.StoreID != r.checkpointStoreID || plan.Operation != operation || len(plan.Entries) > 10000 {
		return fmt.Errorf("plan version/store/operation mismatch")
	}
	seen := map[string]bool{}
	for _, e := range plan.Entries {
		if e.RunID == "" || e.Kind != "checkpoint" && e.Kind != "artifact" || e.Kind == "artifact" && e.ArtifactID == "" || e.Bytes < 0 || e.Bytes > workspaceCheckpointArchiveBytes {
			return fmt.Errorf("invalid plan entry")
		}
		if seen[e.key()] {
			return fmt.Errorf("duplicate plan entry")
		}
		seen[e.key()] = true
	}
	return nil
}
func (r *RunsRepo) validateStorageEntry(tx *gorm.DB, e StorageEntry) error {
	if e.Kind == "checkpoint" {
		var cp WorkspaceCheckpoint
		if err := tx.Omit("archive").Where("run_id = ?", e.RunID).Take(&cp).Error; err != nil {
			return err
		}
		if cp.RunnerLocal() || cp.Expired() {
			return fmt.Errorf("Runner-local/expired checkpoint is not a SQL or platform-file source")
		}
		if e.Retained {
			var n int64
			err := tx.Model(&storageJobRow{}).Where("owner_id = ? AND owner_type = ? AND source_sha256 = ? AND source_archive_id = ? AND (source_bytes = ? OR (source_bytes = 0 AND source_archive_id = '')) AND source_chunks = ?", e.RunID, "checkpoint", e.SHA256, e.ArchiveID, e.Bytes, e.Chunks).Count(&n).Error
			if err != nil {
				return err
			}
			if n == 0 || cp.ArchiveID != e.ArchiveID {
				return ErrRunDecisionStale
			}
			return nil
		}
		size, err := storageCheckpointBytes(tx, cp)
		if err != nil {
			return err
		}
		if cp.StorageReclaimedAt != nil {
			return ErrStorageReclaimed
		}
		if cp.StorageGeneration != e.Generation || cp.StorageObjectID != e.ObjectID || cp.SHA256 != e.SHA256 || size != e.Bytes || cp.ArchiveID != e.ArchiveID || cp.ArchiveChunks != e.Chunks {
			return ErrRunDecisionStale
		}
	} else {
		var row runArtifactBlobRow
		if err := tx.Where("run_id = ? AND id = ?", e.RunID, e.ArtifactID).Take(&row).Error; err != nil {
			return err
		}
		if row.StorageReclaimedAt != nil {
			return ErrStorageReclaimed
		}
		if row.StorageGeneration != e.Generation || row.StorageObjectID != e.ObjectID || row.Digest != e.SHA256 || row.Size != e.Bytes {
			return ErrRunDecisionStale
		}
	}
	return nil
}
func (r *RunsRepo) openStorageSource(ctx context.Context, e StorageEntry) (io.ReadCloser, error) {
	if e.ObjectID != "" {
		if e.Kind == "checkpoint" {
			return r.openStorageObject(e.ObjectID, e.Kind, e.Bytes, e.SHA256)
		}
		return r.openStorageObject(e.ObjectID, e.Kind, e.Bytes, e.SHA256)
	}
	if e.Kind == "artifact" {
		var count int64
		if err := r.DB.Model(&runArtifactBlobChunk{}).Where("run_id = ? AND blob_id = ?", e.RunID, e.ArtifactID).Count(&count).Error; err != nil {
			return nil, err
		}
		if count != int64((e.Bytes+artifactBlobChunkBytes-1)/artifactBlobChunkBytes) {
			return nil, fmt.Errorf("legacy artifact chunk count mismatch")
		}
		return r.openLegacyArtifact(ctx, runArtifactBlobRow{RunID: e.RunID, ID: e.ArtifactID, Size: e.Bytes, Digest: e.SHA256}), nil
	}
	if e.ArchiveID != "" {
		var count int64
		if err := r.DB.Model(&workspaceCheckpointChunk{}).Where("run_id = ? AND archive_id = ?", e.RunID, e.ArchiveID).Count(&count).Error; err != nil {
			return nil, err
		}
		if count != int64(e.Chunks) {
			return nil, fmt.Errorf("legacy checkpoint chunk count mismatch")
		}
		if e.Chunks != int((e.Bytes+workspaceCheckpointChunkBytes-1)/workspaceCheckpointChunkBytes) {
			return nil, fmt.Errorf("invalid legacy chunk manifest")
		}
		return io.NopCloser(&workspaceCheckpointReader{repo: r, manifest: WorkspaceCheckpoint{RunID: e.RunID, ArchiveID: e.ArchiveID, ArchiveBytes: e.Bytes, ArchiveChunks: e.Chunks, SHA256: e.SHA256}, hash: sha256.New()}), nil
	}
	var row WorkspaceCheckpoint
	if err := r.DB.WithContext(ctx).Select("archive").Where("run_id = ?", e.RunID).Take(&row).Error; err != nil {
		return nil, err
	}
	sum := sha256.Sum256(row.Archive)
	if int64(len(row.Archive)) != e.Bytes || hex.EncodeToString(sum[:]) != e.SHA256 {
		return nil, fmt.Errorf("legacy inline checksum/size mismatch")
	}
	return io.NopCloser(bytes.NewReader(row.Archive)), nil
}

type storageRateReader struct {
	io.Reader
	ctx     context.Context
	guard   *storageGuard
	rate    int64
	started time.Time
	bytes   int64
}

func (r *storageRateReader) Read(p []byte) (int, error) {
	if err := r.guard.check(r.ctx); err != nil {
		return 0, err
	}
	if r.rate > 0 {
		delay := time.Duration(float64(r.bytes)/float64(r.rate)*float64(time.Second)) - time.Since(r.started)
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-r.ctx.Done():
				return 0, r.ctx.Err()
			case <-timer.C:
			}
		}
	}
	if err := r.guard.check(r.ctx); err != nil {
		return 0, err
	}
	n, err := r.Reader.Read(p)
	r.bytes += int64(n)
	return n, err
}
func (r *RunsRepo) StorageMigrate(ctx context.Context, plan StoragePlan, opt StorageOptions) ([]StorageResult, error) {
	if err := r.checkStoragePlan(plan, "migrate"); err != nil {
		return nil, err
	}
	if opt.Observation == 0 {
		opt.Observation = 14 * 24 * time.Hour
	}
	if opt.Observation < time.Hour {
		return nil, fmt.Errorf("observation must be at least one hour")
	}
	return r.runStorageEntries(ctx, plan, opt, func(e StorageEntry) error { return r.migrateStorageEntry(ctx, e, opt) })
}
func (r *RunsRepo) runStorageEntries(ctx context.Context, plan StoragePlan, opt StorageOptions, fn func(StorageEntry) error) ([]StorageResult, error) {
	if opt.Batch <= 0 {
		opt.Batch = 5
	}
	if opt.Batch > 100 {
		return nil, fmt.Errorf("batch exceeds 100")
	}
	results := []StorageResult{}
	var failures []error
	for _, e := range plan.Entries {
		if len(results) >= opt.Batch {
			break
		}
		if err := ctx.Err(); err != nil {
			return results, err
		}
		result := StorageResult{Entry: e, Status: "dry-run"}
		if opt.Apply {
			err := fn(e)
			if err != nil {
				result.Status = "blocked"
				result.Error = err.Error()
				failures = append(failures, err)
			} else {
				result.Status = "complete"
			}
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}
func (r *RunsRepo) migrateStorageEntry(ctx context.Context, e StorageEntry, opt StorageOptions) error {
	if e.ObjectID != "" {
		return r.verifyStorageEntry(ctx, e)
	}
	guard, err := r.beginStorageGuard(ctx, e.RunID, "maintenance", "")
	if err != nil {
		return err
	}
	defer guard.Close()
	var transfer storageTransferRow
	err = r.DB.Where("id = ?", e.sourceKey()).Take(&transfer).Error
	if err == nil && transfer.State != "copying" {
		// Restart after publication/ack loss is idempotent and revalidates the file.
		return r.verifyTransfer(ctx, transfer, guard)
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err := r.validateStorageEntry(r.DB, e); err != nil {
		return err
	}
	now := time.Now().UTC()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		transfer = storageTransferRow{ID: e.sourceKey(), Kind: e.Kind, RunID: e.RunID, ArtifactID: e.ArtifactID, SourceArchiveID: e.ArchiveID, SourceSHA256: e.SHA256, SourceBytes: e.Bytes, SourceChunks: e.Chunks, State: "copying", RetainUntil: now.Add(opt.Observation), CreatedAt: now}
		if err := r.DB.Create(&transfer).Error; err != nil {
			return err
		}
	}
	source, err := r.openStorageSource(ctx, e)
	if err != nil {
		return err
	}
	defer source.Close()
	rate := &storageRateReader{Reader: source, ctx: ctx, guard: guard, rate: opt.RateBytes, started: time.Now()}
	limit := int64(workspaceCheckpointArchiveBytes)
	if e.Kind == "artifact" {
		limit = domain.MaxSOPArtifactBytes
	}
	object, err := r.stageStorageObject(ctx, e.Kind, e.RunID, rate, limit, e.Kind == "artifact")
	if err != nil {
		return err
	}
	if object.SHA256 != e.SHA256 || object.CompressedBytes != e.Bytes {
		return fmt.Errorf("migration copied bytes differ from source")
	}
	if e.Kind == "checkpoint" {
		if err := r.validateMigratedCheckpoint(ctx, object); err != nil {
			return err
		}
	}
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guard.fence(tx); err != nil {
			return err
		}
		if err := r.validateStorageEntry(tx, e); err != nil {
			return err
		}
		if !e.Retained {
			var res *gorm.DB
			if e.Kind == "checkpoint" {
				res = tx.Model(&WorkspaceCheckpoint{}).Where("run_id = ? AND storage_generation = ?", e.RunID, e.Generation).Updates(map[string]any{"storage_object_id": object.ID, "storage_generation": e.Generation + 1, "archive_chunks": 0})
			} else {
				res = tx.Model(&runArtifactBlobRow{}).Where("run_id = ? AND id = ? AND storage_generation = ?", e.RunID, e.ArtifactID, e.Generation).Updates(map[string]any{"storage_object_id": object.ID, "storage_generation": e.Generation + 1})
			}
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrRunDecisionStale
			}
		}
		if err := publishStorageMetadata(tx, object.ID); err != nil {
			return err
		}
		publishedAt, err := storageClock(tx)
		if err != nil {
			return err
		}
		return tx.Model(&transfer).Updates(map[string]any{"target_id": object.ID, "state": "published_dual", "verified_at": publishedAt, "retain_until": publishedAt.Add(opt.Observation)}).Error
	})
}
func (r *RunsRepo) verifyTransfer(ctx context.Context, t storageTransferRow, guards ...*storageGuard) error {
	reader, err := r.openStorageObject(t.TargetID, t.Kind, t.SourceBytes, t.SourceSHA256)
	if err != nil {
		return err
	}
	defer reader.Close()
	var source io.Reader = checkpointFileContextReader{ctx, reader}
	if len(guards) > 0 {
		source = &storageRateReader{Reader: reader, ctx: ctx, guard: guards[0], started: time.Now()}
	}
	_, err = io.Copy(io.Discard, source)
	return err
}
func (r *RunsRepo) verifyStorageEntry(ctx context.Context, e StorageEntry) error {
	guard, err := r.beginStorageGuard(ctx, e.RunID, "read", e.ObjectID)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err := r.validateStorageEntry(r.DB, e); err != nil {
		return err
	}
	reader, err := r.openStorageSource(ctx, e)
	if err != nil {
		return err
	}
	defer reader.Close()
	_, err = io.Copy(io.Discard, &storageRateReader{Reader: reader, ctx: ctx, guard: guard, started: time.Now()})
	return err
}
func (r *RunsRepo) StorageVerify(ctx context.Context, plan StoragePlan, opt StorageOptions) ([]StorageResult, error) {
	if err := r.checkStoragePlan(plan, "migrate"); err != nil {
		return nil, err
	}
	return r.runStorageEntries(ctx, plan, opt, func(e StorageEntry) error {
		var transfer storageTransferRow
		err := r.DB.Where("id = ?", e.sourceKey()).Take(&transfer).Error
		if err == nil && transfer.TargetID != "" {
			guard, err := r.beginStorageGuard(ctx, e.RunID, "read", transfer.TargetID)
			if err != nil {
				return err
			}
			defer guard.Close()
			return r.verifyTransfer(ctx, transfer, guard)
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return r.verifyStorageEntry(ctx, e)
	})
}

func (r *RunsRepo) validateMigratedCheckpoint(ctx context.Context, object storageObjectRow) error {
	source, err := r.openStoredFile(object.ID+workspaceCheckpointFileSuffix, object.CompressedBytes, object.SHA256)
	if err != nil {
		return err
	}
	defer source.Close()
	return runtime.ValidateWorkspaceCheckpointFrom(checkpointFileContextReader{ctx, source})
}

// StorageLegacyPurge is disabled unless both the caller and operator enable it.
// Each transaction deletes at most four legacy chunks and advances the cursor.
func (r *RunsRepo) StorageLegacyPurge(ctx context.Context, plan StoragePlan, opt StorageOptions) ([]StorageResult, error) {
	if err := r.checkStoragePlan(plan, "migrate"); err != nil {
		return nil, err
	}
	if opt.Apply && (!opt.PurgeEnabled || opt.BackupID == "" || len(opt.BackupID) > 128) {
		return nil, fmt.Errorf("legacy purge requires enablement, --apply and a verified paired-backup ID")
	}
	return r.runStorageEntries(ctx, plan, opt, func(e StorageEntry) error {
		guard, err := r.beginStorageGuard(ctx, e.RunID, "maintenance", "")
		if err != nil {
			return err
		}
		defer guard.Close()
		var transfer storageTransferRow
		if err := r.DB.Where("id = ?", e.sourceKey()).Take(&transfer).Error; err != nil {
			return err
		}
		if transfer.State == "purged" {
			return nil
		}
		if transfer.State != "published_dual" && transfer.State != "purging" {
			return fmt.Errorf("source is not verified/published")
		}
		if transfer.RetainUntil.After(time.Now().UTC()) || transfer.VerifiedAt == nil {
			return fmt.Errorf("observation/verification gate not complete")
		}
		if err := r.verifyTransfer(ctx, transfer, guard); err != nil {
			return err
		}
		sourceEntry := StorageEntry{Kind: transfer.Kind, RunID: transfer.RunID, ArtifactID: transfer.ArtifactID, ArchiveID: transfer.SourceArchiveID, SHA256: transfer.SourceSHA256, Bytes: transfer.SourceBytes, Chunks: transfer.SourceChunks}
		if transfer.State != "purging" {
			source, err := r.openStorageSource(ctx, sourceEntry)
			if err != nil {
				return err
			}
			_, readErr := io.Copy(io.Discard, &storageRateReader{Reader: source, ctx: ctx, guard: guard, rate: opt.RateBytes, started: time.Now()})
			closeErr := source.Close()
			if err := errors.Join(readErr, closeErr); err != nil {
				return err
			}
		}
		for {
			if err := guard.check(ctx); err != nil {
				return err
			}
			done := false
			err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := guard.fence(tx); err != nil {
					return err
				}
				// The current owner must still have a valid external recovery path.
				if transfer.Kind == "checkpoint" {
					var current WorkspaceCheckpoint
					if err := tx.Omit("archive").Where("run_id = ?", e.RunID).Take(&current).Error; err != nil {
						return err
					}
					if current.StorageObjectID == "" || current.ArchiveID != transfer.SourceArchiveID {
						return ErrRunDecisionStale
					}
				} else {
					var current runArtifactBlobRow
					if err := tx.Where("run_id = ? AND id = ?", e.RunID, e.ArtifactID).Take(&current).Error; err != nil {
						return err
					}
					if current.StorageObjectID != transfer.TargetID {
						return ErrRunDecisionStale
					}
				}
				if transfer.Kind == "checkpoint" && transfer.SourceArchiveID == "" {
					if err := tx.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", e.RunID).Update("archive", nil).Error; err != nil {
						return err
					}
					done = true
				} else {
					table := "run_workspace_checkpoint_chunks"
					query := tx.Table(table).Where("run_id = ? AND archive_id = ?", e.RunID, transfer.SourceArchiveID)
					if transfer.Kind == "artifact" {
						table = "run_artifact_blob_chunks"
						query = tx.Table(table).Where("run_id = ? AND blob_id = ?", e.RunID, e.ArtifactID)
					}
					var sequences []int
					if err := query.Where("sequence >= ?", transfer.PurgedSequence).Order("sequence").Limit(4).Pluck("sequence", &sequences).Error; err != nil {
						return err
					}
					if len(sequences) > 0 {
						if err := query.Where("sequence IN ?", sequences).Delete(nil).Error; err != nil {
							return err
						}
						transfer.PurgedSequence = sequences[len(sequences)-1] + 1
					}
					done = len(sequences) < 4
				}
				state := "purging"
				if done {
					state = "purged"
				}
				return tx.Model(&transfer).Updates(map[string]any{"state": state, "purged_sequence": transfer.PurgedSequence, "backup_id": opt.BackupID}).Error
			})
			if err != nil {
				return err
			}
			if done {
				return nil
			}
			transfer.State = "purging"
		}
	})
}

func storageCheckpointBytes(tx *gorm.DB, cp WorkspaceCheckpoint) (int64, error) {
	if cp.StorageObjectID != "" || cp.ArchiveID != "" {
		return cp.ArchiveBytes, nil
	}
	var result struct{ Bytes int64 }
	err := tx.Model(&WorkspaceCheckpoint{}).Select("COALESCE(LENGTH(archive),0) AS bytes").Where("run_id = ?", cp.RunID).Scan(&result).Error
	return result.Bytes, err
}
