-- PR1 additive schema. Payload columns and legacy chunk rows remain intact for
-- compatibility and rollback; this migration only adds external pointers and
-- metadata tables.
SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_workspace_checkpoints' AND column_name='storage_object_id')=0,
 'ALTER TABLE run_workspace_checkpoints ADD COLUMN storage_object_id VARCHAR(64) NULL', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;

SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_workspace_checkpoints' AND column_name='storage_generation')=0,
 'ALTER TABLE run_workspace_checkpoints ADD COLUMN storage_generation BIGINT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;

SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_artifact_blobs' AND column_name='storage_object_id')=0,
 'ALTER TABLE run_artifact_blobs ADD COLUMN storage_object_id VARCHAR(64) NULL', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;

SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_artifact_blobs' AND column_name='storage_generation')=0,
 'ALTER TABLE run_artifact_blobs ADD COLUMN storage_generation BIGINT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;
CREATE TABLE IF NOT EXISTS run_storage_objects (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  store_id VARCHAR(64) NOT NULL,
  kind VARCHAR(32) NOT NULL,
  format_version INT NOT NULL DEFAULT 1,
  codec VARCHAR(16) NOT NULL,
  sha256 VARCHAR(64) NOT NULL,
  compressed_bytes BIGINT NOT NULL DEFAULT 0,
  logical_bytes BIGINT NOT NULL DEFAULT 0,
  entry_count BIGINT NOT NULL DEFAULT 0,
  state VARCHAR(24) NOT NULL,
  created_at DATETIME(3) NOT NULL,
  verified_at DATETIME(3) NULL,
  retired_at DATETIME(3) NULL,
  delete_after DATETIME(3) NULL,
  deletion_generation BIGINT NOT NULL DEFAULT 0,
  error TEXT,
  INDEX idx_storage_objects_state_delete (state, delete_after),
  INDEX idx_storage_objects_sha (sha256)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS run_storage_jobs (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  kind VARCHAR(32) NOT NULL,
  owner_type VARCHAR(32) NOT NULL,
  owner_id VARCHAR(128) NOT NULL,
  object_id VARCHAR(64) NULL,
  phase VARCHAR(32) NOT NULL,
  lease_token VARCHAR(64) NULL,
  lease_owner VARCHAR(128) NULL,
  lease_until DATETIME(3) NULL,
  source_archive_id VARCHAR(64) NULL,
  source_sha256 VARCHAR(64) NULL,
  source_bytes BIGINT NOT NULL DEFAULT 0,
  source_chunks INT NOT NULL DEFAULT 0,
  bytes_done BIGINT NOT NULL DEFAULT 0,
  attempts INT NOT NULL DEFAULT 0,
  retry_at DATETIME(3) NULL,
  retain_until DATETIME(3) NULL,
  error TEXT,
  created_at DATETIME(3) NOT NULL,
  updated_at DATETIME(3) NOT NULL,
  INDEX idx_storage_jobs_phase_retry (phase, retry_at),
  INDEX idx_storage_jobs_owner (owner_type, owner_id),
  INDEX idx_storage_jobs_object (object_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS run_storage_stores (
 id VARCHAR(16) NOT NULL PRIMARY KEY,
 store_id VARCHAR(64) NOT NULL,
 installation_id VARCHAR(64) NOT NULL
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
-- Indexes absent from a manual schema are also added by additive startup DDL.

-- These additive fields also support an installation that evaluated the first PR1 draft.
SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_storage_jobs' AND column_name='source_archive_id')=0,
 'ALTER TABLE run_storage_jobs ADD COLUMN source_archive_id VARCHAR(64) NULL', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;
SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_storage_jobs' AND column_name='source_sha256')=0,
 'ALTER TABLE run_storage_jobs ADD COLUMN source_sha256 VARCHAR(64) NULL', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;
SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_storage_jobs' AND column_name='source_bytes')=0,
 'ALTER TABLE run_storage_jobs ADD COLUMN source_bytes BIGINT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;
SET @storage_ddl = IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_storage_jobs' AND column_name='source_chunks')=0,
 'ALTER TABLE run_storage_jobs ADD COLUMN source_chunks INT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE storage_stmt FROM @storage_ddl;
EXECUTE storage_stmt;
DEALLOCATE PREPARE storage_stmt;
