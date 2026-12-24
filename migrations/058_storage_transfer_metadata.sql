-- Additive only. Explicit agentflow-storage commands perform data migration;
-- neither this DDL nor platform startup copies/deletes payloads.
CREATE TABLE IF NOT EXISTS run_storage_transfers (
 id VARCHAR(64) PRIMARY KEY,
 kind VARCHAR(32), run_id VARCHAR(64), artifact_id VARCHAR(64),
 source_archive_id VARCHAR(64), source_sha256 VARCHAR(64), source_bytes BIGINT,
 source_chunks INT, target_id VARCHAR(64), state VARCHAR(32),
 retain_until DATETIME(3), verified_at DATETIME(3), purged_sequence INT,
 backup_id VARCHAR(128), created_at DATETIME(3), updated_at DATETIME(3),
 INDEX idx_storage_transfer_run (run_id), INDEX idx_storage_transfer_target (target_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
