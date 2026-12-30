package checkpointpolicy

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultAndFinitePolicy(t *testing.T) {
	l, e := Load()
	if e != nil || l.Archive != 512<<20 || l.Expanded != 2<<30 || l.Entries != 100000 || l.Large() {
		t.Fatal(l, e)
	}
	for _, v := range []string{"0", "-1", "garbage", "999999999999999999999"} {
		t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", v)
		if _, e := Load(); e == nil {
			t.Fatal(v)
		}
	}
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", "8589934592")
	l, e = Load()
	if e != nil || !l.Large() {
		t.Fatal(l, e)
	}
}
func TestDiskBudgetQuotaWatermarkAndLock(t *testing.T) {
	dir := t.TempDir()
	l, _ := Load()
	l.MinFree = 1
	l.StoreBytes = 1024
	if e := os.WriteFile(filepath.Join(dir, "existing"), make([]byte, 900), 0600); e != nil {
		t.Fatal(e)
	}
	if release, e := Acquire(t.Context(), dir, 200, l); e == nil {
		release()
		t.Fatal("quota bypass")
	}
	release, e := Acquire(t.Context(), dir, 100, l)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if r, e := Acquire(ctx, dir, 1, l); e == nil {
		r()
		t.Fatal("concurrent reservation accepted")
	}
	if _, e := io.Copy(Writer(t.Context(), io.Discard, dir, l), bytes.NewReader(make([]byte, 200))); e == nil {
		t.Fatal("stream quota bypass")
	}
	l.MinFree = 1 << 62
	if _, e := io.Copy(Writer(t.Context(), io.Discard, dir, l), bytes.NewReader([]byte("a"))); e == nil {
		t.Fatal("watermark bypass")
	}
}

func TestExternalStoreDefaultsAndLegacyClamp(t *testing.T) {
	l, err := LoadForStore(true)
	if err != nil || l.Archive != 4<<30 || l.Expanded != 16<<30 || l.Entries != 500000 {
		t.Fatal(l, err)
	}
	legacy := l.Legacy()
	if legacy.Large() || legacy.Archive != LegacyArchive || legacy.Expanded != LegacyExpanded {
		t.Fatal(legacy)
	}
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", "12345")
	l, err = LoadForStore(true)
	if err != nil || l.Archive != 12345 {
		t.Fatal(l, err)
	}
}

func TestUnverifiedStoreCannotRaiseLegacyBudgets(t *testing.T) {
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", "8589934592")
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES", "34359738368")
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_ENTRIES", "999999")
	l, err := LoadForStore(false)
	if err != nil || l.Large() {
		t.Fatal(l, err)
	}
	l, err = LoadForStore(true)
	if err != nil || !l.Large() {
		t.Fatal(l, err)
	}
}
