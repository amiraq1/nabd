package audit

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	logBaseName        = "audit.log"
	stateBaseName      = "audit.state.json"
	stateFileName      = ".nabd/audit.state.json"
	stateTmpPrefix     = ".audit.state.tmp-"
	stateVersion1      = 1
	defaultMaxLogBytes = 2 << 20 // 2 MiB
	defaultMaxArchives = 5
	maxStateFileBytes  = 1 << 20
)

type archiveMeta struct {
	Name          string `json:"name"`
	Generation    uint64 `json:"gen"`
	FirstSequence uint64 `json:"first_seq"`
	LastSequence  uint64 `json:"last_seq"`
	FirstPrevHash string `json:"first_prev_hash"`
	LastHash      string `json:"last_hash"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}

type statePayload struct {
	Version           int           `json:"v"`
	Mode              string        `json:"mode"`
	Generation        uint64        `json:"generation"`
	PrunedThroughSeq  uint64        `json:"pruned_through_seq"`
	PrunedThroughHash string        `json:"pruned_through_hash"`
	Archives          []archiveMeta `json:"archives"`
	PendingArchive    *archiveMeta  `json:"pending_archive,omitempty"`
	PendingPrune      []string      `json:"pending_prune,omitempty"`
}

type rotationState struct {
	statePayload
	Tag string `json:"tag"`
}

func (p statePayload) tip() (uint64, string, uint64) {
	if len(p.Archives) > 0 {
		last := p.Archives[len(p.Archives)-1]
		return last.LastSequence, last.LastHash, p.Generation
	}
	return p.PrunedThroughSeq, p.PrunedThroughHash, p.Generation
}

func archiveNameFor(gen, firstSeq, lastSeq uint64) string {
	return fmt.Sprintf("audit.%06d.%d-%d.log", gen, firstSeq, lastSeq)
}

func isArchiveBaseName(name string) bool {
	return name != logBaseName &&
		!strings.ContainsAny(name, `/\`) &&
		strings.HasPrefix(name, "audit.") &&
		strings.HasSuffix(name, ".log")
}

func isTempStateBaseName(name string) bool {
	return !strings.ContainsAny(name, `/\`) && strings.HasPrefix(name, stateTmpPrefix)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (l *Log) computeStateTag(p statePayload) (string, error) {
	if p.Archives == nil {
		p.Archives = []archiveMeta{}
	}
	data, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("audit: encode state payload: %w", err)
	}
	payload := append([]byte("audit-state-v1|"), data...)
	if l.mode == modeHMACSHA256 {
		if len(l.hmacKey) == 0 {
			return "", errors.New("audit: missing HMAC key for anchored state verification")
		}
		mac := hmac.New(sha256.New, l.hmacKey)
		mac.Write(payload)
		return hex.EncodeToString(mac.Sum(nil)), nil
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func (l *Log) decodeAndVerifyState(raw []byte) (rotationState, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return rotationState{}, errors.New("audit: empty rotation state")
	}
	if len(raw) > maxStateFileBytes {
		return rotationState{}, fmt.Errorf("audit: rotation state exceeds %d bytes", maxStateFileBytes)
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return rotationState{}, errors.New("audit: rotation state contains invalid UTF-8 or NUL bytes")
	}
	if err := validateNoDuplicateJSONKeys(trimmed); err != nil {
		return rotationState{}, err
	}

	var st rotationState
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return rotationState{}, fmt.Errorf("audit: invalid rotation state: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return rotationState{}, errors.New("audit: trailing data in rotation state")
	}

	if err := l.validateStatePolicy(st); err != nil {
		return rotationState{}, err
	}
	wantTag, err := l.computeStateTag(st.statePayload)
	if err != nil || !hmac.Equal([]byte(wantTag), []byte(st.Tag)) {
		return rotationState{}, errors.New("audit: rotation state integrity tag mismatch")
	}
	if err := l.validateStateStructure(st.statePayload); err != nil {
		return rotationState{}, err
	}
	if st.Archives == nil {
		st.Archives = []archiveMeta{}
	}
	return st, nil
}

func (l *Log) validateStatePolicy(st rotationState) error {
	if st.Version != stateVersion1 {
		return fmt.Errorf("audit: unsupported rotation state version %d", st.Version)
	}
	if l.mode == modeHMACSHA256 {
		if st.Mode != modeHMACSHA256 {
			return fmt.Errorf("audit: existing rotation state uses mode %q while %s is set; archive or rotate %s manually rather than downgrading", st.Mode, AnchorEnv, fileName)
		}
		return nil
	}
	if st.Mode == modeHMACSHA256 {
		return fmt.Errorf("audit: existing rotation state requires HMAC verification (%s), but %s is unset; set %s or archive/rotate %s manually", modeHMACSHA256, AnchorEnv, AnchorEnv, fileName)
	}
	if st.Mode != modeSHA256 {
		return fmt.Errorf("audit: unsupported rotation state mode %q", st.Mode)
	}
	return nil
}

func (l *Log) validateStateStructure(p statePayload) error {
	if p.PrunedThroughSeq == 0 {
		if p.PrunedThroughHash != l.genesis() {
			return errors.New("audit: invalid genesis pruned_through_hash in rotation state")
		}
	} else {
		if !isHex64(p.PrunedThroughHash) {
			return errors.New("audit: invalid pruned_through_hash in rotation state")
		}
		if p.Generation == 0 {
			return errors.New("audit: pruned_through_seq requires generation > 0")
		}
	}

	expectedSeq := p.PrunedThroughSeq + 1
	expectedPrevHash := p.PrunedThroughHash
	var prevGen uint64
	seenNames := make(map[string]struct{}, len(p.Archives)+2)

	for _, a := range p.Archives {
		if err := validateArchiveMeta(a, prevGen, p.Generation, expectedSeq, expectedPrevHash); err != nil {
			return err
		}
		if _, dup := seenNames[a.Name]; dup {
			return fmt.Errorf("audit: duplicate archive %s in rotation state", a.Name)
		}
		seenNames[a.Name] = struct{}{}
		prevGen = a.Generation
		expectedSeq = a.LastSequence + 1
		expectedPrevHash = a.LastHash
	}

	if p.Generation > 0 && len(p.Archives) == 0 && p.PrunedThroughSeq == 0 && p.PendingArchive == nil {
		return errors.New("audit: rotation state generation > 0 has no archive history")
	}

	if p.PendingArchive != nil {
		pa := *p.PendingArchive
		if err := validateArchiveMeta(pa, p.Generation, p.Generation+1, expectedSeq, expectedPrevHash); err != nil {
			return fmt.Errorf("audit: invalid pending archive: %w", err)
		}
		if pa.Generation != p.Generation+1 {
			return fmt.Errorf("audit: pending archive generation %d does not follow %d", pa.Generation, p.Generation)
		}
		if _, dup := seenNames[pa.Name]; dup {
			return fmt.Errorf("audit: duplicate pending archive %s", pa.Name)
		}
		seenNames[pa.Name] = struct{}{}
	}

	seenPrune := make(map[string]struct{}, len(p.PendingPrune))
	for _, name := range p.PendingPrune {
		if !isArchiveBaseName(name) {
			return fmt.Errorf("audit: invalid pending_prune entry %q", name)
		}
		if _, conflict := seenNames[name]; conflict {
			return fmt.Errorf("audit: pending_prune %q conflicts with active archive", name)
		}
		if _, dup := seenPrune[name]; dup {
			return fmt.Errorf("audit: duplicate pending_prune %q", name)
		}
		seenPrune[name] = struct{}{}
	}
	return nil
}

func validateArchiveMeta(a archiveMeta, prevGen, maxGen, expectedSeq uint64, expectedPrevHash string) error {
	if !isArchiveBaseName(a.Name) {
		return fmt.Errorf("audit: invalid archive name %q", a.Name)
	}
	if a.Generation <= prevGen || a.Generation > maxGen {
		return fmt.Errorf("audit: archive %s has out-of-order generation %d", a.Name, a.Generation)
	}
	if a.FirstSequence != expectedSeq || a.LastSequence < a.FirstSequence {
		return fmt.Errorf("audit: archive %s has sequence range %d-%d, want start %d", a.Name, a.FirstSequence, a.LastSequence, expectedSeq)
	}
	if a.Name != archiveNameFor(a.Generation, a.FirstSequence, a.LastSequence) {
		return fmt.Errorf("audit: archive %s does not match canonical name", a.Name)
	}
	if a.FirstPrevHash != expectedPrevHash || !isHex64(a.FirstPrevHash) {
		return fmt.Errorf("audit: archive %s has invalid first_prev_hash", a.Name)
	}
	if !isHex64(a.LastHash) || !isHex64(a.SHA256) || a.Size <= 0 {
		return fmt.Errorf("audit: archive %s has invalid digest or size", a.Name)
	}
	return nil
}

func (l *Log) readStateFile() (rotationState, error) {
	f, info, err := openRegularInAuditDir(l.root, stateBaseName)
	if err != nil {
		return rotationState{}, fmt.Errorf("audit: open rotation state: %w", err)
	}
	defer f.Close()

	if info.Size() > maxStateFileBytes {
		return rotationState{}, fmt.Errorf("audit: rotation state exceeds %d bytes", maxStateFileBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStateFileBytes+1))
	if err != nil {
		return rotationState{}, fmt.Errorf("audit: read rotation state: %w", err)
	}
	if int64(len(raw)) > maxStateFileBytes {
		return rotationState{}, fmt.Errorf("audit: rotation state exceeds %d bytes", maxStateFileBytes)
	}
	return l.decodeAndVerifyState(raw)
}

func (l *Log) writeStateAtomic(p statePayload) error {
	if p.Archives == nil {
		p.Archives = []archiveMeta{}
	}
	tag, err := l.computeStateTag(p)
	if err != nil {
		return err
	}
	st := rotationState{statePayload: p, Tag: tag}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("audit: encode rotation state: %w", err)
	}
	raw = append(raw, '\n')

	tmpBase := stateTmpPrefix + randomHex(8)
	if l.createFile != nil {
		if err := l.createFile(dir + "/" + tmpBase); err != nil {
			return err
		}
	}
	f, err := openTempInAuditDir(l.root, tmpBase)
	if err != nil {
		return err
	}
	cleanupTmp := func() { _ = l.root.Remove(dir + "/" + tmpBase) }

	_, writeErr := l.writeBytes(f, raw)
	var syncErr error
	if writeErr == nil {
		syncErr = l.syncFile(f)
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		cleanupTmp()
		return fmt.Errorf("audit: write rotation state: %w", err)
	}
	if err := l.renamePath(dir+"/"+tmpBase, stateFileName); err != nil {
		cleanupTmp()
		return fmt.Errorf("audit: commit rotation state: %w", err)
	}
	if err := l.syncLogDirectory(); err != nil {
		return err
	}
	return nil
}

func (l *Log) removeTempStateFilesLocked(names []string) {
	for _, name := range names {
		if isTempStateBaseName(name) {
			_ = l.root.Remove(dir + "/" + name)
		}
	}
}

func validateNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("audit: invalid JSON in rotation state: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("audit: rotation state must be a JSON object")
	}
	if err := validateJSONObjectTokens(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("audit: unexpected trailing JSON data in rotation state")
	}
	return nil
}

func validateJSONObjectTokens(dec *json.Decoder) error {
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("audit: invalid JSON key in rotation state: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("audit: expected string key in rotation state")
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("audit: duplicate JSON key %q in rotation state", key)
		}
		seen[key] = struct{}{}
		if err := validateJSONValueTokens(dec); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("audit: invalid JSON object termination in rotation state: %w", err)
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return errors.New("audit: expected '}' in rotation state")
	}
	return nil
}

func validateJSONValueTokens(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("audit: invalid JSON value in rotation state: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateJSONObjectTokens(dec)
	case '[':
		for dec.More() {
			if err := validateJSONValueTokens(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("audit: invalid JSON array termination in rotation state: %w", err)
		}
		if d, ok := endTok.(json.Delim); !ok || d != ']' {
			return errors.New("audit: expected ']' in rotation state")
		}
		return nil
	default:
		return fmt.Errorf("audit: unexpected JSON delimiter %q in rotation state", delim)
	}
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%p", buf))))[:n*2]
	}
	return hex.EncodeToString(buf)
}

func (l *Log) effectiveMaxBytes() int64 {
	if l != nil && l.maxBytes > 0 {
		return l.maxBytes
	}
	return defaultMaxLogBytes
}

func (l *Log) effectiveMaxArchives() int {
	if l != nil && l.maxArchives > 0 {
		return l.maxArchives
	}
	return defaultMaxArchives
}

func (l *Log) writeBytes(f *os.File, data []byte) (int, error) {
	if l.writeFile != nil {
		return l.writeFile(f, data)
	}
	return f.Write(data)
}

func (l *Log) renamePath(srcRel, dstRel string) error {
	if l.renameFile != nil {
		return l.renameFile(srcRel, dstRel)
	}
	return l.root.Rename(srcRel, dstRel)
}

func (l *Log) renameArchive(srcBase, dstBase string) error {
	if l.renameFile != nil {
		return l.renameFile(dir+"/"+srcBase, dir+"/"+dstBase)
	}
	return renameArchiveNoReplace(l.root, srcBase, dstBase)
}

func (l *Log) removeArchiveFile(baseName string) error {
	rel := dir + "/" + baseName
	if l.removeFile != nil {
		return l.removeFile(rel)
	}
	return l.root.Remove(rel)
}

func (l *Log) fireRotationStage(stage string) error {
	if l.onRotationStage != nil {
		return l.onRotationStage(stage)
	}
	return nil
}
