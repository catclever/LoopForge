package repo

import (
	"context"
	"database/sql"
	"errors"
	"io"

	"agentflow/internal/domain"
)

const artifactBlobChunkBytes = 4 << 20

type runArtifactBlobRow struct {
	RunID             string `gorm:"primaryKey;size:64"`
	ID                string `gorm:"primaryKey;size:64"`
	Size              int64
	Digest            string `gorm:"size:64"`
	StorageObjectID   string `gorm:"column:storage_object_id;size:64;index;default:null"`
	StorageGeneration int64  `gorm:"not null;default:0"`
}

func (runArtifactBlobRow) TableName() string { return "run_artifact_blobs" }

type runArtifactBlobChunk struct {
	RunID    string `gorm:"primaryKey;size:64"`
	BlobID   string `gorm:"primaryKey;size:64"`
	Sequence int    `gorm:"primaryKey;autoIncrement:false"`
	Data     []byte `gorm:"type:mediumblob"`
}

func (runArtifactBlobChunk) TableName() string { return "run_artifact_blob_chunks" }

func (r *RunsRepo) SaveArtifactBlob(ctx context.Context, runID, id string, source io.Reader) (domain.ArtifactBlob, error) {
	return r.saveArtifactFile(ctx, runID, id, source)
}

func (row runArtifactBlobRow) blob() domain.ArtifactBlob {
	return domain.ArtifactBlob{ID: row.ID, Size: row.Size, SHA256: row.Digest}
}

func (r *RunsRepo) ArtifactBlob(ctx context.Context, runID, id string) (domain.ArtifactBlob, error) {
	var row runArtifactBlobRow
	err := r.DB.WithContext(ctx).Where("run_id = ? AND id = ?", runID, id).Take(&row).Error
	return row.blob(), err
}

func (r *RunsRepo) OpenArtifactBlob(ctx context.Context, runID, id string) (domain.ArtifactBlob, io.ReadCloser, error) {
	var row runArtifactBlobRow
	if err := r.DB.WithContext(ctx).Where("run_id = ? AND id = ?", runID, id).Take(&row).Error; err != nil {
		return domain.ArtifactBlob{}, nil, err
	}
	blob := row.blob()
	if row.StorageObjectID != "" {
		body, err := r.openArtifactFile(row)
		return blob, body, err
	}
	rows, err := r.DB.WithContext(ctx).Model(&runArtifactBlobChunk{}).Select("data").
		Where("run_id = ? AND blob_id = ?", runID, id).Order("sequence").Rows()
	if err != nil {
		return blob, nil, err
	}
	return blob, &artifactBlobReader{rows: rows, remaining: blob.Size}, nil
}

type artifactBlobReader struct {
	rows      *sql.Rows
	chunk     []byte
	remaining int64
}

func (r *artifactBlobReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.chunk) == 0 {
		if !r.rows.Next() {
			if err := r.rows.Err(); err != nil {
				return 0, err
			}
			if r.remaining != 0 {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, io.EOF
		}
		if err := r.rows.Scan(&r.chunk); err != nil {
			return 0, err
		}
		if len(r.chunk) == 0 || int64(len(r.chunk)) > r.remaining {
			return 0, errors.New("invalid artifact chunk size")
		}
	}
	n := copy(p, r.chunk)
	r.chunk = r.chunk[n:]
	r.remaining -= int64(n)
	return n, nil
}

func (r *artifactBlobReader) Close() error { return r.rows.Close() }
