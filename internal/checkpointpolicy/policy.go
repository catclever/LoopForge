// Package checkpointpolicy shares finite checkpoint budgets across capture,
// storage, transport and restore. Invalid configuration always fails closed.
package checkpointpolicy

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

const LegacyArchive int64 = 512 << 20
const LegacyExpanded int64 = 2 << 30

type Limits struct {
	Archive, Expanded        int64
	Entries                  int
	MinFree, StoreBytes      int64
	Operation, Restore, Idle time.Duration
}

func Load() (Limits, error) {
	return load(false)
}

// LoadForStore selects bounded large defaults only after the caller has
// validated the registered external store marker and identity.
func LoadForStore(external bool) (Limits, error) {
	l, err := load(external)
	if !external {
		l = l.Legacy()
	}
	return l, err
}

func load(external bool) (Limits, error) {
	l := Limits{Archive: LegacyArchive, Expanded: LegacyExpanded, Entries: 100000, MinFree: 64 << 20, StoreBytes: 200 << 30, Operation: 5 * time.Minute, Restore: 10 * time.Minute, Idle: 5 * time.Minute}
	if external {
		l.Archive, l.Expanded, l.Entries = 4<<30, 16<<30, 500000
	}
	for key, dest := range map[string]*int64{"AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES": &l.Archive, "AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES": &l.Expanded, "AGENTFLOW_CHECKPOINT_MIN_FREE_BYTES": &l.MinFree, "AGENTFLOW_CHECKPOINT_STORE_MAX_BYTES": &l.StoreBytes} {
		if v := os.Getenv(key); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 || n > 1<<44 {
				return l, fmt.Errorf("invalid %s", key)
			}
			*dest = n
		}
	}
	if v := os.Getenv("AGENTFLOW_CHECKPOINT_MAX_ENTRIES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 1000000 {
			return l, fmt.Errorf("invalid checkpoint entry budget")
		}
		l.Entries = n
	}
	for key, dest := range map[string]*time.Duration{"AGENTFLOW_CHECKPOINT_OPERATION_TIMEOUT": &l.Operation, "AGENTFLOW_CHECKPOINT_RESTORE_TIMEOUT": &l.Restore, "AGENTFLOW_CHECKPOINT_TRANSFER_IDLE": &l.Idle} {
		if v := os.Getenv(key); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 || d > 24*time.Hour {
				return l, fmt.Errorf("invalid %s", key)
			}
			*dest = d
		}
	}
	if l.Archive > 1<<40 || l.Expanded > 1<<44 || l.StoreBytes < l.Archive {
		return l, fmt.Errorf("inconsistent checkpoint byte budgets")
	}
	return l, nil
}
func (l Limits) Large() bool {
	return l.Archive > LegacyArchive || l.Expanded > LegacyExpanded || l.Entries > 100000
}

// Legacy clamps every budget to the historical SQL checkpoint contract.  It is
// used whenever the target has not been proven to be the registered file store.
func (l Limits) Legacy() Limits {
	l.Archive = min(l.Archive, LegacyArchive)
	l.Expanded = min(l.Expanded, LegacyExpanded)
	l.Entries = min(l.Entries, 100000)
	return l
}
