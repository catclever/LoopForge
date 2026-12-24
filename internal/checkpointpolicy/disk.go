package checkpointpolicy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Acquire serializes reservations across processes sharing a storage root.
// The filesystem must support advisory locks; use an OS quota for hard isolation
// from unrelated applications. Lock files are never unlinked/recreated.
func Acquire(ctx context.Context, dir string, reserve int64, l Limits) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dir, ".checkpoint-budget.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	actual, err := os.Lstat(lockPath)
	opened, statErr := lock.Stat()
	if err != nil || statErr != nil || !actual.Mode().IsRegular() || !os.SameFile(actual, opened) {
		lock.Close()
		return nil, fmt.Errorf("unsafe checkpoint budget lock")
	}

	for {
		if err := lockBudget(lock); err == nil {
			break
		} else if !budgetBusy(err) {
			lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	release := func() { unlockBudget(lock); lock.Close() }
	free, err := Available(dir)
	if err != nil {
		release()
		return nil, err
	}
	reserve = min(reserve, 4<<20) // Reserve one bounded write window; recheck while streaming.
	if reserve < 0 || free < l.MinFree || reserve > free-l.MinFree {
		release()
		return nil, fmt.Errorf("checkpoint filesystem budget: insufficient free space")
	}
	var used int64
	entries := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		entries++
		if entries > 1000000 {
			return fmt.Errorf("storage inventory too large")
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Size() > l.StoreBytes-used {
				return fmt.Errorf("checkpoint store quota exceeded")
			}
			used += info.Size()
		}
		return nil
	})
	if err != nil || reserve > l.StoreBytes-used {
		release()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("checkpoint store quota exceeded")
	}
	return release, nil
}

// Meter counts a stream across multiple restored files without rescanning the
// complete tree per entry or network chunk. Caller holds the directory budget
// lock for its lifetime. Unrelated writers require an OS/project quota.
type Meter struct {
	ctx         context.Context
	dir         string
	l           Limits
	used, since int64
	initialized bool
}
type meteredWriter struct {
	meter  *Meter
	writer io.Writer
}

func NewMeter(ctx context.Context, dir string, l Limits) *Meter {
	return &Meter{ctx: ctx, dir: dir, l: l, since: 4 << 20}
}
func (m *Meter) Wrap(w io.Writer) io.Writer { return &meteredWriter{m, w} }
func Writer(ctx context.Context, w io.Writer, dir string, l Limits) io.Writer {
	return NewMeter(ctx, dir, l).Wrap(w)
}
func (w *meteredWriter) Write(p []byte) (int, error) {
	m := w.meter
	if err := m.ctx.Err(); err != nil {
		return 0, err
	}
	if !m.initialized {
		err := filepath.WalkDir(m.dir, func(path string, d fs.DirEntry, e error) error {
			if err := m.ctx.Err(); err != nil {
				return err
			}
			if e != nil {
				return e
			}
			if d.Type().IsRegular() {
				i, e := d.Info()
				if e != nil {
					return e
				}
				if i.Size() > m.l.StoreBytes-m.used {
					return errors.New("checkpoint store quota exceeded")
				}
				m.used += i.Size()
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		m.initialized = true
	}
	if int64(len(p)) > m.l.StoreBytes-m.used {
		return 0, errors.New("checkpoint store quota exceeded")
	}
	if m.since >= 4<<20 {
		free, err := Available(m.dir)
		if err != nil {
			return 0, err
		}
		if free < m.l.MinFree+int64(len(p)) {
			return 0, errors.New("checkpoint free-space safety threshold reached")
		}
		m.since = 0
	}
	n, err := w.writer.Write(p)
	m.used += int64(n)
	m.since += int64(n)
	return n, err
}
