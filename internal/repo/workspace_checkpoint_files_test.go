package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func externalTestRun(t *testing.T) (*Store, string, string) {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	id := "external-test"
	if err := s.PutRun(domain.Run{ID: id, Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	token, err := s.BeginWorkspaceUse(id, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return s, id, token
}

// Fixtures model old SQL data without calling the now-external-only writer.
func seedLegacyCheckpoint(s *Store, id string, body []byte, chunked bool) error {
	digest := sha256.Sum256(body)
	values := map[string]any{"archive": body, "archive_id": "", "archive_bytes": len(body), "archive_chunks": 0, "sha256": hex.EncodeToString(digest[:]), "saved_at": time.Now().UTC(), "storage_object_id": nil}
	if chunked {
		count := 0
		for start := 0; start < len(body); start += workspaceCheckpointChunkBytes {
			part := body[start:min(start+workspaceCheckpointChunkBytes, len(body))]
			row := workspaceCheckpointChunk{RunID: id, ArchiveID: "legacy-fixture", Sequence: count, Data: part, CreatedAt: time.Now().UTC()}
			if err := s.DB.Create(&row).Error; err != nil {
				return err
			}
			count++
		}
		values["archive"], values["archive_id"], values["archive_chunks"] = nil, "legacy-fixture", count
	}
	return s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Updates(values).Error
}

func TestExternalCheckpointAndArtifactRoundTripKeepsSQLPayloadEmpty(t *testing.T) {
	s, id, token := externalTestRun(t)
	data := []byte("external checkpoint")
	if err := s.SaveWorkspaceCheckpointStream(id, token, time.Now().UTC(), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	var meta WorkspaceCheckpoint
	if err := s.DB.Where("run_id = ?", id).Take(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.StorageObjectID == "" || meta.StorageGeneration != 1 || len(meta.Archive) != 0 || meta.ArchiveChunks != 0 {
		t.Fatalf("manifest %+v", meta)
	}
	var chunks int64
	if err := s.DB.Model(&workspaceCheckpointChunk{}).Count(&chunks).Error; err != nil || chunks != 0 {
		t.Fatalf("SQL chunks=%d err=%v", chunks, err)
	}
	got, err := s.WorkspaceCheckpointArchive(id)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("roundtrip %q %v", got, err)
	}
	blob, err := s.SaveArtifactBlob(t.Context(), id, "artifact", strings.NewReader("artifact body"))
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.SaveArtifactBlob(t.Context(), id, "artifact", strings.NewReader("different retry body"))
	if err != nil || replay != blob {
		t.Fatal("idempotent artifact", replay, err)
	}
	if err := s.DB.Model(&runArtifactBlobChunk{}).Count(&chunks).Error; err != nil || chunks != 0 {
		t.Fatal(chunks, err)
	}
	_, reader, err := s.OpenArtifactBlob(t.Context(), id, "artifact")
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(reader)
	reader.Close()
	if err != nil || string(got) != "artifact body" {
		t.Fatal(string(got), err)
	}
	// A second repository instance reopens the same persistent store/DB.
	other := &RunsRepo{deps: s.deps}
	if err := other.ConfigureWorkspaceCheckpointDirectory(s.checkpointDir, ""); err != nil {
		t.Fatal(err)
	}
	got, err = other.WorkspaceCheckpointArchive(id)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("reopened", err)
	}
}

func TestLegacySQLReadsAndPreservation(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(map[bool]string{false: "inline", true: "chunks"}[chunked], func(t *testing.T) {
			s, id, token := externalTestRun(t)
			legacy := bytes.Repeat([]byte("old source"), (5<<20)/10)
			if err := seedLegacyCheckpoint(s, id, legacy, chunked); err != nil {
				t.Fatal(err)
			}
			before, _ := s.WorkspaceCheckpoint(id)
			got, err := s.WorkspaceCheckpointArchive(id)
			if err != nil || !bytes.Equal(got, legacy) {
				t.Fatal("SQL read", err)
			}
			if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("new file")); err != nil {
				t.Fatal(err)
			}
			var current WorkspaceCheckpoint
			s.DB.Where("run_id = ?", id).Take(&current)
			if !chunked && !bytes.Equal(current.Archive, legacy) {
				t.Fatal("inline payload cleared")
			}
			var chunks []workspaceCheckpointChunk
			s.DB.Where("run_id = ?", id).Order("sequence").Find(&chunks)
			if chunked {
				var original []byte
				for _, c := range chunks {
					original = append(original, c.Data...)
				}
				if !bytes.Equal(original, legacy) {
					t.Fatal("legacy chunks modified")
				}
			}
			if current.ArchiveID != before.ArchiveID {
				t.Fatal("legacy archive identifier changed")
			}
			var job storageJobRow
			s.DB.Where("id = ?", current.StorageObjectID).Take(&job)
			if job.SourceSHA256 != before.SHA256 || job.SourceChunks != before.ArchiveChunks {
				t.Fatal("legacy metadata not preserved", job)
			}
			got, err = s.WorkspaceCheckpointArchive(id)
			if err != nil || string(got) != "new file" {
				t.Fatal("external priority", err)
			}
			// Corruption must never silently recover an older SQL generation.
			os.WriteFile(filepath.Join(s.checkpointDir, current.StorageObjectID+workspaceCheckpointFileSuffix), []byte("bad file"), 0600)
			if _, err := s.WorkspaceCheckpointArchive(id); err == nil {
				t.Fatal("corrupt external object fell back to stale SQL")
			}
		})
	}
}

func TestLegacyArtifactReadAndEmptyExternalArtifact(t *testing.T) {
	s, id, _ := externalTestRun(t)
	body := []byte("legacy artifact")
	sum := sha256.Sum256(body)
	row := runArtifactBlobRow{RunID: id, ID: "legacy", Size: int64(len(body)), Digest: hex.EncodeToString(sum[:])}
	if err := s.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&runArtifactBlobChunk{RunID: id, BlobID: row.ID, Sequence: 0, Data: body}).Error; err != nil {
		t.Fatal(err)
	}
	_, reader, err := s.OpenArtifactBlob(t.Context(), id, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !bytes.Equal(got, body) {
		t.Fatal(err)
	}
	if _, err := s.SaveArtifactBlob(t.Context(), id, "empty", strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	_, reader, err = s.OpenArtifactBlob(t.Context(), id, "empty")
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(reader)
	reader.Close()
	if err != nil || len(got) != 0 {
		t.Fatal(err)
	}
}

func TestExternalWritesRefuseMissingStoreAndPreserveManifest(t *testing.T) {
	s, id, token := externalTestRun(t)
	if err := seedLegacyCheckpoint(s, id, []byte("old"), false); err != nil {
		t.Fatal(err)
	}
	dir := s.checkpointDir
	s.checkpointDir = ""
	for _, write := range []func() error{
		func() error { return s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("x")) },
		func() error {
			return s.SaveWorkspaceCheckpointStream(id, token, time.Now().UTC(), strings.NewReader("x"))
		},
		func() error { return s.FinishWorkspaceUse(id, token, time.Now().UTC(), []byte("x"), "") },
		func() error { _, err := s.SaveArtifactBlob(t.Context(), id, "new", strings.NewReader("x")); return err },
	} {
		if err := write(); !errors.Is(err, ErrExternalStorageRequired) {
			t.Fatal("SQL fallback or unexpected error", err)
		}
	}
	s.checkpointDir = dir
	got, err := s.WorkspaceCheckpointArchive(id)
	if err != nil || string(got) != "old" {
		t.Fatal("prior lost", err)
	}
	if err := s.SaveWorkspaceCheckpointStream(id, token, time.Now().UTC(), &checkpointFailingReader{remaining: 1024}); err == nil {
		t.Fatal("interrupted copy accepted")
	}
	got, err = s.WorkspaceCheckpointArchive(id)
	if err != nil || string(got) != "old" {
		t.Fatal("partial replaced prior", err)
	}
	s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("lease_until", time.Now().Add(-time.Second))
	if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("stale")); !errors.Is(err, ErrWorkspaceInUse) {
		t.Fatal("expired lease revived", err)
	}
}

func TestExternalPublicationRejectsGenerationChangeDuringCopy(t *testing.T) {
	s, id, token := externalTestRun(t)
	reader := &storageCallbackReader{Reader: strings.NewReader("stale bytes"), callback: func() {
		if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("new generation")); err != nil {
			t.Fatal(err)
		}
	}}
	if err := s.SaveWorkspaceCheckpointStream(id, token, time.Now().UTC(), reader); !errors.Is(err, ErrWorkspaceInUse) {
		t.Fatal("stale capture published", err)
	}
	got, err := s.WorkspaceCheckpointArchive(id)
	if err != nil || string(got) != "new generation" {
		t.Fatal(string(got), err)
	}
}

type storageCallbackReader struct {
	io.Reader
	callback func()
}

func (r *storageCallbackReader) Read(p []byte) (int, error) {
	if r.callback != nil {
		f := r.callback
		r.callback = nil
		f()
	}
	return r.Reader.Read(p)
}

func TestExternalStoreIdentityAndPathValidation(t *testing.T) {
	s, _, _ := externalTestRun(t)
	for _, path := range []string{"relative", "/", filepath.Join(s.checkpointDir, "missing")} {
		if err := s.ConfigureWorkspaceCheckpointDirectory(path, ""); err == nil {
			t.Fatal("invalid path accepted", path)
		}
	}
	missing := filepath.Join(t.TempDir(), "unmounted")
	if err := s.ConfigureWorkspaceCheckpointDirectory(missing, ""); err == nil {
		t.Fatal("missing mount accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("startup created missing mount", err)
	}
	for _, ws := range []string{s.checkpointDir, filepath.Join(s.checkpointDir, "child"), filepath.Dir(s.checkpointDir)} {
		if err := s.ConfigureWorkspaceCheckpointDirectory(s.checkpointDir, ws); err == nil {
			t.Fatal("overlapping workspace accepted", ws)
		}
	}
	other, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := s.ConfigureWorkspaceCheckpointDirectory(other.checkpointDir, ""); err == nil {
		t.Fatal("wrong store accepted")
	}
	markerFile := filepath.Join(s.checkpointDir, "store.json")
	body, err := os.ReadFile(markerFile)
	if err != nil {
		t.Fatal(err)
	}
	var marker storageMarker
	json.Unmarshal(body, &marker)
	marker.StoreID, _ = storageID("store-")
	body, _ = json.Marshal(marker)
	os.WriteFile(markerFile, body, 0600)
	if _, err := s.CreateWorkspaceCheckpointTempFile(); err == nil {
		t.Fatal("swapped mount accepted")
	}
}

func TestExternalReaderIntegrityAndSafePaths(t *testing.T) {
	for _, change := range []string{"same-size", "truncate", "append", "symlink"} {
		t.Run(change, func(t *testing.T) {
			s, id, token := externalTestRun(t)
			if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("original")); err != nil {
				t.Fatal(err)
			}
			meta, _ := s.WorkspaceCheckpoint(id)
			path := filepath.Join(s.checkpointDir, meta.StorageObjectID+workspaceCheckpointFileSuffix)
			switch change {
			case "same-size":
				os.WriteFile(path, []byte("tampered"), 0600)
			case "truncate":
				os.WriteFile(path, []byte("short"), 0600)
			case "append":
				f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
				f.Write([]byte("extra"))
				f.Close()
			case "symlink":
				os.Remove(path)
				os.Symlink(filepath.Join(s.checkpointDir, "store.json"), path)
			}
			if _, err := s.WorkspaceCheckpointArchive(id); err == nil {
				t.Fatal("corruption accepted")
			}
		})
	}
}

func TestExternalByteLimitsRemainBounded(t *testing.T) {
	s, id, _ := externalTestRun(t)
	if _, err := s.stageStorageObject(context.Background(), "checkpoint", id, strings.NewReader("12345"), 4, false); err == nil {
		t.Fatal("oversize accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.SaveArtifactBlob(ctx, id, "cancelled", strings.NewReader("body")); err == nil {
		t.Fatal("cancelled upload accepted")
	}
	if _, err := s.ArtifactBlob(t.Context(), id, "cancelled"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("incomplete artifact published", err)
	}
}

func TestExternalArtifactOverflowAndReaderErrorsDoNotWriteSQL(t *testing.T) {
	s, id, _ := externalTestRun(t)
	oversize := io.LimitReader(zeroStorageReader{}, domain.MaxSOPArtifactBytes+1)
	if _, err := s.SaveArtifactBlob(t.Context(), id, "oversize", oversize); !errors.Is(err, domain.ErrArtifactTooLarge) {
		t.Fatal("artifact limit changed", err)
	}
	var count int64
	s.DB.Model(&runArtifactBlobChunk{}).Count(&count)
	if count != 0 {
		t.Fatal("SQL payload fallback", count)
	}
	// The in-transaction conversion of a materialized binary artifact must also
	// use the file store, not the former private SQL chunk helper.
	run, _ := s.RunWithNodes(id)
	run.Artifacts = []domain.Artifact{{ID: "binary-output", Name: "binary", Content: strings.Repeat("\x00", domain.MaxInlineRunnerArtifactBytes+1)}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	s.DB.Model(&runArtifactBlobChunk{}).Count(&count)
	if count != 0 {
		t.Fatal("run artifact conversion wrote SQL chunks", count)
	}
	var row runArtifactBlobRow
	if err := s.DB.Where("run_id = ? AND id = ?", id, "binary-output").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.StorageObjectID == "" {
		t.Fatal("conversion has no external reference")
	}
}

func TestExternalInitializationIsExplicitAndIdempotent(t *testing.T) {
	s, _, _ := externalTestRun(t)
	if err := s.InitializeWorkspaceCheckpointDirectory(s.checkpointDir, ""); err != nil {
		t.Fatal("idempotent init", err)
	}
	marker := filepath.Join(s.checkpointDir, "store.json")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := s.InitializeWorkspaceCheckpointDirectory(s.checkpointDir, ""); err == nil {
		t.Fatal("lost registered marker was silently replaced")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("init recreated lost identity", err)
	}
}

func TestExternalReadsRejectLinkedObjects(t *testing.T) {
	s, id, token := externalTestRun(t)
	if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("original")); err != nil {
		t.Fatal(err)
	}
	meta, _ := s.WorkspaceCheckpoint(id)
	path := filepath.Join(s.checkpointDir, meta.StorageObjectID+workspaceCheckpointFileSuffix)
	if err := os.Link(path, filepath.Join(s.checkpointDir, "extra-link")); err != nil {
		t.Skip("hard links unavailable", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if storageRegularFile(info) {
		t.Skip("hard-link count not exposed on this platform")
	}
	if _, err := s.WorkspaceCheckpointArchive(id); err == nil {
		t.Fatal("linked external object accepted")
	}
}

type zeroStorageReader struct{}

func (zeroStorageReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestExternalStorageAdditiveSchemaPreservesLegacyPayload(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE run_workspace_checkpoints (run_id TEXT PRIMARY KEY, archive BLOB, sha256 TEXT, archive_id TEXT, archive_bytes INTEGER, archive_chunks INTEGER)`,
		`CREATE TABLE run_workspace_checkpoint_chunks (run_id TEXT, archive_id TEXT, sequence INTEGER, data BLOB, created_at DATETIME, PRIMARY KEY(run_id,archive_id,sequence))`,
		`CREATE TABLE run_artifact_blobs (run_id TEXT, id TEXT, size INTEGER, digest TEXT, PRIMARY KEY(run_id,id))`,
		`CREATE TABLE run_artifact_blob_chunks (run_id TEXT, blob_id TEXT, sequence INTEGER, data BLOB, PRIMARY KEY(run_id,blob_id,sequence))`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	data := []byte("unchanged legacy payload")
	if err := db.Exec(`INSERT INTO run_workspace_checkpoints(run_id,archive,sha256) VALUES(?,?,?)`, "old", data, "oldsha").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO run_workspace_checkpoint_chunks(run_id,archive_id,sequence,data) VALUES(?,?,?,?)`, "old", "old-archive", 0, data).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO run_artifact_blobs(run_id,id,size,digest) VALUES(?,?,?,?)`, "old", "blob", len(data), "oldsha").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO run_artifact_blob_chunks(run_id,blob_id,sequence,data) VALUES(?,?,?,?)`, "old", "blob", 0, data).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := autoMigrateIncremental(db); err != nil {
			t.Fatal(err)
		}
	}
	var checkpoint WorkspaceCheckpoint
	if err := db.Where("run_id = ?", "old").Take(&checkpoint).Error; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(checkpoint.Archive, data) || checkpoint.SHA256 != "oldsha" || checkpoint.StorageObjectID != "" || checkpoint.StorageGeneration != 0 {
		t.Fatal("legacy checkpoint changed", checkpoint)
	}
	for _, table := range []string{"run_workspace_checkpoint_chunks", "run_artifact_blob_chunks"} {
		var row struct{ Data []byte }
		if err := db.Table(table).Where("run_id = ?", "old").Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(row.Data, data) {
			t.Fatal("legacy chunks changed", table)
		}
	}
	var registrations int64
	if err := db.Model(&storageStoreRow{}).Count(&registrations).Error; err != nil || registrations != 0 {
		t.Fatal("startup registered storage implicitly", registrations, err)
	}
}

func TestExternalPublicationReplacesRunnerLocalAndExpiredLocator(t *testing.T) {
	for _, locator := range []string{domain.NewRunnerCheckpointKey("runner"), expiredCheckpoint} {
		t.Run(locator, func(t *testing.T) {
			s, id, token := externalTestRun(t)
			now := time.Now().UTC()
			if err := s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Updates(map[string]any{"archive_id": locator, "saved_at": now, "sha256": strings.Repeat("0", 64), "archive_bytes": 10}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.SaveWorkspaceCheckpoint(id, token, now, []byte("external replacement")); err != nil {
				t.Fatal(err)
			}
			meta, _ := s.WorkspaceCheckpoint(id)
			if meta.RunnerLocal() || meta.Expired() || meta.ArchiveID != "" || meta.StorageObjectID == "" {
				t.Fatal(meta)
			}
			data, err := s.WorkspaceCheckpointArchive(id)
			if err != nil || string(data) != "external replacement" {
				t.Fatal(string(data), err)
			}
		})
	}
}

func TestExternalRefreshSupportsLegacyNullableArchiveID(t *testing.T) {
	s, id, token := externalTestRun(t)
	if err := s.DB.Model(&WorkspaceCheckpoint{}).Where("run_id = ?", id).Update("archive_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWorkspaceCheckpoint(id, token, time.Now().UTC(), []byte("legacy nullable locator")); err != nil {
		t.Fatal(err)
	}
	cp, _ := s.WorkspaceCheckpoint(id)
	if err := s.RefreshVerifiedWorkspaceCheckpoint(cp, time.Now().UTC()); err != nil {
		t.Fatal("valid external refresh rejected legacy NULL archive_id", err)
	}
	stale := cp
	stale.StorageGeneration++
	if err := s.RefreshVerifiedWorkspaceCheckpoint(stale, time.Now().UTC()); !errors.Is(err, ErrWorkspaceInUse) {
		t.Fatal("stale refresh accepted", err)
	}
}
