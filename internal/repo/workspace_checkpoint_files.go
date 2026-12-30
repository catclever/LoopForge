package repo

// File publication follows Tencent/LoopForge PR #1817, narrowed to immutable
// writes and legacy SQL reads. No migration, retirement or garbage collection.
import (
	"agentflow/internal/checkpointpolicy"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

const (
	workspaceCheckpointFilePrefix = "file-"
	workspaceCheckpointFileSuffix = ".tar.gz"
	workspaceCheckpointTempPrefix = "agentflow-checkpoint-save-"
)

func isStoredFileID(id, prefix string) bool {
	if len(id) != len(prefix)+48 || id[:len(prefix)] != prefix {
		return false
	}
	_, err := hex.DecodeString(id[len(prefix):])
	return err == nil
}

func (r *RunsRepo) CreateWorkspaceCheckpointTempFile() (*os.File, error) {
	root, err := r.openStorageRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	id, err := storageID(workspaceCheckpointTempPrefix)
	if err != nil {
		return nil, err
	}
	return root.OpenFile(id, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func (r *RunsRepo) SaveCapturedWorkspaceCheckpoint(ctx context.Context, runID, token string, capture func(*os.File) error) error {
	file, err := r.CreateWorkspaceCheckpointTempFile()
	if err != nil {
		return err
	}
	defer func() { file.Close(); os.Remove(file.Name()) }()
	if err := capture(file); err != nil {
		return err
	}
	return r.PublishWorkspaceCheckpointFile(ctx, runID, token, file)
}

func (r *RunsRepo) PublishWorkspaceCheckpointFile(ctx context.Context, runID, token string, file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return r.saveWorkspaceCheckpointFile(ctx, runID, token, time.Now().UTC(), file)
}

// All public checkpoint writers converge here. The old inline and chunk bytes
// are left untouched, even when a new manifest supersedes a legacy checkpoint.
func (r *RunsRepo) saveWorkspaceCheckpointFile(ctx context.Context, runID, token string, savedAt time.Time, source io.Reader) error {
	var before WorkspaceCheckpoint
	if err := r.DB.WithContext(ctx).Omit("archive").Where("run_id = ?", runID).Take(&before).Error; err != nil {
		return err
	}
	if before.LeaseToken != token || token == "" || before.LeaseUntil == nil || !before.LeaseUntil.After(time.Now().UTC()) {
		return ErrWorkspaceInUse
	}
	external := r.ExternalCheckpointStorage()
	limits, err := checkpointpolicy.LoadForStore(external)
	if err != nil {
		return err
	}
	if !external {
		limits = limits.Legacy()
	}
	object, err := r.stageStorageObject(ctx, "checkpoint", runID, source, limits.Archive, false)
	if err != nil {
		return err
	}
	err = r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := r.takeRunForUpdate(tx, runID); err != nil {
			return err
		}
		var current WorkspaceCheckpoint
		if err := r.locking(tx).Omit("archive").Where("run_id = ?", runID).Take(&current).Error; err != nil {
			return err
		}
		if current.LeaseToken != token || current.LeaseUntil == nil || !current.LeaseUntil.After(time.Now().UTC()) || current.StorageGeneration != before.StorageGeneration {
			return ErrWorkspaceInUse
		}
		// Preserve the legacy source metadata alongside the retained SQL bytes.
		if current.StorageObjectID == "" && current.SavedAt != nil {
			if err := tx.Model(&storageJobRow{}).Where("id = ?", object.ID).Updates(map[string]any{
				"source_archive_id": current.ArchiveID, "source_sha256": current.SHA256,
				"source_bytes": current.ArchiveBytes, "source_chunks": current.ArchiveChunks,
			}).Error; err != nil {
				return err
			}
		}
		values := map[string]any{
			"storage_reclaimed_at": nil, "storage_object_id": object.ID, "storage_generation": before.StorageGeneration + 1,
			"archive_bytes": object.CompressedBytes, "archive_chunks": 0, "sha256": object.SHA256,
			"saved_at": savedAt, "error": "", "save_failures": 0, "save_retry_at": nil,
		}
		if current.StorageReclaimedAt != nil {
			values["restore_status"], values["restore_error"], values["restore_started"] = "", "", nil
		}
		result := tx.Model(&WorkspaceCheckpoint{}).Where("run_id = ? AND lease_token = ? AND storage_generation = ?", runID, token, before.StorageGeneration).Updates(values)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrWorkspaceInUse
		}
		return publishStorageMetadata(tx, object.ID)
	})
	// A lost commit reply is ambiguous: do not remove the installed file or
	// overwrite job state on error. The prior or newly committed manifest is safe.
	return err
}

// stageStorageObject persists a prepared job before I/O, then installs and
// independently verifies immutable bytes before any business reference exists.
func (r *RunsRepo) stageStorageObject(ctx context.Context, kind, owner string, source io.Reader, limit int64, allowEmpty bool) (storageObjectRow, error) {
	var object storageObjectRow
	root, err := r.openStorageRoot()
	if err != nil {
		return object, err
	}
	defer root.Close()
	prefix, suffix, codec := runArtifactFilePrefix, runArtifactFileSuffix, "raw"
	if kind == "checkpoint" {
		prefix, suffix, codec = workspaceCheckpointFilePrefix, workspaceCheckpointFileSuffix, "gzip"
	}
	id, err := storageID(prefix)
	if err != nil {
		return object, err
	}
	now := time.Now().UTC()
	// Compound artifact keys may be 129 bytes (two 64-byte IDs and a colon).
	// Preserve the existing additive metadata column width with an opaque key.
	if len(owner) > 128 {
		key := sha256.Sum256([]byte(owner))
		owner = "owner-" + hex.EncodeToString(key[:])
	}
	job := storageJobRow{ID: id, Kind: "write", OwnerType: kind, OwnerID: owner, ObjectID: id, Phase: "staging", CreatedAt: now, UpdatedAt: now}
	if err := r.DB.WithContext(ctx).Create(&job).Error; err != nil {
		return object, err
	}
	name := id + ".part"
	f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return object, err
	}
	defer func() { f.Close(); root.Remove(name) }()
	limits, err := checkpointpolicy.LoadForStore(r.ExternalCheckpointStorage())
	if err != nil {
		return object, err
	}
	release, err := checkpointpolicy.Acquire(ctx, r.checkpointDir, limit, limits)
	if err != nil {
		return object, err
	}
	defer release()
	sum := sha256.New()
	size, err := io.Copy(io.MultiWriter(checkpointpolicy.Writer(ctx, f, r.checkpointDir, limits), sum), io.LimitReader(checkpointFileContextReader{ctx, source}, limit+1))
	if err != nil {
		return object, err
	}
	if size > limit && kind == "artifact" {
		return object, domain.ErrArtifactTooLarge
	}
	if size > limit || size == 0 && !allowEmpty {
		return object, fmt.Errorf("external %s exceeds size limit or is empty", kind)
	}
	if err := f.Sync(); err != nil {
		return object, err
	}
	if err := f.Close(); err != nil {
		return object, err
	}
	// Reserve a never-used destination with O_EXCL, then rename our stage over
	// our own reservation. Random IDs cannot overwrite an existing object.
	final := id + suffix
	reservation, err := root.OpenFile(final, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return object, err
	}
	if err := reservation.Close(); err != nil {
		return object, err
	}
	if err := root.Rename(name, final); err != nil {
		return object, err
	}
	if err := syncStorageDirectory(root); err != nil {
		return object, err
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	reader, err := r.openStoredFile(final, size, digest)
	if err != nil {
		return object, err
	}
	_, verifyErr := io.Copy(io.Discard, checkpointFileContextReader{ctx, reader})
	closeErr := reader.Close()
	if err := errors.Join(verifyErr, closeErr); err != nil {
		return object, err
	}
	object = storageObjectRow{ID: id, StoreID: r.checkpointStoreID, Kind: kind, FormatVersion: 1, Codec: codec, SHA256: digest, CompressedBytes: size, State: "prepared", CreatedAt: now, VerifiedAt: &now}
	if kind == "artifact" {
		object.LogicalBytes = size
	}
	if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&object).Error; err != nil {
			return err
		}
		return tx.Model(&storageJobRow{}).Where("id = ?", id).Updates(map[string]any{"phase": "prepared", "bytes_done": size}).Error
	}); err != nil {
		return storageObjectRow{}, err
	}
	return object, nil
}

func publishStorageMetadata(tx *gorm.DB, id string) error {
	if err := tx.Model(&storageObjectRow{}).Where("id = ?", id).Update("state", "live").Error; err != nil {
		return err
	}
	return tx.Model(&storageJobRow{}).Where("id = ?", id).Update("phase", "published").Error
}

func (r *RunsRepo) openWorkspaceCheckpointFile(item WorkspaceCheckpoint) (io.ReadCloser, error) {
	limits, err := checkpointpolicy.LoadForStore(r.ExternalCheckpointStorage())
	if err != nil {
		return nil, err
	}
	if !isStoredFileID(item.StorageObjectID, workspaceCheckpointFilePrefix) || item.ArchiveBytes <= 0 || item.ArchiveBytes > limits.Archive {
		return nil, fmt.Errorf("工作区快照校验失败：invalid external checkpoint manifest")
	}
	source, err := r.openStorageObject(item.StorageObjectID, "checkpoint", item.ArchiveBytes, item.SHA256)
	if err != nil {
		return nil, fmt.Errorf("工作区快照校验失败：%w", err)
	}
	return source, nil
}

func (r *RunsRepo) openStorageObject(id, kind string, size int64, digest string) (io.ReadCloser, error) {
	var object storageObjectRow
	if err := r.DB.Where("id = ?", id).Take(&object).Error; err != nil {
		return nil, err
	}
	if object.StoreID != r.checkpointStoreID || object.Kind != kind || object.State != "live" || object.CompressedBytes != size || object.SHA256 != digest || object.FormatVersion != 1 {
		return nil, fmt.Errorf("external storage object metadata mismatch")
	}
	suffix := runArtifactFileSuffix
	if kind == "checkpoint" {
		suffix = workspaceCheckpointFileSuffix
	}
	return r.openStoredFile(id+suffix, size, digest)
}

func (r *RunsRepo) openStoredFile(name string, size int64, digest string) (io.ReadCloser, error) {
	if filepath.Base(name) != name || size < 0 {
		return nil, fmt.Errorf("invalid stored object name or length")
	}
	expected, err := hex.DecodeString(digest)
	if err != nil || len(expected) != sha256.Size {
		return nil, fmt.Errorf("invalid stored object digest")
	}
	root, err := r.openStorageRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !storageRegularFile(info) || info.Size() != size {
		return nil, fmt.Errorf("invalid stored file size or mode")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !storageRegularFile(opened) || opened.Size() != size {
		file.Close()
		return nil, fmt.Errorf("stored file changed while opening")
	}
	return &storedFileReader{file: file, remaining: size, checksum: sha256.New(), digest: digest}, nil
}

type storedFileReader struct {
	file      *os.File
	remaining int64
	checksum  hash.Hash
	digest    string
	err       error
}

func (r *storedFileReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.file.Read(p[:min(int64(len(p)), r.remaining)])
	r.checksum.Write(p[:n])
	r.remaining -= int64(n)
	if r.remaining == 0 && (err == nil || err == io.EOF) {
		var extra [1]byte
		count, tailErr := r.file.Read(extra[:])
		if count != 0 || tailErr != io.EOF {
			r.err = fmt.Errorf("stored file grew or failed EOF verification")
		} else if !bytes.Equal(r.checksum.Sum(nil), mustDecodeDigest(r.digest)) {
			r.err = fmt.Errorf("stored file checksum mismatch")
		} else {
			r.err = io.EOF
		}
		return n, r.err
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		r.err = err
	}
	return n, err
}
func mustDecodeDigest(digest string) []byte { value, _ := hex.DecodeString(digest); return value }
func (r *storedFileReader) Close() error    { return r.file.Close() }

type checkpointFileContextReader struct {
	ctx context.Context
	io.Reader
}

func (r checkpointFileContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
