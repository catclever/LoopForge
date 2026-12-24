//go:build unix

package checkpointpolicy

import (
	"errors"
	"os"
	"syscall"
)

func Available(path string) (int64, error) {
	var s syscall.Statfs_t
	err := syscall.Statfs(path, &s)
	if err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
func lockBudget(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
func unlockBudget(f *os.File)     { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

func budgetBusy(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
