package shadow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGlobalQuotaEvictsOldestAcrossPaths(t *testing.T) {
	store, dir := newTestStore(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// maxBackupBytes is 2 MiB and maxTotalBytes is 128 MiB. Write 66 distinct 2 MiB
	// backups (~132 MiB total > 128 MiB) so global oldest-first eviction must fire.
	large := bytes.Repeat([]byte("A"), maxBackupBytes)
	for i := 0; i < 66; i++ {
		now = now.Add(time.Second)
		name := fmt.Sprintf("f%02d.txt", i)
		entry, err := store.Backup(name, large, 0o600, []byte("updated"))
		if err != nil {
			t.Fatalf("Backup(%s): %v", name, err)
		}
		if entry.ID == "" {
			t.Fatalf("expected non-empty backup ID for %s", name)
		}
	}

	if got := metaCount(t, dir); got >= 66 {
		t.Fatalf("metaCount = %d, expected global quota eviction (< 66)", got)
	}
	if _, _, err := store.Latest("f00.txt"); err == nil {
		t.Fatal("expected oldest path f00.txt backup to be evicted first")
	}
	if _, _, err := store.Latest("f65.txt"); err != nil {
		t.Fatalf("expected newest path f65.txt backup to remain: %v", err)
	}
}

func TestStartRetentionNilContextAndExternalCancel(t *testing.T) {
	store, _ := newTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())

	store.StartRetention(ctx, time.Hour)
	store.retentionMu.Lock()
	hasState := store.retention != nil
	done := store.retentionDone
	store.retentionMu.Unlock()
	if !hasState || done == nil {
		t.Fatal("expected active retention state after StartRetention")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected retention loop to exit and close done channel on external context cancellation")
	}

	// Nil context must not panic and must stop cleanly.
	//lint:ignore SA1012 intentionally testing defensive nil context guard
	store.StartRetention(nil, time.Hour)
	store.StopRetention()
}

func TestQuotaFailureFailsBeforeEvictingExistingBackups(t *testing.T) {
	store, dir := newTestStore(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// Seed a valid backup that MUST remain untouched if an oversized/unfit backup fails.
	kept, err := store.Backup("keep.txt", []byte("precious-original"), 0o600, []byte("new"))
	if err != nil {
		t.Fatalf("seed Backup(keep.txt): %v", err)
	}

	// 1. Incoming size exceeding maxTotalBytes by itself must fail before evicting keep.txt.
	store.mu.Lock()
	err = store.ensureQuotaForNewBackupLocked(now.Add(time.Minute), maxTotalBytes+1)
	store.mu.Unlock()
	if err == nil {
		t.Fatal("expected error when incomingBytes exceeds maxTotalBytes")
	}
	gotEntry, gotData, err := store.Latest("keep.txt")
	if err != nil || gotEntry.ID != kept.ID || string(gotData) != "precious-original" {
		t.Fatalf("existing backup keep.txt was evicted/lost on oversized incomingBytes (err=%v, entry=%+v)", err, gotEntry)
	}

	// 2. Even if non-evictable bytes consume most of the store quota so evicting ALL
	// existing backups still cannot make room for a 2 MiB backup, keep.txt must survive.
	pinnedPath := filepath.Join(dir, ".nabd", "shadow", "pinned.blob")
	f, err := os.OpenFile(pinnedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTotalBytes - (1 << 20)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	huge := bytes.Repeat([]byte("Z"), maxBackupBytes)
	if _, err := store.Backup("unfit.txt", huge, 0o600, []byte("next")); err == nil {
		t.Fatal("expected Backup to fail when non-evictable quota leaves insufficient space")
	}

	gotEntry, gotData, err = store.Latest("keep.txt")
	if err != nil || gotEntry.ID != kept.ID || string(gotData) != "precious-original" {
		t.Fatalf("existing backup keep.txt was evicted despite quota impossibility (err=%v, entry=%+v)", err, gotEntry)
	}
}
