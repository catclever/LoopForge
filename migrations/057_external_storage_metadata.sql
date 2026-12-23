-- PR1 additive schema. Payload columns and legacy chunk rows remain intact for
-- compatibility and rollback; this migration only adds external pointers and
-- metadata tables.
ALTER TABLE run_workspace_checkpoints
  ADD COLUMN storage_object_id VARCHAR(64) NULL,
  ADD COLUMN storage_generation BIGINT NOT NULL DEFAULT 0;
ALTER TABLE run_artifact_blobs
  ADD COLUMN storage_object_id VARCHAR(64) NULL,
  ADD COLUMN storage_generation BIGINT NOT NULL DEFAULT 0;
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
