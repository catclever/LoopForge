-- Additive metadata only. No reclaim runs during startup or DDL.
SET @storage_ddl=IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_workspace_checkpoints' AND column_name='storage_reclaimed_at')=0,'ALTER TABLE run_workspace_checkpoints ADD COLUMN storage_reclaimed_at DATETIME(3) NULL','SELECT 1');
PREPARE storage_stmt FROM @storage_ddl; EXECUTE storage_stmt; DEALLOCATE PREPARE storage_stmt;
SET @storage_ddl=IF((SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='run_artifact_blobs' AND column_name='storage_reclaimed_at')=0,'ALTER TABLE run_artifact_blobs ADD COLUMN storage_reclaimed_at DATETIME(3) NULL','SELECT 1');
PREPARE storage_stmt FROM @storage_ddl; EXECUTE storage_stmt; DEALLOCATE PREPARE storage_stmt;
CREATE TABLE IF NOT EXISTS run_storage_reclaims (
 id VARCHAR(64) PRIMARY KEY, plan_id VARCHAR(64), run_id VARCHAR(64), kind VARCHAR(32), artifact_id VARCHAR(64), object_id VARCHAR(64), archive_id VARCHAR(64), sha256 VARCHAR(64), bytes BIGINT, state VARCHAR(32), created_at DATETIME(3), updated_at DATETIME(3), INDEX idx_storage_reclaim_run(run_id)
) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
