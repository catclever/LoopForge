package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"io"
	"sync"
	"time"
)

var ErrStorageBusy = errors.New("storage is in use, restoring, pinned, held for backup, or under maintenance")

const storageGuardTTL = 2 * time.Minute

// Storage guard rows are inserted and closed through the phase index. Under
// MySQL's default REPEATABLE READ, those statements can retain next-key gap
// locks and deadlock with a concurrent close/insert pair. READ COMMITTED
// keeps the lease transaction's row locks while avoiding those gap locks.
func storageGuardTxOptions(tx *gorm.DB) []*sql.TxOptions {
	if tx.Dialector.Name() == "mysql" {
		return []*sql.TxOptions{{Isolation: sql.LevelReadCommitted}}
	}
	return nil
}

func storageClock(tx *gorm.DB) (time.Time, error) {
	if tx.Dialector.Name() != "mysql" {
		return time.Now().UTC(), nil
	}
	var t time.Time
	err := tx.Raw("SELECT UTC_TIMESTAMP(3)").Row().Scan(&t)
	return t, err
}
func storageMaintenanceBlocked(tx *gorm.DB, id string) error {
	now, err := storageClock(tx)
	if err != nil {
		return err
	}
	var n int64
	err = tx.Session(&gorm.Session{NewDB: true}).Model(&storageJobRow{}).Where("owner_id = ? AND kind = ? AND phase = ? AND lease_until > ?", id, "maintenance", "active", now).Count(&n).Error
	if err != nil {
		return err
	}
	if n != 0 {
		return ErrStorageBusy
	}
	return nil
}
func storageHoldsBlocked(tx *gorm.DB, id, except string) error {
	now, err := storageClock(tx)
	if err != nil {
		return err
	}
	var n int64
	err = tx.Session(&gorm.Session{NewDB: true}).Model(&storageJobRow{}).Where("owner_id = ? AND phase = ? AND (lease_token IS NULL OR lease_token <> ?)", id, "active", except).
		Where("(kind IN ? AND lease_until > ?) OR (kind = ? AND (retain_until IS NULL OR retain_until > ?))", []string{"read", "maintenance"}, now, "backup", now).Count(&n).Error
	if err != nil {
		return err
	}
	if n != 0 {
		return ErrStorageBusy
	}
	return nil
}
func (r *RunsRepo) storageRunIDs(id string) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	for id != "" {
		if seen[id] || len(ids) >= 32 {
			return nil, fmt.Errorf("cyclic workspace ownership")
		}
		seen[id] = true
		var row runRow
		if err := r.DB.Where("id = ?", id).Take(&row).Error; err != nil {
			return nil, err
		}
		run := runFromRow(row)
		ids = append([]string{id}, ids...)
		next := run.ExecutionContext.WorkspaceRunID
		if next == id || next == "" {
			next = run.ExecutionContext.ParentRunID
		}
		id = next
	}
	return ids, nil
}
func (r *RunsRepo) rawStorageRun(tx *gorm.DB, id string) (runRow, error) {
	var row runRow
	err := r.locking(tx.Where("id = ?", id)).Take(&row).Error
	return row, err
}

type storageGuard struct {
	repo     *RunsRepo
	token    string
	ids      []string
	deadline time.Time
	mu       sync.Mutex
	closed   bool
}

func (r *RunsRepo) beginStorageGuard(ctx context.Context, id, kind, object string) (*storageGuard, error) {
	ids, err := r.storageRunIDs(id)
	if err != nil {
		return nil, err
	}
	token, err := storageID("guard-")
	if err != nil {
		return nil, err
	}
	guard := &storageGuard{repo: r, token: token, ids: ids}
	err = RetryDeadlock(func() error {
		return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			now, err := storageClock(tx)
			if err != nil {
				return err
			}
			until := now.Add(storageGuardTTL)
			for _, owner := range ids {
				row, err := r.rawStorageRun(tx, owner)
				if err != nil {
					return err
				}
				if err := storageMaintenanceBlocked(tx, owner); err != nil {
					return err
				}
				if kind == "maintenance" {
					if row.Status == "running" || row.Status == "queued" || row.LeaseUntil != nil && row.LeaseUntil.After(now) {
						return ErrStorageBusy
					}
					var cp WorkspaceCheckpoint
					err := tx.Omit("archive").Where("run_id = ?", owner).Take(&cp).Error
					if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
						return err
					}
					if cp.RestoreStatus == "restoring" || cp.LeaseUntil != nil && cp.LeaseUntil.After(now) {
						return ErrStorageBusy
					}
					busy, err := workspaceSOPRunExists(r.workspaceSOPRuns(tx, owner, []string{"running", "queued"}))
					if err != nil {
						return err
					}
					if busy {
						return ErrStorageBusy
					}
					if err := storageHoldsBlocked(tx, owner, token); err != nil {
						return err
					}
				}
				jobID, err := storageID("pin-")
				if err != nil {
					return err
				}
				job := storageJobRow{ID: jobID, Kind: kind, OwnerID: owner, ObjectID: object, Phase: "active", LeaseToken: token, LeaseUntil: &until, CreatedAt: now, UpdatedAt: now}
				if err := tx.Create(&job).Error; err != nil {
					return err
				}
			}
			guard.deadline = time.Now().Add(storageGuardTTL)
			return nil
		}, storageGuardTxOptions(r.DB)...)
	})
	return guard, err
}
func (g *storageGuard) check(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || time.Now().After(g.deadline) {
		return ErrStorageBusy
	}
	if time.Until(g.deadline) > storageGuardTTL/2 {
		return ctx.Err()
	}
	return RetryDeadlock(func() error {
		return g.repo.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			now, err := storageClock(tx)
			if err != nil {
				return err
			}
			until := now.Add(storageGuardTTL)
			res := tx.Model(&storageJobRow{}).Where("lease_token = ? AND phase = ? AND lease_until > ?", g.token, "active", now).Update("lease_until", until)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != int64(len(g.ids)) {
				return ErrStorageBusy
			}
			g.deadline = time.Now().Add(storageGuardTTL)
			return nil
		}, storageGuardTxOptions(g.repo.DB)...)
	})
}
func (g *storageGuard) fence(tx *gorm.DB) error {
	now, err := storageClock(tx)
	if err != nil {
		return err
	}
	for _, id := range g.ids {
		if _, err := g.repo.rawStorageRun(tx, id); err != nil {
			return err
		}
	}
	var n int64
	err = tx.Session(&gorm.Session{NewDB: true}).Model(&storageJobRow{}).Where("lease_token = ? AND phase = ? AND lease_until > ?", g.token, "active", now).Count(&n).Error
	if err != nil {
		return err
	}
	if n != int64(len(g.ids)) {
		return ErrStorageBusy
	}
	return nil
}
func (g *storageGuard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.closed = true
	return RetryDeadlock(func() error {
		return g.repo.DB.Transaction(func(tx *gorm.DB) error {
			return tx.Model(&storageJobRow{}).Where("lease_token = ? AND phase = ?", g.token, "active").Update("phase", "closed").Error
		}, storageGuardTxOptions(g.repo.DB)...)
	})
}

type storagePinnedReader struct {
	io.ReadCloser
	guard *storageGuard
	ctx   context.Context
}

func (p *storagePinnedReader) Read(b []byte) (int, error) {
	if err := p.guard.check(p.ctx); err != nil {
		return 0, err
	}
	return p.ReadCloser.Read(b)
}
func (p *storagePinnedReader) Close() error {
	return errors.Join(p.ReadCloser.Close(), p.guard.Close())
}
func (r *RunsRepo) pinStorageRead(ctx context.Context, run string, open func() (io.ReadCloser, error)) (io.ReadCloser, error) {
	guard, err := r.beginStorageGuard(ctx, run, "read", "")
	if err != nil {
		return nil, err
	}
	reader, err := open()
	if err != nil {
		guard.Close()
		return nil, err
	}
	return &storagePinnedReader{ReadCloser: reader, guard: guard, ctx: ctx}, nil
}
