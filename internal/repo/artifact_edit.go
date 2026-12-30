package repo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const artifactInlineLimit = 1 << 20

var (
	ErrArtifactEditConflict         = errors.New("artifact edit conflict")
	ErrArtifactWorkspaceUnavailable = errors.New("artifact workspace unavailable")
	ErrArtifactPathUnsafe           = errors.New("artifact path is outside workspace")
)

type ArtifactVersion struct {
	ID, SHA256, MediaType, Path, BlobID, Source, Actor, Reason string
	Size                                                       int64
	CreatedAt                                                  time.Time
}
type ArtifactEditOptions struct {
	Actor, Reason, Source string
	Workspace             string
}

func safeArtifactPath(root, repositoryDir, rel string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", ErrArtifactWorkspaceUnavailable
	}
	joined := filepath.Join(repositoryDir, rel)
	clean := filepath.Clean(joined)
	if clean == "." || filepath.IsAbs(repositoryDir) || filepath.IsAbs(rel) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", ErrArtifactPathUnsafe
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(root); err != nil {
		return "", ErrArtifactWorkspaceUnavailable
	}
	target := filepath.Join(root, clean)
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", ErrArtifactWorkspaceUnavailable
	}
	realParent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", ErrArtifactWorkspaceUnavailable
	}
	realTarget := filepath.Join(realParent, filepath.Base(target))
	relRoot, err := filepath.Rel(realRoot, realTarget)
	if err != nil || relRoot == ".." || strings.HasPrefix(relRoot, ".."+string(os.PathSeparator)) {
		return "", ErrArtifactPathUnsafe
	}
	if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", ErrArtifactPathUnsafe
	}
	return target, nil
}

func (r *RunsRepo) EditArtifact(ctx context.Context, runID, artifactID, base, content string) (domain.Artifact, ArtifactVersion, error) {
	return r.EditArtifactWithOptions(ctx, runID, artifactID, base, content, ArtifactEditOptions{Source: "manual_edit"})
}

func (r *RunsRepo) EditArtifactWithOptions(ctx context.Context, runID, artifactID, base, content string, opts ArtifactEditOptions) (domain.Artifact, ArtifactVersion, error) {
	if strings.TrimSpace(base) == "" {
		return domain.Artifact{}, ArtifactVersion{}, ErrArtifactEditConflict
	}
	var row runArtifactRow
	if err := r.DB.WithContext(ctx).Where("run_id=? AND id=?", runID, artifactID).Take(&row).Error; err != nil {
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	run, ok := r.Run(runID)
	if !ok {
		return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
	}
	root := opts.Workspace
	if root == "" {
		if run.ExecutionContext.ExecutionRunnerID != "" {
			return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
		}
		ownerID := strings.TrimSpace(run.ExecutionContext.WorkspaceRunID)
		if ownerID != "" && ownerID != run.ID {
			owner, err := r.RunHeader(ownerID)
			if err != nil || owner.ExecutionContext.ProjectID != run.ExecutionContext.ProjectID || owner.IsPersonalWorkspace() || !owner.WorkspaceCleanedAt.IsZero() {
				return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
			}
			if owner.WorkspaceRoot == "" {
				owner.WorkspaceRoot = run.WorkspaceRoot
			}
			run = owner
		}
		if run.ExecutionContext.ExecutionRunnerID != "" || !run.WorkspaceCleanedAt.IsZero() {
			return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
		}
		root = runtime.NewManager(run.WorkspaceRoot).RunWorkspace(run.ID)
	}
	target, err := safeArtifactPath(root, row.RepositoryDir, row.Path)
	if err != nil {
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	old, err := os.ReadFile(target)
	if err != nil {
		return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
	}
	st, err := os.Stat(target)
	if err != nil || !st.Mode().IsRegular() {
		return domain.Artifact{}, ArtifactVersion{}, ErrArtifactWorkspaceUnavailable
	}
	h := sha256.Sum256([]byte(content))
	digest := hex.EncodeToString(h[:])
	mediaType := mime.TypeByExtension(filepath.Ext(row.Path))
	if mediaType == "" {
		mediaType = http.DetectContentType([]byte(content))
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".artifact-edit-")
	if err != nil {
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(st.Mode()); err == nil {
		_, err = tmp.WriteString(content)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	if opts.Source == "" {
		opts.Source = "manual_edit"
	}
	now := time.Now().UTC()
	versionID := uuid.NewString()
	hist := runArtifactVersionRow{ID: versionID, ArtifactID: artifactID, RunID: runID, SHA256: row.SHA256, SizeBytes: int64(len(old)), MediaType: row.MediaType, Path: row.Path, Content: row.Content, BlobID: row.BlobID, Actor: opts.Actor, Reason: opts.Reason, Source: opts.Source, Created: &now}
	var newBlobID string
	replaced := false
	err = r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, e := r.takeRunForUpdate(tx, runID); e != nil {
			return e
		}
		var current runArtifactRow
		if e := tx.Where("run_id=? AND id=?", runID, artifactID).Take(&current).Error; e != nil {
			return e
		}
		if !strings.EqualFold(current.SHA256, base) {
			return ErrArtifactEditConflict
		}
		if e := tx.Create(&hist).Error; e != nil {
			return e
		}
		values := map[string]any{"sha256": digest, "size_bytes": int64(len(content)), "media_type": mediaType}
		if len(content) <= artifactInlineLimit && utf8.ValidString(content) {
			values["content"] = content
			values["blob_id"] = ""
		} else {
			newBlobID = "artifact-edit-" + uuid.NewString()
			local := *r
			local.deps = &deps{DB: tx}
			if _, e := local.saveArtifactBlob(tx, runID, newBlobID, strings.NewReader(content)); e != nil {
				return e
			}
			values["content"] = ""
			values["blob_id"] = newBlobID
		}
		if e := tx.Model(&runArtifactRow{}).Where("run_id=? AND id=? AND sha256=?", runID, artifactID, base).Updates(values).Error; e != nil {
			return e
		}
		if err := os.Rename(tmpName, target); err != nil {
			return err
		}
		replaced = true
		return nil
	})
	if err != nil {
		if replaced {
			_ = restoreArtifactFile(target, old, st.Mode())
		}
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	row.Content = content
	row.SHA256 = digest
	row.SizeBytes = int64(len(content))
	row.MediaType = mediaType
	row.BlobID = newBlobID
	return artifactFromRow(row, true), toArtifactVersion(hist), nil
}

func restoreArtifactFile(target string, content []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(target), ".artifact-restore-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(content)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, target)
}

func toArtifactVersion(v runArtifactVersionRow) ArtifactVersion {
	var t time.Time
	if v.Created != nil {
		t = *v.Created
	}
	return ArtifactVersion{ID: v.ID, SHA256: v.SHA256, Size: v.SizeBytes, MediaType: v.MediaType, Path: v.Path, BlobID: v.BlobID, Actor: v.Actor, Reason: v.Reason, Source: v.Source, CreatedAt: t}
}
func (r *RunsRepo) ArtifactVersions(ctx context.Context, runID, artifactID string) ([]ArtifactVersion, error) {
	var rows []runArtifactVersionRow
	err := r.DB.WithContext(ctx).Where("run_id=? AND artifact_id=?", runID, artifactID).Order("created_at desc").Find(&rows).Error
	out := make([]ArtifactVersion, len(rows))
	for i := range rows {
		out[i] = toArtifactVersion(rows[i])
	}
	return out, err
}
func (r *RunsRepo) RestoreArtifactVersion(ctx context.Context, runID, artifactID, versionID, base string) (domain.Artifact, ArtifactVersion, error) {
	return r.RestoreArtifactVersionWithOptions(ctx, runID, artifactID, versionID, base, ArtifactEditOptions{})
}

func (r *RunsRepo) RestoreArtifactVersionWithOptions(ctx context.Context, runID, artifactID, versionID, base string, opts ArtifactEditOptions) (domain.Artifact, ArtifactVersion, error) {
	var v runArtifactVersionRow
	if err := r.DB.WithContext(ctx).Where("run_id=? AND artifact_id=? AND id=?", runID, artifactID, versionID).Take(&v).Error; err != nil {
		return domain.Artifact{}, ArtifactVersion{}, err
	}
	content := v.Content
	if content == "" && v.BlobID != "" {
		_, body, err := r.OpenArtifactBlob(ctx, runID, v.BlobID)
		if err != nil {
			return domain.Artifact{}, ArtifactVersion{}, err
		}
		defer body.Close()
		b, err := io.ReadAll(body)
		if err != nil {
			return domain.Artifact{}, ArtifactVersion{}, err
		}
		content = string(b)
	}
	opts.Source = "restore"
	opts.Reason = "restore historical version " + versionID
	return r.EditArtifactWithOptions(ctx, runID, artifactID, base, content, opts)
}
