package storagecompact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var Tables = []string{"run_workspace_checkpoint_chunks", "run_artifact_blob_chunks"}

type TableReport struct {
	Table                                    string
	Rows, DataLength, IndexLength, FreeBytes uint64
	Duration                                 time.Duration
}
type Options struct {
	Apply                               bool
	BackupID, ExpectedDatabase, DataDir string
	AllowEnv                            string
	MinFreeBytes                        uint64
}

func Validate(o Options, actualDatabase string, freeBytes uint64, estimated uint64) error {
	if !o.Apply {
		return nil
	}
	if strings.TrimSpace(o.BackupID) == "" {
		return errors.New("--apply requires a non-empty --backup-id")
	}
	if !strings.EqualFold(strings.TrimSpace(o.AllowEnv), "true") {
		return errors.New("--apply requires AGENTFLOW_STORAGE_COMPACT=true")
	}
	if strings.TrimSpace(o.ExpectedDatabase) == "" || actualDatabase != o.ExpectedDatabase {
		return errors.New("database identity check failed")
	}
	if freeBytes < estimated+o.MinFreeBytes {
		return fmt.Errorf("insufficient disk space: free=%d required=%d", freeBytes, estimated+o.MinFreeBytes)
	}
	return nil
}

func FreeBytes(path string) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return s.Bavail * uint64(s.Bsize), nil
}

func Run(ctx context.Context, db *sql.DB, o Options, out func(TableReport) error) error {
	if db == nil {
		return errors.New("database is required")
	}
	var actual string
	if err := db.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&actual); err != nil {
		return err
	}
	var free uint64
	if o.DataDir == "" {
		o.DataDir = "."
	}
	free, err := FreeBytes(filepath.Clean(o.DataDir))
	if err != nil {
		return err
	}
	reports := make([]TableReport, 0, len(Tables))
	var estimate uint64
	for _, table := range Tables {
		var r TableReport
		r.Table = table
		q := `SELECT TABLE_ROWS, DATA_LENGTH, INDEX_LENGTH FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?`
		if err := db.QueryRowContext(ctx, q, table).Scan(&r.Rows, &r.DataLength, &r.IndexLength); err != nil {
			return fmt.Errorf("inspect %s: %w", table, err)
		}
		r.FreeBytes = r.DataLength + r.IndexLength
		estimate += r.FreeBytes
		reports = append(reports, r)
	}
	if err := Validate(o, actual, free, estimate); err != nil {
		return err
	}
	if !o.Apply {
		for _, r := range reports {
			if err := out(r); err != nil {
				return err
			}
		}
		return nil
	}
	for i, r := range reports {
		start := time.Now()
		if _, err := db.ExecContext(ctx, "OPTIMIZE TABLE `"+r.Table+"`"); err != nil {
			return fmt.Errorf("optimize %s: %w", r.Table, err)
		}
		reports[i].Duration = time.Since(start)
		if err := out(reports[i]); err != nil {
			return err
		}
	}
	return nil
}

func EnvEnabled() string { return strings.TrimSpace(os.Getenv("AGENTFLOW_STORAGE_COMPACT")) }
