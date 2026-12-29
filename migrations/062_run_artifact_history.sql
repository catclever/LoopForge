-- Artifact workspace editing history. Current content remains in run_artifacts;
-- these immutable rows are audit/recovery snapshots only.
CREATE TABLE IF NOT EXISTS run_artifact_history (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  artifact_id VARCHAR(64) NOT NULL,
  run_id VARCHAR(64) NOT NULL,
  sha256 VARCHAR(64) NOT NULL,
  size_bytes BIGINT NOT NULL DEFAULT 0,
  media_type VARCHAR(128),
  path VARCHAR(512),
  content LONGTEXT NOT NULL,
  blob_id VARCHAR(64),
  actor VARCHAR(128),
  reason TEXT,
  source VARCHAR(32),
  created_at DATETIME(3) NOT NULL,
  INDEX idx_artifact_versions_artifact (run_id, artifact_id, created_at)
);
