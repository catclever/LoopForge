package repo

import (
	"context"
	"errors"
	"fmt"
	"io"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

const (
	runArtifactFilePrefix = "artifact-"
	runArtifactFileSuffix = ".blob"
)

func (r *RunsRepo) saveArtifactFile(ctx context.Context, runID, id string, source io.Reader) (domain.ArtifactBlob, error) {
	existing, err := r.ArtifactBlob(ctx, runID, id)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return existing, err
	}
	object, err := r.stageStorageObject(ctx, "artifact", runID+":"+id, source, domain.MaxSOPArtifactBytes, true)
	if err != nil {
		return domain.ArtifactBlob{}, err
	}
	row := runArtifactBlobRow{RunID: runID, ID: id, Size: object.CompressedBytes, Digest: object.SHA256, StorageObjectID: object.ID, StorageGeneration: 1}
	err = r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := r.takeRunForUpdate(tx, runID); err != nil {
			return err
		}
		var prior runArtifactBlobRow
		err := tx.Where("run_id = ? AND id = ?", runID, id).Take(&prior).Error
		if err == nil {
			row = prior
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return publishStorageMetadata(tx, object.ID)
	})
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return r.ArtifactBlob(ctx, runID, id)
	}
	if err != nil {
		return domain.ArtifactBlob{}, err
	}
	return row.blob(), nil
}

// Existing inline-artifact overflow conversion runs inside the run transaction.
// It has an already materialized, bounded (20 MiB) body; use that transaction for
// metadata, but never fall back to SQL chunk data. The streamed upload path
// above does all file I/O before acquiring the run lock.
func (r *RunsRepo) saveArtifactBlob(tx *gorm.DB, runID, id string, source io.Reader) (domain.ArtifactBlob, error) {
	var prior runArtifactBlobRow
	err := tx.Where("run_id = ? AND id = ?", runID, id).Take(&prior).Error
	if err == nil {
		return prior.blob(), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ArtifactBlob{}, err
	}
	local := *r
	local.deps = &deps{DB: tx}
	object, err := local.stageStorageObject(tx.Statement.Context, "artifact", runID+":"+id, source, domain.MaxSOPArtifactBytes, true)
	if err != nil {
		return domain.ArtifactBlob{}, err
	}
	row := runArtifactBlobRow{RunID: runID, ID: id, Size: object.CompressedBytes, Digest: object.SHA256, StorageObjectID: object.ID, StorageGeneration: 1}
	if err := tx.Create(&row).Error; err != nil {
		return domain.ArtifactBlob{}, err
	}
	return row.blob(), publishStorageMetadata(tx, object.ID)
}

func (r *RunsRepo) openArtifactFile(row runArtifactBlobRow) (io.ReadCloser, error) {
	if !isStoredFileID(row.StorageObjectID, runArtifactFilePrefix) || row.Size < 0 || row.Size > domain.MaxSOPArtifactBytes {
		return nil, fmt.Errorf("invalid external artifact manifest")
	}
	return r.openStorageObject(row.StorageObjectID, "artifact", row.Size, row.Digest)
}
