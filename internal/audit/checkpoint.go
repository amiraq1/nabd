package audit

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// CheckpointEnv names an optional file, outside .nabd, that records the newest
// (sequence, hash) pair this log has written. It is the out-of-band anchor that
// lets a fresh process notice that .nabd was replaced by an older snapshot
// whose chain and HMAC are still valid (NB-AUD-01).
//
// The checkpoint only helps when it lives somewhere an attacker who can roll
// back .nabd cannot also roll back: another volume, a mount the workspace user
// cannot write, or a location synced off the machine. If the same principal can
// write both, they can rewrite both. This is documented in docs/THREAT_MODEL.md.
const CheckpointEnv = "NABD_AUDIT_CHECKPOINT_FILE"

const checkpointVersion1 = 1

// ErrAuditRollbackDetected is returned when the local log is older than, or
// disagrees with, the external checkpoint.
var ErrAuditRollbackDetected = errors.New("audit: rollback detected against external checkpoint")

// checkpoint is the persisted external anchor. Tag authenticates it with the
// same key mode as the log (HMAC when NABD_AUDIT_ANCHOR is set, else SHA-256
// against accidental corruption only).
type checkpoint struct {
	Version int    `json:"v"`
	Mode    string `json:"mode"`
	Seq     uint64 `json:"seq"`
	Hash    string `json:"hash"`
	Tag     string `json:"tag"`
}

func (l *Log) checkpointTag(cp checkpoint) string {
	payload := []byte("nabd-audit-checkpoint\x00" + cp.Mode + "\x00" + strconv.FormatUint(cp.Seq, 10) + "\x00" + cp.Hash)
	if cp.Mode == modeHMACSHA256 && len(l.hmacKey) > 0 {
		mac := hmac.New(sha256.New, l.hmacKey)
		mac.Write(payload)
		return hex.EncodeToString(mac.Sum(nil))
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// validateCheckpointPath requires an absolute path that does not resolve into
// the workspace's .nabd directory, where an attacker restoring a snapshot would
// restore the anchor with it.
func (l *Log) validateCheckpointPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("audit: %s must be an absolute path", CheckpointEnv)
	}
	nabd := filepath.Join(l.root.Name(), dir)
	if !filepath.IsAbs(nabd) {
		abs, err := filepath.Abs(nabd)
		if err != nil {
			return fmt.Errorf("audit: resolve workspace: %w", err)
		}
		nabd = abs
	}
	if pathWithin(resolveExisting(path), resolveExisting(nabd)) {
		return fmt.Errorf("audit: %s must be outside %s", CheckpointEnv, dir)
	}
	return nil
}

// resolveExisting resolves symlinks for the longest existing prefix of p, so a
// not-yet-created file is compared by its real parent location.
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	var tail []string
	for cur := p; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func pathWithin(child, parent string) bool {
	if runtime.GOOS == "windows" {
		child, parent = strings.ToLower(child), strings.ToLower(parent)
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// readCheckpoint returns the stored checkpoint. A missing file yields
// os.ErrNotExist; anything unreadable or unauthentic is an error, never a
// silent "no checkpoint".
func (l *Log) readCheckpoint(path string) (checkpoint, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return checkpoint{}, err
	}
	var cp checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return checkpoint{}, fmt.Errorf("audit: checkpoint %s is not valid: %w", path, err)
	}
	if cp.Version != checkpointVersion1 || (cp.Mode != modeSHA256 && cp.Mode != modeHMACSHA256) || !isHex64(cp.Hash) {
		return checkpoint{}, fmt.Errorf("audit: checkpoint %s has an unsupported or malformed record", path)
	}
	if cp.Mode != l.mode {
		return checkpoint{}, fmt.Errorf("audit: checkpoint was written in %s mode but the log is in %s mode", cp.Mode, l.mode)
	}
	if !hmac.Equal([]byte(cp.Tag), []byte(l.checkpointTag(cp))) {
		return checkpoint{}, fmt.Errorf("audit: checkpoint %s failed authentication", path)
	}
	return cp, nil
}

// writeCheckpointFile replaces the checkpoint atomically: write a temp file in
// the same directory, fsync it, rename over the target, fsync the directory.
func (l *Log) writeCheckpointFile(path string, cp checkpoint) error {
	cp.Version = checkpointVersion1
	cp.Mode = l.mode
	cp.Tag = l.checkpointTag(cp)
	data, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("audit: create checkpoint directory: %w", err)
	}
	tmp, err := os.CreateTemp(parent, ".audit-checkpoint-*")
	if err != nil {
		return fmt.Errorf("audit: create checkpoint temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("audit: write checkpoint: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("audit: sync checkpoint: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("audit: close checkpoint: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("audit: replace checkpoint: %w", err)
	}
	if d, err := os.Open(parent); err == nil {
		_ = l.syncDir(d) // best effort; unsupported on some platforms
		_ = d.Close()
	}
	return nil
}

// advanceCheckpointLocked records the newest event. It never moves the
// checkpoint backwards.
func (l *Log) advanceCheckpointLocked() error {
	if l.checkpointPath == "" {
		return nil
	}
	if cur, err := l.readCheckpoint(l.checkpointPath); err == nil && cur.Seq >= l.sequence {
		return nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := l.writeCheckpointFile(l.checkpointPath, checkpoint{Seq: l.sequence, Hash: l.prevHash}); err != nil {
		return fmt.Errorf("audit: event %d was written but the external checkpoint was not updated: %w", l.sequence, err)
	}
	return nil
}

// checkAgainstCheckpoint compares the verified local chain end with the
// external checkpoint. snap may be nil when no audit files exist.
func (l *Log) checkAgainstCheckpoint(localSeq uint64, localHash string, snap *diskSnapshot) error {
	if l.checkpointPath == "" {
		return nil
	}
	cp, err := l.readCheckpoint(l.checkpointPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil // first run with the anchor enabled
	}
	if err != nil {
		return err
	}
	switch {
	case cp.Seq > localSeq:
		return fmt.Errorf("%w: local log ends at sequence %d, checkpoint is at %d", ErrAuditRollbackDetected, localSeq, cp.Seq)
	case cp.Seq == localSeq:
		if !hmac.Equal([]byte(cp.Hash), []byte(localHash)) {
			return fmt.Errorf("%w: hash differs at sequence %d", ErrAuditRollbackDetected, cp.Seq)
		}
		return nil
	case cp.Seq == 0 || snap == nil:
		return nil
	}
	hash, found, err := l.hashAtSequence(*snap, cp.Seq)
	if err != nil {
		return err
	}
	if !found {
		// Retention pruned the checkpointed event, so it cannot be compared.
		// The local chain is still longer than the checkpoint.
		return nil
	}
	if !hmac.Equal([]byte(cp.Hash), []byte(hash)) {
		return fmt.Errorf("%w: local history diverges at sequence %d", ErrAuditRollbackDetected, cp.Seq)
	}
	return nil
}

// hashAtSequence finds the hash of event seq in the already verified files.
func (l *Log) hashAtSequence(snap diskSnapshot, seq uint64) (string, bool, error) {
	if seq == snap.state.PrunedThroughSeq && seq != 0 {
		return snap.state.PrunedThroughHash, true, nil
	}
	var names []string
	for _, a := range snap.state.Archives {
		if seq >= a.FirstSequence && seq <= a.LastSequence {
			names = append(names, a.Name)
		}
	}
	if snap.state.PendingArchive != nil {
		a := *snap.state.PendingArchive
		if seq >= a.FirstSequence && seq <= a.LastSequence {
			names = append(names, a.Name)
		}
	}
	if snap.hasActive {
		names = append(names, logBaseName)
	}
	for _, name := range names {
		hash, found, err := l.scanForSequence(name, seq)
		if err != nil || found {
			return hash, found, err
		}
	}
	return "", false, nil
}

func (l *Log) scanForSequence(name string, seq uint64) (string, bool, error) {
	f, err := l.root.Open(dir + "/" + name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("audit: open %s: %w", name, err)
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64<<10)
	for {
		raw, readErr := readBoundedAuditLine(reader, maxAuditLineBytes)
		if len(raw) > 0 {
			var ev Event
			if json.Unmarshal(raw, &ev) == nil && ev.Sequence == seq {
				return ev.Hash, true, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("audit: scan %s: %w", name, readErr)
		}
	}
}
