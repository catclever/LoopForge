package repo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"time"

	"agentflow/internal/domain"
)

const artifactBlobChunkBytes = 4 << 20

type runArtifactBlobRow struct {
	StorageReclaimedAt *time.Time
	RunID              string `gorm:"primaryKey;size:64"`
	ID                 string `gorm:"primaryKey;size:64"`
	Size               int64
	Digest             string `gorm:"size:64"`
	StorageObjectID    string `gorm:"column:storage_object_id;size:64;index;default:null"`
	StorageGeneration  int64  `gorm:"not null;default:0"`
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
	if err == nil && row.StorageReclaimedAt != nil {
		return domain.ArtifactBlob{}, ErrStorageReclaimed
	}
	return row.blob(), err
}

func (r *RunsRepo) OpenArtifactBlob(ctx context.Context, runID, id string) (domain.ArtifactBlob, io.ReadCloser, error) {
	var blob domain.ArtifactBlob
	reader, err := r.pinStorageRead(ctx, runID, func() (io.ReadCloser, error) {
		var row runArtifactBlobRow
		if err := r.DB.WithContext(ctx).Where("run_id = ? AND id = ?", runID, id).Take(&row).Error; err != nil {
			return nil, err
		}
		if row.StorageReclaimedAt != nil {
			return nil, ErrStorageReclaimed
		}
		blob = row.blob()
		if row.StorageObjectID != "" {
			return r.openArtifactFile(row)
		}
		return r.openLegacyArtifact(ctx, row), nil
	})
	return blob, reader, err
}
func (r *RunsRepo) openLegacyArtifact(ctx context.Context, row runArtifactBlobRow) io.ReadCloser {
	return io.NopCloser(&artifactBlobReader{repo: r, ctx: ctx, row: row, remaining: row.Size, sum: sha256.New()})
}

type artifactBlobReader struct {
	repo      *RunsRepo
	ctx       context.Context
	row       runArtifactBlobRow
	remaining int64
	sequence  int
	chunk     []byte
	sum       hash.Hash
	done      bool
}

func (r *artifactBlobReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.done {
		return 0, io.EOF
	}
	if len(r.chunk) == 0 && r.remaining > 0 {
		var chunk runArtifactBlobChunk
		if err := r.repo.DB.WithContext(r.ctx).Where("run_id = ? AND blob_id = ? AND sequence = ?", r.row.RunID, r.row.ID, r.sequence).Take(&chunk).Error; err != nil {
			return 0, err
		}
		if len(chunk.Data) == 0 || int64(len(chunk.Data)) > r.remaining || len(chunk.Data) > artifactBlobChunkBytes {
			return 0, errors.New("invalid artifact chunk size")
		}
		r.chunk = chunk.Data
		r.sequence++
	}
	n := copy(p, r.chunk)
	r.chunk = r.chunk[n:]
	r.remaining -= int64(n)
	r.sum.Write(p[:n])
	if r.remaining == 0 {
		if hex.EncodeToString(r.sum.Sum(nil)) != r.row.Digest {
			return n, errors.New("legacy artifact checksum mismatch")
		}
		r.done = true
		return n, io.EOF
	}
	return n, nil
}
