// Package audit appends a hash-chained, hash-only record of tool activity to
// .nabd/audit.log with size-based rotation (.nabd/audit.<gen>.<first>-<last>.log)
// and authenticated/hashed rotation state (.nabd/audit.state.json). File contents
// and arguments are never written; only hashes and short sanitized
// workspace-relative details are stored.
//
// When NABD_AUDIT_ANCHOR is set, events and rotation state are authenticated
// with HMAC-SHA256 using a key derived in memory from NABD_AUDIT_ANCHOR; neither
// the anchor nor its derived key is ever written to disk. When NABD_AUDIT_ANCHOR
// is unset, the chain uses unkeyed SHA-256 (`mode: "sha256"`) for integrity
// against non-hostile corruption only.
//
// Appends, rotations, and retention pruning are serialized across processes with
// .nabd/audit.lock. Open and Verify scan .nabd/audit.state.json, all retained
// archives, and .nabd/audit.log in full.
//
// Tail-truncation and retention limitations: without an external checkpoint, a
// local attacker with write access to .nabd/ can delete trailing events, delete
// everything, or roll back the entire directory to an older signed snapshot
// without detection across separate runs. Setting NABD_AUDIT_CHECKPOINT_FILE to
// a path outside .nabd (see checkpoint.go) makes Open and Verify reject such a
// rollback with ErrAuditRollbackDetected, provided the attacker cannot also
// rewrite that file. Within a
// single running Log instance, Verify and Write detect truncation below the
// in-memory sequence counter and reject stale handles whose rotation history has
// already been pruned. A local user who can write both .nabd/ and
// NABD_AUDIT_ANCHOR can also recompute any chain or state tag.
package audit

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	dir            = ".nabd"
	fileName       = ".nabd/audit.log"
	lockName       = "audit.lock"
	AnchorEnv      = "NABD_AUDIT_ANCHOR"
	eventVersion1  = 1
	modeSHA256     = "sha256"
	modeHMACSHA256 = "hmac-sha256"

	defaultLockWait    = 10 * time.Second
	lockRetryInterval  = 10 * time.Millisecond
	maxAppendVerifyLen = 32 << 20
	maxAuditLineBytes  = 1 << 20
)

// Event is one JSON line in the audit log.
type Event struct {
	Version      int       `json:"v,omitempty"`
	Mode         string    `json:"mode,omitempty"`
	Time         time.Time `json:"time"`
	Event        string    `json:"event"`
	Tool         string    `json:"tool,omitempty"`
	ArgsSHA256   string    `json:"args_sha256,omitempty"`
	ResultSHA256 string    `json:"result_sha256,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Sequence     uint64    `json:"seq"`
	PrevHash     string    `json:"prev_hash"`
	Hash         string    `json:"hash"`
}

type hashInput struct {
	Version      int       `json:"v,omitempty"`
	Mode         string    `json:"mode,omitempty"`
	Time         time.Time `json:"time"`
	Event        string    `json:"event"`
	Tool         string    `json:"tool,omitempty"`
	ArgsSHA256   string    `json:"args_sha256,omitempty"`
	ResultSHA256 string    `json:"result_sha256,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Sequence     uint64    `json:"seq"`
	PrevHash     string    `json:"prev_hash"`
}

// Log appends events inside an already-jailed workspace root.
type Log struct {
	root *os.Root
	mu   sync.Mutex
	now  func() time.Time

	prevHash       string
	sequence       uint64
	generation     uint64
	activeBaseSeq  uint64
	activeBaseHash string
	mode           string
	hmacKey        []byte // derived in memory from NABD_AUDIT_ANCHOR; never persisted

	anchor   chainAnchor
	anchored bool
	lockWait time.Duration

	// checkpointPath is the optional external anchor (NABD_AUDIT_CHECKPOINT_FILE).
	checkpointPath string

	// Internal limits and per-instance test seams (zero/nil in production).
	maxBytes        int64
	maxArchives     int
	syncFile        func(*os.File) error
	syncDir         func(*os.File) error
	writeFile       func(*os.File, []byte) (int, error)
	createFile      func(string) error
	renameFile      func(src, dst string) error
	removeFile      func(name string) error
	onRotationStage func(stage string) error
}

// chainAnchor records the verified end of the chain, so an append can detect a
// replaced, truncated or rewritten tail without re-reading every archive.
type chainAnchor struct {
	offset     int64
	tail       []byte
	modTime    time.Time
	id         fileID
	hasID      bool
	generation uint64
}

type chainState struct {
	firstSeq      uint64
	firstPrevHash string
	lastHash      string
	seq           uint64
	size          int64
	tail          []byte
}

type auditDirListing struct {
	hasActive      bool
	hasState       bool
	diskArchives   map[string]struct{}
	tempStateFiles []string
}

type diskSnapshot struct {
	hasState       bool
	state          rotationState
	hasActive      bool
	activeInfo     os.FileInfo
	activeID       fileID
	activeState    chainState
	archiveIDs     map[uint64]fileID
	archiveRecords map[uint64]archiveMeta
	pendingOnDisk  bool
	tipSeq         uint64
	tipHash        string
	tipGen         uint64
	endSeq         uint64
	endHash        string
}

// Open binds a log to root. It does not create the log (or its lock) until the
// first Write, so a workspace without an existing log can still be read.
func Open(root *os.Root) (*Log, error) {
	return openWithLimits(root, 0, 0)
}

func openWithLimits(root *os.Root, maxBytes int64, maxArchives int) (*Log, error) {
	if root == nil {
		return nil, errors.New("audit: nil root")
	}
	l := &Log{
		root:        root,
		now:         time.Now,
		mode:        modeSHA256,
		lockWait:    defaultLockWait,
		maxBytes:    maxBytes,
		maxArchives: maxArchives,
		syncFile:    func(f *os.File) error { return f.Sync() },
		syncDir:     syncDirectory,
	}
	if value := os.Getenv(AnchorEnv); value != "" {
		sum := sha256.Sum256([]byte(value))
		key := make([]byte, len(sum))
		copy(key, sum[:])
		l.hmacKey = key
		l.mode = modeHMACSHA256
	}
	if value := os.Getenv(CheckpointEnv); value != "" {
		if err := l.validateCheckpointPath(value); err != nil {
			return nil, err
		}
		l.checkpointPath = value
	}
	if err := l.loadChain(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Log) loadChain() (err error) {
	exists, err := l.hasAuditArtifacts()
	if err != nil {
		return err
	}
	if !exists {
		l.resetToGenesis()
		return l.checkAgainstCheckpoint(0, l.genesis(), nil)
	}

	lock, err := acquireAuditLock(l.root, l.lockWait)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := lock.close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()

	// Re-check after acquiring lock in case another process removed artifacts
	// before Open acquired .nabd/audit.lock.
	listing, err := l.inspectAuditDirLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			l.resetToGenesis()
			return l.checkAgainstCheckpoint(0, l.genesis(), nil)
		}
		return err
	}
	if !listing.hasActive && !listing.hasState && len(listing.diskArchives) == 0 {
		l.resetToGenesis()
		return l.checkAgainstCheckpoint(0, l.genesis(), nil)
	}

	snap, err := l.verifyDiskLocked(listing, false)
	if err != nil {
		return err
	}
	if err := l.checkAgainstCheckpoint(snap.endSeq, snap.endHash, &snap); err != nil {
		return err
	}
	l.applySnapshot(snap)
	return nil
}

func (l *Log) resetToGenesis() {
	g := l.genesis()
	l.prevHash = g
	l.sequence = 0
	l.generation = 0
	l.activeBaseSeq = 0
	l.activeBaseHash = g
	l.anchor = chainAnchor{}
	l.anchored = false
}

func (l *Log) applySnapshot(snap diskSnapshot) {
	l.sequence = snap.endSeq
	l.prevHash = snap.endHash
	l.generation = snap.tipGen
	l.activeBaseSeq = snap.tipSeq
	l.activeBaseHash = snap.tipHash
	if snap.hasActive && snap.state.PendingArchive == nil {
		l.anchor = chainAnchor{
			offset:     snap.activeState.size,
			tail:       snap.activeState.tail,
			modTime:    snap.activeInfo.ModTime(),
			id:         snap.activeID,
			hasID:      true,
			generation: snap.tipGen,
		}
		l.anchored = true
		return
	}
	if snap.tipGen > 0 || snap.hasState {
		l.anchor = chainAnchor{
			generation: snap.tipGen,
			hasID:      false,
		}
		l.anchored = true
		return
	}
	l.anchor = chainAnchor{}
	l.anchored = false
}

func (l *Log) hasAuditArtifacts() (bool, error) {
	info, err := l.root.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("audit: inspect directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, errors.New("audit: .nabd is not a directory")
	}

	d, err := openAuditDirReadOnly(l.root)
	if err != nil {
		return false, fmt.Errorf("audit: open directory: %w", err)
	}
	defer d.Close()

	names, err := d.Readdirnames(-1)
	if err != nil {
		return false, fmt.Errorf("audit: list directory: %w", err)
	}
	for _, name := range names {
		if name == logBaseName || name == stateBaseName || isArchiveBaseName(name) || isTempStateBaseName(name) {
			return true, nil
		}
	}
	return false, nil
}

func (l *Log) inspectAuditDirLocked() (auditDirListing, error) {
	d, err := openAuditDirReadOnly(l.root)
	if err != nil {
		return auditDirListing{}, err
	}
	defer d.Close()

	names, err := d.Readdirnames(-1)
	if err != nil {
		return auditDirListing{}, fmt.Errorf("audit: list directory: %w", err)
	}
	listing := auditDirListing{
		diskArchives: make(map[string]struct{}),
	}
	for _, name := range names {
		switch {
		case name == logBaseName:
			listing.hasActive = true
		case name == stateBaseName:
			listing.hasState = true
		case isArchiveBaseName(name):
			listing.diskArchives[name] = struct{}{}
		case isTempStateBaseName(name):
			listing.tempStateFiles = append(listing.tempStateFiles, name)
		}
	}
	return listing, nil
}

func (l *Log) verifyDiskLocked(listing auditDirListing, requireFinalNewline bool) (diskSnapshot, error) {
	snap := diskSnapshot{
		hasState:       listing.hasState,
		hasActive:      listing.hasActive,
		archiveIDs:     make(map[uint64]fileID),
		archiveRecords: make(map[uint64]archiveMeta),
	}

	if !listing.hasState {
		if len(listing.diskArchives) > 0 {
			return diskSnapshot{}, errors.New("audit: rotated archive(s) found without audit.state.json")
		}
		g := l.genesis()
		snap.state = rotationState{
			statePayload: statePayload{
				Version:           stateVersion1,
				Mode:              l.mode,
				PrunedThroughHash: g,
				Archives:          []archiveMeta{},
			},
		}
		snap.tipSeq = 0
		snap.tipHash = g
		snap.tipGen = 0
		if !listing.hasActive {
			snap.endSeq = 0
			snap.endHash = g
			return snap, nil
		}
		f, info, id, state, err := l.readAndScanLogFile(logBaseName, g, 0, requireFinalNewline)
		if err != nil {
			return diskSnapshot{}, err
		}
		_ = f.Close()
		snap.activeInfo = info
		snap.activeID = id
		snap.activeState = state
		snap.endSeq = state.seq
		snap.endHash = state.lastHash
		return snap, nil
	}

	st, err := l.readStateFile()
	if err != nil {
		return diskSnapshot{}, err
	}
	snap.state = st

	remaining := make(map[string]struct{}, len(listing.diskArchives))
	for name := range listing.diskArchives {
		remaining[name] = struct{}{}
	}

	for _, meta := range st.Archives {
		if _, ok := remaining[meta.Name]; !ok {
			return diskSnapshot{}, fmt.Errorf("audit: missing rotated archive %s", meta.Name)
		}
		delete(remaining, meta.Name)
		id, err := l.verifyArchiveFile(meta)
		if err != nil {
			return diskSnapshot{}, err
		}
		snap.archiveIDs[meta.Generation] = id
		snap.archiveRecords[meta.Generation] = meta
	}

	for _, name := range st.PendingPrune {
		delete(remaining, name)
	}

	if st.PendingArchive != nil {
		pa := *st.PendingArchive
		_, paOnDisk := remaining[pa.Name]
		switch {
		case paOnDisk && !listing.hasActive:
			delete(remaining, pa.Name)
			id, err := l.verifyArchiveFile(pa)
			if err != nil {
				return diskSnapshot{}, err
			}
			snap.archiveIDs[pa.Generation] = id
			snap.archiveRecords[pa.Generation] = pa
			snap.pendingOnDisk = true
			snap.tipSeq = pa.LastSequence
			snap.tipHash = pa.LastHash
			snap.tipGen = pa.Generation
			snap.endSeq = pa.LastSequence
			snap.endHash = pa.LastHash
		case !paOnDisk && listing.hasActive:
			id, info, state, err := l.verifyActiveMatchesPending(pa)
			if err != nil {
				return diskSnapshot{}, err
			}
			snap.activeID = id
			snap.activeInfo = info
			snap.activeState = state
			snap.tipSeq, snap.tipHash, snap.tipGen = st.tip()
			snap.endSeq = pa.LastSequence
			snap.endHash = pa.LastHash
		default:
			return diskSnapshot{}, errors.New("audit: inconsistent pending rotation state")
		}
	}

	if len(remaining) > 0 {
		extra := make([]string, 0, len(remaining))
		for name := range remaining {
			extra = append(extra, name)
		}
		sort.Strings(extra)
		return diskSnapshot{}, fmt.Errorf("audit: unexpected archive file %s", extra[0])
	}

	if st.PendingArchive == nil {
		snap.tipSeq, snap.tipHash, snap.tipGen = st.tip()
		if listing.hasActive {
			f, info, id, state, err := l.readAndScanLogFile(logBaseName, snap.tipHash, snap.tipSeq, requireFinalNewline)
			if err != nil {
				return diskSnapshot{}, err
			}
			_ = f.Close()
			snap.activeInfo = info
			snap.activeID = id
			snap.activeState = state
			snap.endSeq = state.seq
			snap.endHash = state.lastHash
		} else {
			snap.endSeq = snap.tipSeq
			snap.endHash = snap.tipHash
		}
	}

	return snap, nil
}

// auditFileOpener opens a file inside .nabd for verification. Rotation passes
// the seal opener, whose handle must be flushable on platforms where syncing a
// read-only descriptor is not supported; every other path keeps the read-only
// opener.
type auditFileOpener func(*os.Root, string) (*os.File, os.FileInfo, error)

func (l *Log) readAndScanLogFile(baseName, baseHash string, baseSeq uint64, requireFinalNewline bool) (*os.File, os.FileInfo, fileID, chainState, error) {
	return l.readAndScanLogFileWith(openRegularInAuditDir, baseName, baseHash, baseSeq, requireFinalNewline)
}

func (l *Log) readAndScanLogFileWith(open auditFileOpener, baseName, baseHash string, baseSeq uint64, requireFinalNewline bool) (*os.File, os.FileInfo, fileID, chainState, error) {
	f, info, err := open(l.root, baseName)
	if err != nil {
		if baseName == logBaseName && errors.Is(err, os.ErrNotExist) {
			return nil, nil, fileID{}, chainState{}, err
		}
		return nil, nil, fileID{}, chainState{}, fmt.Errorf("audit: open %s: %w", baseName, err)
	}
	id, err := fileIdentity(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, fileID{}, chainState{}, fmt.Errorf("audit: identify %s: %w", baseName, err)
	}
	state, err := l.scanFrom(f, 0, baseHash, baseSeq, requireFinalNewline)
	if err != nil {
		_ = f.Close()
		return nil, nil, fileID{}, chainState{}, err
	}
	return f, info, id, state, nil
}

func (l *Log) verifyArchiveFile(meta archiveMeta) (fileID, error) {
	f, info, err := openRegularInAuditDir(l.root, meta.Name)
	if err != nil {
		return fileID{}, fmt.Errorf("audit: open archive %s: %w", meta.Name, err)
	}
	defer f.Close()

	if info.Size() != meta.Size {
		return fileID{}, fmt.Errorf("audit: archive %s size %d does not match expected %d", meta.Name, info.Size(), meta.Size)
	}
	id, err := fileIdentity(f)
	if err != nil {
		return fileID{}, fmt.Errorf("audit: identify archive %s: %w", meta.Name, err)
	}
	digest, err := hashOpenedFile(f, info.Size())
	if err != nil {
		return fileID{}, fmt.Errorf("audit: digest archive %s: %w", meta.Name, err)
	}
	if digest != meta.SHA256 {
		return fileID{}, fmt.Errorf("audit: archive %s digest mismatch", meta.Name)
	}
	state, err := l.scanFrom(f, 0, meta.FirstPrevHash, meta.FirstSequence-1, true)
	if err != nil {
		return fileID{}, fmt.Errorf("audit: archive %s verification failed: %w", meta.Name, err)
	}
	if state.size != meta.Size || state.seq != meta.LastSequence || state.lastHash != meta.LastHash ||
		state.firstSeq != meta.FirstSequence || state.firstPrevHash != meta.FirstPrevHash {
		return fileID{}, fmt.Errorf("audit: archive %s chain metadata mismatch", meta.Name)
	}
	return id, nil
}

func (l *Log) verifyActiveMatchesPending(pa archiveMeta) (fileID, os.FileInfo, chainState, error) {
	f, info, err := openRegularInAuditDir(l.root, logBaseName)
	if err != nil {
		return fileID{}, nil, chainState{}, fmt.Errorf("audit: open pending active log: %w", err)
	}
	defer f.Close()

	if info.Size() != pa.Size {
		return fileID{}, nil, chainState{}, fmt.Errorf("audit: active log size %d does not match pending archive %d", info.Size(), pa.Size)
	}
	id, err := fileIdentity(f)
	if err != nil {
		return fileID{}, nil, chainState{}, fmt.Errorf("audit: identify active log: %w", err)
	}
	digest, err := hashOpenedFile(f, info.Size())
	if err != nil {
		return fileID{}, nil, chainState{}, fmt.Errorf("audit: digest active log: %w", err)
	}
	if digest != pa.SHA256 {
		return fileID{}, nil, chainState{}, errors.New("audit: active log digest does not match pending archive")
	}
	state, err := l.scanFrom(f, 0, pa.FirstPrevHash, pa.FirstSequence-1, true)
	if err != nil {
		return fileID{}, nil, chainState{}, err
	}
	if state.size != pa.Size || state.seq != pa.LastSequence || state.lastHash != pa.LastHash ||
		state.firstSeq != pa.FirstSequence || state.firstPrevHash != pa.FirstPrevHash {
		return fileID{}, nil, chainState{}, errors.New("audit: active log metadata does not match pending archive")
	}
	return id, info, state, nil
}

func hashOpenedFile(f *os.File, size int64) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, size))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("read %d bytes, expected %d", n, size)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyTailAtOffset(f *os.File, offset int64, tail []byte) error {
	if len(tail) == 0 {
		return nil
	}
	tailStart := offset - int64(len(tail))
	if tailStart < 0 {
		return errors.New("audit: invalid verified tail anchor")
	}
	buf := make([]byte, len(tail))
	if _, err := f.ReadAt(buf, tailStart); err != nil {
		return fmt.Errorf("audit: re-read last record: %w", err)
	}
	if !bytes.Equal(buf, tail) {
		return errors.New("audit: anchor tail mismatch")
	}
	return nil
}

func (l *Log) verifyAnchorTransition(snap diskSnapshot) error {
	if !l.anchored {
		return nil
	}
	if snap.endSeq < l.sequence {
		return fmt.Errorf("audit: log has %d events, expected at least %d", snap.endSeq, l.sequence)
	}

	if snap.tipGen == l.anchor.generation {
		if l.anchor.hasID {
			if !snap.hasActive {
				return fmt.Errorf("audit: log has %d events, expected at least %d", snap.endSeq, l.sequence)
			}
			if snap.activeID != l.anchor.id {
				return errors.New("audit: log file identity changed since it was opened (possible replacement); refusing to append")
			}
			if snap.activeInfo.Size() < l.anchor.offset {
				return fmt.Errorf("audit: log shrank from %d to %d bytes; refusing to append", l.anchor.offset, snap.activeInfo.Size())
			}
			if len(l.anchor.tail) > 0 {
				f, _, err := openRegularInAuditDir(l.root, logBaseName)
				if err != nil {
					return err
				}
				tailErr := verifyTailAtOffset(f, l.anchor.offset, l.anchor.tail)
				_ = f.Close()
				if tailErr != nil {
					return tailErr
				}
			}
		} else if l.anchor.generation > 0 {
			if _, ok := snap.archiveRecords[l.anchor.generation]; !ok {
				return fmt.Errorf("audit: cannot verify state: archive for generation %d was pruned or is missing; reopen the audit log", l.anchor.generation)
			}
		}
		return nil
	}

	if snap.tipGen < l.anchor.generation {
		return fmt.Errorf("audit: rotation generation regressed from %d to %d", l.anchor.generation, snap.tipGen)
	}

	// At least one rotation occurred since this Log last verified the chain.
	if l.anchor.hasID {
		targetGen := l.anchor.generation + 1
		meta, ok := snap.archiveRecords[targetGen]
		if !ok {
			return fmt.Errorf("audit: cannot verify rotation transition: archive for generation %d (sequence %d) was pruned or is missing; reopen the audit log", targetGen, l.sequence)
		}
		archivedID := snap.archiveIDs[targetGen]
		if archivedID != l.anchor.id {
			return errors.New("audit: log file identity changed since it was opened (possible replacement); refusing to append")
		}
		if meta.Size < l.anchor.offset {
			return fmt.Errorf("audit: archived log shrank from %d to %d bytes; refusing to append", l.anchor.offset, meta.Size)
		}
		if len(l.anchor.tail) > 0 {
			f, _, err := openRegularInAuditDir(l.root, meta.Name)
			if err != nil {
				return err
			}
			tailErr := verifyTailAtOffset(f, l.anchor.offset, l.anchor.tail)
			_ = f.Close()
			if tailErr != nil {
				return tailErr
			}
		}
		return nil
	}

	if l.anchor.generation > 0 {
		if _, ok := snap.archiveRecords[l.anchor.generation]; !ok {
			return fmt.Errorf("audit: cannot verify rotation transition: archive for generation %d (sequence %d) was pruned or is missing; reopen the audit log", l.anchor.generation, l.sequence)
		}
	}
	return nil
}

// scanFrom verifies a section of the log. start must be a record boundary;
// baseHash/baseSeq identify the verified state immediately before start.
// requireFinalNewline rejects a partially written trailing record, which is
// only acceptable while loading an existing file.
func (l *Log) scanFrom(f *os.File, start int64, baseHash string, baseSeq uint64, requireFinalNewline bool) (chainState, error) {
	state := chainState{lastHash: baseHash, seq: baseSeq, size: start}
	if start < 0 {
		return state, errors.New("audit: invalid scan offset")
	}
	info, err := f.Stat()
	if err != nil {
		return state, fmt.Errorf("audit: stat chain: %w", err)
	}
	end := info.Size()
	if start > end {
		return state, fmt.Errorf("audit: log is shorter than the verified chain (%d < %d bytes)", end, start)
	}
	if start == end {
		return state, nil
	}

	reader := bufio.NewReaderSize(io.NewSectionReader(f, start, end-start), 64<<10)
	pos := start
	for {
		raw, readErr := readBoundedAuditLine(reader, maxAuditLineBytes)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return chainState{}, fmt.Errorf("audit: scan chain at offset %d: %w", pos, readErr)
		}
		if len(raw) > 0 {
			complete := raw[len(raw)-1] == '\n'
			line := raw
			if complete {
				line = raw[:len(raw)-1]
			}
			if !complete && requireFinalNewline {
				return chainState{}, fmt.Errorf("audit: incomplete trailing record at offset %d", pos)
			}
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var event Event
				if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
					return chainState{}, fmt.Errorf("audit: invalid event at offset %d: %w", pos, err)
				}
				state.seq++
				if err := l.validateEventPolicy(event, state.seq); err != nil {
					return chainState{}, err
				}
				if event.Sequence != state.seq || event.PrevHash != state.lastHash {
					return chainState{}, fmt.Errorf("audit: broken chain at sequence %d", state.seq)
				}
				want, err := l.computeEventHash(event)
				if err != nil || !hmac.Equal([]byte(want), []byte(event.Hash)) {
					return chainState{}, fmt.Errorf("audit: hash mismatch at sequence %d", state.seq)
				}
				if state.firstSeq == 0 {
					state.firstSeq = event.Sequence
					state.firstPrevHash = event.PrevHash
				}
				state.lastHash = event.Hash
				state.tail = append([]byte(nil), raw...)
			}
			pos += int64(len(raw))
			state.size = pos
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return chainState{}, fmt.Errorf("audit: scan chain: %w", readErr)
		}
	}
	return state, nil
}

func readBoundedAuditLine(r *bufio.Reader, maxLen int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(buf)+len(frag) > maxLen {
				return nil, fmt.Errorf("audit event line exceeds %d-byte limit", maxLen)
			}
			buf = append(buf, frag...)
		}
		if err == nil {
			return buf, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func (l *Log) validateEventPolicy(event Event, seq uint64) error {
	if l.mode == modeHMACSHA256 {
		if event.Version == 0 {
			return fmt.Errorf("audit: existing log uses legacy v0 format at sequence %d while %s is set; archive or rotate %s manually before continuing", seq, AnchorEnv, fileName)
		}
		if event.Version != eventVersion1 {
			return fmt.Errorf("audit: unsupported event version %d at sequence %d", event.Version, seq)
		}
		if event.Mode != modeHMACSHA256 {
			return fmt.Errorf("audit: existing log uses unauthenticated mode %q at sequence %d while %s is set; archive or rotate %s manually rather than downgrading", event.Mode, seq, AnchorEnv, fileName)
		}
		return nil
	}

	// Unanchored mode (NABD_AUDIT_ANCHOR unset)
	if event.Version == eventVersion1 {
		if event.Mode == modeHMACSHA256 {
			return fmt.Errorf("audit: existing log requires HMAC verification (%s) at sequence %d, but %s is unset; set %s or archive/rotate %s manually", modeHMACSHA256, seq, AnchorEnv, AnchorEnv, fileName)
		}
		if event.Mode != modeSHA256 {
			return fmt.Errorf("audit: unsupported event mode %q at sequence %d", event.Mode, seq)
		}
		return nil
	}
	if event.Version == 0 {
		if event.Mode != "" {
			return fmt.Errorf("audit: unexpected mode %q on legacy v0 event at sequence %d", event.Mode, seq)
		}
		return nil
	}
	return fmt.Errorf("audit: unsupported event version %d at sequence %d", event.Version, seq)
}

func (l *Log) genesis() string {
	return strings.Repeat("0", 64)
}

func (l *Log) computeEventHash(event Event) (string, error) {
	input := hashInput{
		Version: event.Version, Mode: event.Mode,
		Time: event.Time, Event: event.Event, Tool: event.Tool,
		ArgsSHA256: event.ArgsSHA256, ResultSHA256: event.ResultSHA256,
		Detail: event.Detail, Reason: event.Reason,
		Sequence: event.Sequence, PrevHash: event.PrevHash,
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	payload := append([]byte(event.PrevHash+"|"), data...)
	if event.Mode == modeHMACSHA256 || l.mode == modeHMACSHA256 {
		if len(l.hmacKey) == 0 {
			return "", errors.New("audit: missing HMAC key for anchored verification")
		}
		mac := hmac.New(sha256.New, l.hmacKey)
		mac.Write(payload)
		return hex.EncodeToString(mac.Sum(nil)), nil
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

// Write appends one event (rotating .nabd/audit.log when needed), links it to
// the previous hash, and fsyncs it while holding .nabd/audit.lock. The chain
// and any cross-process rotation transitions are verified under that lock. A
// failed pre-commit write does not advance the in-memory chain.
func (l *Log) Write(event Event) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	lock, lockErr := acquireAuditLock(l.root, l.lockWait)
	if lockErr != nil {
		return lockErr
	}
	defer func() {
		if closeErr := lock.close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("audit: release lock: %w", closeErr))
		}
	}()

	listing, err := l.inspectAuditDirLocked()
	if err != nil {
		return err
	}
	l.removeTempStateFilesLocked(listing.tempStateFiles)

	st, activeSize, existed, err := l.prepareWriteStateLocked(listing)
	if err != nil {
		return err
	}

	if event.Time.IsZero() {
		event.Time = l.now().UTC()
	}
	event.Version = eventVersion1
	event.Mode = l.mode
	event.Sequence = l.sequence + 1
	event.PrevHash = l.prevHash
	hash, err := l.computeEventHash(event)
	if err != nil {
		return fmt.Errorf("audit: hash event: %w", err)
	}
	event.Hash = hash
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("audit: encode event: %w", err)
	}
	data = append(data, '\n')
	line := append([]byte(nil), data...)

	if existed && activeSize > 0 && activeSize+int64(len(data)) > l.effectiveMaxBytes() {
		st, err = l.rotateActiveLocked(st)
		if err != nil {
			return err
		}
		existed = false
		activeSize = 0
	}

	if l.createFile != nil && !existed {
		if err := l.createFile(fileName); err != nil {
			return err
		}
	}
	f, info, err := openActiveLogForAppend(l.root, !existed)
	if err != nil {
		return err
	}
	id, err := fileIdentity(f)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: identify log: %w", err)
	}
	if existed && info.Size() != activeSize {
		_ = f.Close()
		return errors.New("audit: log changed while preparing append")
	}

	expectedSize := activeSize + int64(len(data))
	if _, err := l.writeBytes(f, data); err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: append event: %w", err)
	}
	if err := l.syncFile(f); err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: sync log: %w", err)
	}
	written, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("audit: stat appended log: %w", err)
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("audit: close log: %w", closeErr)
	}
	if written.Size() != expectedSize {
		return fmt.Errorf("audit: append size mismatch (%d bytes, expected %d)", written.Size(), expectedSize)
	}

	// The record is on disk and synced. Advance the in-memory chain before any
	// directory sync or retention cleanup so a retry cannot duplicate seq.
	l.sequence = event.Sequence
	l.prevHash = event.Hash
	l.anchor = chainAnchor{
		offset:     written.Size(),
		tail:       line,
		modTime:    written.ModTime(),
		id:         id,
		hasID:      true,
		generation: l.generation,
	}
	l.anchored = true

	if cpErr := l.advanceCheckpointLocked(); cpErr != nil {
		return cpErr
	}

	if !existed {
		if syncErr := l.syncLogDirectory(); syncErr != nil {
			return syncErr
		}
	}

	if len(st.Archives) > l.effectiveMaxArchives() || len(st.PendingPrune) > 0 {
		if pruneErr := l.pruneArchivesLocked(st); pruneErr != nil {
			return pruneErr
		}
	}
	return nil
}

func (l *Log) prepareWriteStateLocked(listing auditDirListing) (statePayload, int64, bool, error) {
	if l.anchored && l.anchor.hasID && listing.hasActive {
		if fast, st, size, ok, err := l.tryFastAppendVerifyLocked(listing); err != nil {
			return statePayload{}, 0, false, err
		} else if fast && ok {
			return st, size, true, nil
		}
	}

	snap, err := l.verifyDiskLocked(listing, true)
	if err != nil {
		return statePayload{}, 0, false, err
	}
	if err := l.verifyAnchorTransition(snap); err != nil {
		return statePayload{}, 0, false, err
	}
	l.applySnapshot(snap)

	st := snap.state.statePayload
	if st.PendingArchive != nil {
		if !snap.pendingOnDisk {
			if err := l.renameArchive(logBaseName, st.PendingArchive.Name); err != nil {
				return statePayload{}, 0, false, err
			}
			if err := l.syncLogDirectory(); err != nil {
				return statePayload{}, 0, false, err
			}
			if err := l.fireRotationStage("after_t3_rename"); err != nil {
				return statePayload{}, 0, false, err
			}
		}
		pa := *st.PendingArchive
		st.Archives = append(st.Archives, pa)
		st.Generation = pa.Generation
		st.PendingArchive = nil
		if err := l.writeStateAtomic(st); err != nil {
			return statePayload{}, 0, false, err
		}
		if err := l.fireRotationStage("after_t4_commit"); err != nil {
			return statePayload{}, 0, false, err
		}
		l.updateAfterRotationCommit(pa)
		return st, 0, false, nil
	}

	if snap.hasActive {
		return st, snap.activeInfo.Size(), true, nil
	}
	return st, 0, false, nil
}

func (l *Log) tryFastAppendVerifyLocked(listing auditDirListing) (bool, statePayload, int64, bool, error) {
	var st statePayload
	if listing.hasState {
		loaded, err := l.readStateFile()
		if err != nil {
			return false, statePayload{}, 0, false, err
		}
		if loaded.PendingArchive != nil || len(loaded.PendingPrune) > 0 || loaded.Generation != l.anchor.generation {
			return false, statePayload{}, 0, false, nil
		}
		if len(listing.diskArchives) != len(loaded.Archives) {
			return false, statePayload{}, 0, false, nil
		}
		for _, a := range loaded.Archives {
			if _, ok := listing.diskArchives[a.Name]; !ok {
				return false, statePayload{}, 0, false, nil
			}
		}
		st = loaded.statePayload
	} else {
		if len(listing.diskArchives) > 0 || l.anchor.generation != 0 {
			return false, statePayload{}, 0, false, nil
		}
		st = statePayload{
			Version:           stateVersion1,
			Mode:              l.mode,
			PrunedThroughHash: l.genesis(),
			Archives:          []archiveMeta{},
		}
	}

	f, info, err := openRegularInAuditDir(l.root, logBaseName)
	if err != nil {
		return false, statePayload{}, 0, false, fmt.Errorf("audit: open log: %w", err)
	}
	defer f.Close()

	id, err := fileIdentity(f)
	if err != nil {
		return false, statePayload{}, 0, false, fmt.Errorf("audit: identify log: %w", err)
	}
	if id != l.anchor.id {
		return false, statePayload{}, 0, false, nil
	}
	if err := l.verifyAppendPoint(f, info, id); err != nil {
		return false, statePayload{}, 0, false, err
	}
	return true, st, info.Size(), true, nil
}

func (l *Log) rotateActiveLocked(st statePayload) (statePayload, error) {
	// T1: full verification of active audit.log before sealing it into an archive.
	f, info, _, state, err := l.readAndScanLogFileWith(openRegularForSealInAuditDir, logBaseName, l.activeBaseHash, l.activeBaseSeq, true)
	if err != nil {
		return st, err
	}
	digest, hashErr := hashOpenedFile(f, info.Size())
	syncErr := l.syncFile(f)
	closeErr := f.Close()
	if err := errors.Join(hashErr, syncErr, closeErr); err != nil {
		return st, fmt.Errorf("audit: prepare archive: %w", err)
	}
	if state.size != info.Size() || state.firstSeq == 0 || state.seq == 0 {
		return st, errors.New("audit: active log has no valid records to rotate")
	}

	nextGen := st.Generation + 1
	archiveName := archiveNameFor(nextGen, state.firstSeq, state.seq)
	if _, statErr := l.root.Lstat(dir + "/" + archiveName); statErr == nil {
		return st, fmt.Errorf("audit: archive %s already exists: %w", archiveName, os.ErrExist)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return st, fmt.Errorf("audit: inspect archive %s: %w", archiveName, statErr)
	}

	pa := archiveMeta{
		Name:          archiveName,
		Generation:    nextGen,
		FirstSequence: state.firstSeq,
		LastSequence:  state.seq,
		FirstPrevHash: state.firstPrevHash,
		LastHash:      state.lastHash,
		Size:          info.Size(),
		SHA256:        digest,
	}

	// T2: durably record pending rotation intent before renaming audit.log.
	st.PendingArchive = &pa
	if err := l.writeStateAtomic(st); err != nil {
		return st, err
	}
	if err := l.fireRotationStage("after_t2_intent"); err != nil {
		return st, err
	}

	// T3: move audit.log to archiveName without overwriting existing files.
	if err := l.renameArchive(logBaseName, pa.Name); err != nil {
		return st, err
	}
	if err := l.syncLogDirectory(); err != nil {
		return st, err
	}
	if err := l.fireRotationStage("after_t3_rename"); err != nil {
		return st, err
	}

	// T4: commit archive into rotation state.
	st.Archives = append(st.Archives, pa)
	st.Generation = pa.Generation
	st.PendingArchive = nil
	if err := l.writeStateAtomic(st); err != nil {
		return st, err
	}
	if err := l.fireRotationStage("after_t4_commit"); err != nil {
		return st, err
	}

	l.updateAfterRotationCommit(pa)
	return st, nil
}

func (l *Log) updateAfterRotationCommit(pa archiveMeta) {
	l.sequence = pa.LastSequence
	l.prevHash = pa.LastHash
	l.generation = pa.Generation
	l.activeBaseSeq = pa.LastSequence
	l.activeBaseHash = pa.LastHash
	l.anchor = chainAnchor{
		generation: pa.Generation,
		hasID:      false,
	}
	l.anchored = true
}

func (l *Log) pruneArchivesLocked(st statePayload) error {
	maxKeep := l.effectiveMaxArchives()

	if len(st.Archives) > maxKeep {
		dropCount := len(st.Archives) - maxKeep
		dropped := st.Archives[:dropCount]
		lastDropped := dropped[len(dropped)-1]
		st.PrunedThroughSeq = lastDropped.LastSequence
		st.PrunedThroughHash = lastDropped.LastHash
		for _, d := range dropped {
			st.PendingPrune = append(st.PendingPrune, d.Name)
		}
		st.Archives = append([]archiveMeta(nil), st.Archives[dropCount:]...)

		// T6a: commit pruned_through + pending_prune before unlinking files.
		if err := l.writeStateAtomic(st); err != nil {
			return err
		}
		if err := l.fireRotationStage("after_t6a_prune_state"); err != nil {
			return err
		}
	}

	if len(st.PendingPrune) == 0 {
		return nil
	}

	// T6b: delete files queued in pending_prune, keeping any failed deletions
	// queued so a subsequent Write resumes cleanup without losing state.
	var remaining []string
	var removeErrs []error
	removedAny := false
	for _, name := range st.PendingPrune {
		if err := l.removeArchiveFile(name); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			remaining = append(remaining, name)
			removeErrs = append(removeErrs, fmt.Errorf("audit: remove pruned archive %s: %w", name, err))
			continue
		}
		removedAny = true
	}
	if removedAny {
		if err := l.syncLogDirectory(); err != nil {
			removeErrs = append(removeErrs, err)
		}
	}
	if err := l.fireRotationStage("after_t6b_remove"); err != nil {
		removeErrs = append(removeErrs, err)
	}
	if len(removeErrs) > 0 {
		if len(remaining) > 0 && len(remaining) != len(st.PendingPrune) {
			st.PendingPrune = remaining
			_ = l.writeStateAtomic(st)
		}
		return errors.Join(removeErrs...)
	}

	// T6c: clear pending_prune once all queued deletions are durable.
	st.PendingPrune = nil
	if err := l.writeStateAtomic(st); err != nil {
		return err
	}
	return nil
}

// verifyAppendPoint revalidates the active log under the cross-process lock,
// verifies any records another writer appended since the last known offset,
// and refreshes the in-memory chain head.
func (l *Log) verifyAppendPoint(f *os.File, info os.FileInfo, id fileID) error {
	size := info.Size()

	if l.anchored && l.anchor.hasID && id != l.anchor.id {
		return errors.New("audit: log file identity changed since it was opened (possible replacement); refusing to append")
	}
	if size < l.anchor.offset {
		return fmt.Errorf("audit: log shrank from %d to %d bytes; refusing to append", l.anchor.offset, size)
	}

	if !l.anchored || !l.anchor.hasID {
		if size > 0 {
			state, err := l.scanFrom(f, 0, l.activeBaseHash, l.activeBaseSeq, true)
			if err != nil {
				return err
			}
			l.prevHash, l.sequence = state.lastHash, state.seq
			l.anchor = chainAnchor{
				offset:     state.size,
				tail:       state.tail,
				modTime:    info.ModTime(),
				id:         id,
				hasID:      true,
				generation: l.generation,
			}
		} else {
			l.anchor.id = id
			l.anchor.hasID = true
			l.anchor.modTime = info.ModTime()
			l.anchor.generation = l.generation
		}
		l.anchored = true
		return nil
	}

	switch {
	case size > l.anchor.offset:
		if size-l.anchor.offset > maxAppendVerifyLen {
			return fmt.Errorf("audit: %d unverified bytes appended; refusing to append", size-l.anchor.offset)
		}
		state, err := l.scanFrom(f, l.anchor.offset, l.prevHash, l.sequence, true)
		if err != nil {
			return err
		}
		l.prevHash, l.sequence = state.lastHash, state.seq
		l.anchor.offset = state.size
		l.anchor.tail = state.tail
		l.anchor.modTime = info.ModTime()
	case size == l.anchor.offset:
		if !info.ModTime().Equal(l.anchor.modTime) {
			// Metadata changed without a size change: a prefix may have been
			// rewritten. Re-verify the whole active file from its base.
			state, err := l.scanFrom(f, 0, l.activeBaseHash, l.activeBaseSeq, true)
			if err != nil {
				return err
			}
			if state.size != size {
				return errors.New("audit: log changed while it was being verified")
			}
			l.prevHash, l.sequence = state.lastHash, state.seq
			l.anchor.tail = state.tail
			l.anchor.modTime = info.ModTime()
			break
		}
		if len(l.anchor.tail) > 0 {
			if err := verifyTailAtOffset(f, l.anchor.offset, l.anchor.tail); err != nil {
				// A trailing blank line or a rewritten tail invalidates the fast
				// path; re-verify the active file before deciding to fail.
				state, scanErr := l.scanFrom(f, 0, l.activeBaseHash, l.activeBaseSeq, true)
				if scanErr != nil {
					return scanErr
				}
				if state.size != size {
					return errors.New("audit: log changed while it was being verified")
				}
				l.prevHash, l.sequence = state.lastHash, state.seq
				l.anchor.tail = state.tail
				l.anchor.modTime = info.ModTime()
			}
		}
	}
	l.anchor.id = id
	l.anchor.hasID = true
	l.anchor.generation = l.generation
	return nil
}

func (l *Log) syncLogDirectory() error {
	d, err := openAuditDirReadOnly(l.root)
	if err != nil {
		return fmt.Errorf("audit: open .nabd for sync: %w", err)
	}
	defer d.Close()
	if err := l.syncDir(d); err != nil {
		return fmt.Errorf("audit: sync .nabd directory: %w", err)
	}
	return nil
}

// Verify checks .nabd/audit.state.json, all retained archives, and .nabd/audit.log
// for contiguous sequence numbers, modes, and cryptographic hashes/HMACs. It
// prevents silent forged appends when NABD_AUDIT_ANCHOR is held outside the
// writable log, though without an external checkpoint a fresh Verify cannot
// detect tail truncation, full deletion, or full-directory rollback across
// separate process runs.
func (l *Log) Verify() (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	exists, err := l.hasAuditArtifacts()
	if err != nil {
		return err
	}
	if !exists {
		if l.sequence != 0 {
			return fmt.Errorf("audit: log has 0 events, expected %d", l.sequence)
		}
		return nil
	}

	lock, lockErr := acquireAuditLock(l.root, l.lockWait)
	if lockErr != nil {
		return lockErr
	}
	defer func() {
		if closeErr := lock.close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("audit: release lock: %w", closeErr))
		}
	}()

	listing, err := l.inspectAuditDirLocked()
	if err != nil {
		return err
	}
	snap, err := l.verifyDiskLocked(listing, false)
	if err != nil {
		return err
	}
	if err := l.verifyAnchorTransition(snap); err != nil {
		return err
	}
	if err := l.checkAgainstCheckpoint(snap.endSeq, snap.endHash, &snap); err != nil {
		return err
	}
	l.applySnapshot(snap)
	return nil
}
