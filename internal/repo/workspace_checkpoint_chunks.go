package repo

import (
	"agentflow/internal/checkpointpolicy"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"time"
)

const workspaceCheckpointChunkBytes = 4 << 20
const workspaceCheckpointArchiveBytes = 512 << 20
const workspaceCheckpointInlineBytes = 12 << 20

type workspaceCheckpointChunk struct {
	RunID     string `gorm:"primaryKey;size:64"`
	ArchiveID string `gorm:"primaryKey;size:64"`
	Sequence  int    `gorm:"primaryKey"`
	Data      []byte `gorm:"type:mediumblob"`
	CreatedAt time.Time
}

func (workspaceCheckpointChunk) TableName() string { return "run_workspace_checkpoint_chunks" }

// SaveWorkspaceCheckpointStream writes only to the configured file store. SQL
// payloads below are retained exclusively for legacy reads.
func (r *RunsRepo) SaveWorkspaceCheckpointStream(runID, token string, now time.Time, source io.Reader) error {
	return r.saveWorkspaceCheckpointFile(context.Background(), runID, token, now, source)
}

func (r *RunsRepo) OpenWorkspaceCheckpointArchive(runID string) (io.ReadCloser, error) {
	return r.pinStorageRead(context.Background(), runID, func() (io.ReadCloser, error) { return r.openWorkspaceCheckpointArchive(runID) })
}
func (r *RunsRepo) openWorkspaceCheckpointArchive(runID string) (io.ReadCloser, error) {
	limits, err := checkpointpolicy.Load()
	if err != nil {
		return nil, err
	}
	var item WorkspaceCheckpoint
	if err := r.DB.Omit("archive").Where("run_id = ?", runID).Take(&item).Error; err != nil {
		return nil, err
	}
	if item.StorageReclaimedAt != nil {
		return nil, ErrStorageReclaimed
	}
	if item.StorageObjectID != "" {
		return r.openWorkspaceCheckpointFile(item)
	}
	if item.ArchiveID == "" {
		var physical struct{ Size int64 }
		if err := r.DB.Model(&WorkspaceCheckpoint{}).Select("LENGTH(archive) AS size").Where("run_id = ?", runID).Take(&physical).Error; err != nil {
			return nil, err
		}
		if physical.Size > min(limits.Archive, checkpointpolicy.LegacyArchive) {
			return nil, fmt.Errorf("legacy inline checkpoint exceeds read budget")
		}
		if err := r.DB.Select("archive").Where("run_id = ?", runID).Take(&item).Error; err != nil {
			return nil, err
		}
		if len(item.Archive) == 0 {
			return nil, fmt.Errorf("该任务尚无可恢复的工作区快照；未保存的历史文件无法恢复")
		}
		sum := sha256.Sum256(item.Archive)
		if hex.EncodeToString(sum[:]) != item.SHA256 {
			return nil, fmt.Errorf("工作区快照校验失败")
		}
		return io.NopCloser(bytes.NewReader(item.Archive)), nil
	}
	if item.ArchiveBytes <= 0 || item.ArchiveBytes > min(limits.Archive, checkpointpolicy.LegacyArchive) || item.ArchiveChunks != int((item.ArchiveBytes+workspaceCheckpointChunkBytes-1)/workspaceCheckpointChunkBytes) || len(item.SHA256) != 64 {
		return nil, fmt.Errorf("工作区快照校验失败：invalid manifest")
	}
	reader := &workspaceCheckpointReader{repo: r, manifest: item, hash: sha256.New()}
	return io.NopCloser(reader), nil
}

type workspaceCheckpointReader struct {
	repo     *RunsRepo
	manifest WorkspaceCheckpoint
	hash     hash.Hash
	err      error
	next     int
	read     int64
	buffer   []byte
}

func (r *workspaceCheckpointReader) Read(data []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if len(data) == 0 {
		return 0, nil
	}
	if len(r.buffer) == 0 {
		if r.read == r.manifest.ArchiveBytes {
			return 0, io.EOF
		}
		var chunk workspaceCheckpointChunk
		if err := r.repo.DB.Where("run_id = ? AND archive_id = ? AND sequence = ?", r.manifest.RunID, r.manifest.ArchiveID, r.next).Take(&chunk).Error; err != nil {
			return 0, fmt.Errorf("read checkpoint chunk %d: %w", r.next, err)
		}
		expected := min(int64(workspaceCheckpointChunkBytes), r.manifest.ArchiveBytes-r.read)
		if int64(len(chunk.Data)) != expected {
			return 0, fmt.Errorf("invalid checkpoint chunk size")
		}
		r.buffer = chunk.Data
		r.next++
	}
	n := copy(data, r.buffer)
	r.hash.Write(data[:n])
	r.buffer = r.buffer[n:]
	r.read += int64(n)
	if r.read == r.manifest.ArchiveBytes && hex.EncodeToString(r.hash.Sum(nil)) != r.manifest.SHA256 {
		r.err = fmt.Errorf("工作区快照校验失败")
		return n, r.err
	}
	return n, nil
}
