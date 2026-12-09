package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

type scrollRecordingBackend struct {
	*fakeBackend
	lastScrollDir string
}

func (s *scrollRecordingBackend) Scroll(_ context.Context, _ nabdbrowse.Ref, dir string, _ ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error) {
	s.mu.Lock()
	s.lastScrollDir = dir
	s.mu.Unlock()
	return &nabdbrowse.ActionResult{OK: true, Generation: 1, Settled: true}, nil
}

func TestManagerStartEnforcesMaxSessionsConcurrentlyAndNilControl(t *testing.T) {
	ws := t.TempDir()
	const callers = 8
	var seq int
	var seqMu sync.Mutex
	var created []*fakeBackend
	entered := make(chan struct{}, callers)
	release := make(chan struct{})
	mgr, err := NewManager(Config{
		Workspace: ws,
		Opener: func(ctx context.Context, _ nabdbrowse.Options) (Backend, Approver, error) {
			seqMu.Lock()
			seq++
			id := seq
			fb := &fakeBackend{id: string(rune('a' + id))}
			created = append(created, fb)
			seqMu.Unlock()
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			return fb, &fakeControl{backend: fb}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := mgr.Start(context.Background(), StartRequest{})
			errs <- err
		}()
	}
	for i := 0; i < callers; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatalf("timed out waiting for caller %d/%d to enter Opener", i+1, callers)
		}
	}
	close(release)
	wg.Wait()
	close(errs)

	var okCount, errCount int
	for err := range errs {
		if err == nil {
			okCount++
		} else {
			errCount++
		}
	}
	if okCount != maxSessions || errCount != callers-maxSessions {
		t.Fatalf("ok=%d err=%d, want ok=%d err=%d", okCount, errCount, maxSessions, callers-maxSessions)
	}

	var closedCount int
	for _, fb := range created {
		if fb.closedNow() {
			closedCount++
		}
	}
	if closedCount != callers-maxSessions {
		t.Fatalf("rejected sessions closed=%d, want %d (must close leaked sessions immediately)", closedCount, callers-maxSessions)
	}
	t.Logf("closed=%d", closedCount)

	// Duplicate session ID must be rejected and closed immediately without deadlock.
	dupCalls := 0
	var dupCreated []*fakeBackend
	dupMgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			dupCalls++
			fb := &fakeBackend{id: "fixed_id"}
			dupCreated = append(dupCreated, fb)
			return fb, &fakeControl{backend: fb}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager(dup): %v", err)
	}
	defer dupMgr.Close()
	if _, err := dupMgr.Start(context.Background(), StartRequest{}); err != nil {
		t.Fatalf("first Start(dup): %v", err)
	}
	if _, err := dupMgr.Start(context.Background(), StartRequest{}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate session error, got: %v", err)
	}
	if len(dupCreated) != 2 || dupCreated[0].closedNow() || !dupCreated[1].closedNow() {
		t.Fatalf("duplicate session close check failed: created=%d firstClosed=%v secondClosed=%v",
			len(dupCreated), len(dupCreated) > 0 && dupCreated[0].closedNow(), len(dupCreated) > 1 && dupCreated[1].closedNow())
	}

	noCtrlFB := &fakeBackend{id: "no_ctrl"}
	nilCtrlMgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			return noCtrlFB, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer nilCtrlMgr.Close()
	if _, err := nilCtrlMgr.Start(context.Background(), StartRequest{}); err == nil {
		t.Fatal("expected Start to reject nil control handle")
	}
	if !noCtrlFB.closedNow() {
		t.Fatal("expected session with nil control handle to be closed immediately")
	}
}

func TestManagerPrepareAuditRejectsSymlinks(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	nabdDir := filepath.Join(ws, ".nabd")
	if err := os.MkdirAll(nabdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symAudit := filepath.Join(nabdDir, auditDirName)
	if err := os.Symlink(outside, symAudit); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	mgr, err := NewManager(Config{
		Workspace: ws,
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			fb := &fakeBackend{id: "s1"}
			return fb, &fakeControl{backend: fb}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.Start(context.Background(), StartRequest{}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "symlink") {
		t.Fatalf("expected symlinked browse-audit directory to be rejected, got: %v", err)
	}
}

func TestManagerScrollTrimsDirectionWhitespace(t *testing.T) {
	sb := &scrollRecordingBackend{fakeBackend: &fakeBackend{id: "scroll_sess", approved: true}}
	mgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(context.Context, nabdbrowse.Options) (Backend, Approver, error) {
			return sb, &fakeControl{backend: sb.fakeBackend}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	s, err := mgr.Start(context.Background(), StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	snap, err := mgr.Snapshot(context.Background(), s.SessionID)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if _, err := mgr.Scroll(context.Background(), Action{
		SessionID:  s.SessionID,
		SnapshotID: snap.SnapshotID,
		Direction:  "  DOWN\t",
	}); err != nil {
		t.Fatalf("Scroll: %v", err)
	}
	if sb.lastScrollDir != "down" {
		t.Fatalf("lastScrollDir = %q, want %q", sb.lastScrollDir, "down")
	}
}
