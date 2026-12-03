// Package browser is the host-side integration layer for
// github.com/amiraq1/nabd-browse.
//
// Security boundary: this package keeps nabdbrowse.HumanControl inside the
// host. Model-facing tools never receive a session or a control handle, and
// Approve/Reject/ResolveUnknownOutcome are only invoked after an explicit
// human decision delivered through the TUI gate (see ApprovalRequest).
package browser

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

const (
	// DefaultMode requires an out-of-band human approval for mutating actions.
	DefaultMode = "interactive-approval"
	// DefaultProfile keeps browser storage ephemeral.
	DefaultProfile = "ephemeral"

	maxSessions    = 4
	auditDirName   = "browse-audit"
	profileDirName = "browse-profiles"
	shotDirName    = "browse-shots"
	maxSummaryLine = 480
)

// Errors returned by the manager. They never contain field values.
var (
	ErrClosed               = errors.New("browser manager is closed")
	ErrUnknownSession       = errors.New("unknown browser session")
	ErrHumanRejected        = errors.New("browser action rejected by the human operator")
	ErrUnknownOutcomeLocked = errors.New("UNKNOWN_OUTCOME: page state is unverified; mutating browser actions are locked until a human verifies the page and lifts the lock in the TUI (/browse unknown <session_id> [note])")
	ErrModelApprovalID      = errors.New("approval_id is host-managed and must not be supplied by the model; retry the same call without it and the host will request human approval")
)

// Config configures a Manager. Workspace is the agent workspace; the default
// audit directory is <Workspace>/.nabd/browse-audit with 0700 permissions.
type Config struct {
	Workspace           string
	Mode                string
	Profile             string
	UserDataDir         string
	AuditDir            string
	AuditCheckpointPath string
	AuditKeysPath       string
	ShotDir             string
	Now                 func() time.Time
	// Opener overrides session creation. The host leaves it nil in production;
	// tests use it to exercise the approval gate without a live browser.
	Opener Opener
}

// Backend is the session subset the manager drives. *nabdbrowse.Session
// satisfies it; hosts and tests may supply a fake. It exposes no approval
// method, matching the library's split between sessions and HumanControl.
type Backend interface {
	ID() string
	TargetID() string
	Mode() nabdbrowse.Mode
	Generation() uint64
	Close() error
	Goto(ctx context.Context, rawURL string, opts ...nabdbrowse.CallOption) (*nabdbrowse.GotoResult, error)
	Snapshot(ctx context.Context) (*nabdbrowse.Snapshot, error)
	SnapshotWithOptions(ctx context.Context, opts nabdbrowse.SnapshotOptions) (*nabdbrowse.Snapshot, error)
	Extract(ctx context.Context) (*nabdbrowse.ExtractResult, error)
	ExtractWithOptions(ctx context.Context, opts nabdbrowse.ExtractOptions) (*nabdbrowse.ExtractResult, error)
	Click(ctx context.Context, ref nabdbrowse.Ref, opts ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error)
	Fill(ctx context.Context, ref nabdbrowse.Ref, value string, opts ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error)
	FillForm(ctx context.Context, snap *nabdbrowse.Snapshot, fields []nabdbrowse.FillFormField, opts ...nabdbrowse.CallOption) (*nabdbrowse.FillFormResult, error)
	Select(ctx context.Context, ref nabdbrowse.Ref, option string, opts ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error)
	PressKey(ctx context.Context, ref nabdbrowse.Ref, key string, opts ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error)
	Scroll(ctx context.Context, ref nabdbrowse.Ref, direction string, opts ...nabdbrowse.CallOption) (*nabdbrowse.ActionResult, error)
	Screenshot(ctx context.Context, opts ...nabdbrowse.CallOption) (*nabdbrowse.ScreenshotResult, error)
}

// Approver is the host-only human decision interface. *nabdbrowse.HumanControl
// satisfies it. It is never registered as a model tool.
type Approver interface {
	Approve(id string) error
	Reject(id string) error
	Inspect(id string) (nabdbrowse.ApprovalSummary, bool)
	ResolveUnknownOutcome(res nabdbrowse.UnknownResolution) error
}

// Opener creates a guarded session plus its out-of-band control handle.
type Opener func(ctx context.Context, opts nabdbrowse.Options) (Backend, Approver, error)

// ApprovalRequest is one pending out-of-band approval the host must present to
// a human. Summary is a single flattened line (action + real origin + context).
type ApprovalRequest struct {
	SessionID string
	Action    string
	Origin    string
	Role      string
	Name      string
	Reasons   []string
	ExpiresAt time.Time

	approvalID string
	summary    string
	decision   chan bool
	once       sync.Once
}

// Summary returns the one-line human-readable description of the pending
// action. It contains no field values.
func (r *ApprovalRequest) Summary() string {
	if r == nil {
		return ""
	}
	if r.summary != "" {
		return r.summary
	}
	return flattenLine(fmt.Sprintf("browse %s | origin=%s", r.Action, r.Origin), maxSummaryLine)
}

// Decide delivers the human decision. Only the first call has an effect, so a
// duplicated keypress cannot both approve and reject.
func (r *ApprovalRequest) Decide(approved bool) {
	if r == nil {
		return
	}
	r.once.Do(func() {
		select {
		case r.decision <- approved:
		default:
		}
	})
}

// SessionInfo describes an open session for the host UI.
type SessionInfo struct {
	SessionID string `json:"session_id"`
	TargetID  string `json:"target_id,omitempty"`
	Mode      string `json:"mode"`
	Locked    bool   `json:"unknown_outcome_locked,omitempty"`
}

// StartRequest selects safety mode and profile for a new session.
type StartRequest struct {
	Mode        string
	Profile     string
	UserDataDir string
}

// Action carries one ref-based browser action.
type Action struct {
	SessionID  string
	SnapshotID string
	// Ref is the explicit numeric reference from the latest snapshot. Zero
	// means the whole page when the action supports it (scroll).
	Ref       int
	Value     string
	SecretRef string
	Option    string
	Key       string
	Direction string
	Intent    string
	Fields    []Field
}

// Field is one fill_form entry.
type Field struct {
	Ref       int
	Value     string
	SecretRef string
}

// ShotInfo describes a screenshot saved outside the model's text stream.
type ShotInfo struct {
	Path     string `json:"path"`
	MimeType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
}

// Manager owns browser sessions and the host-side approval gate.
type Manager struct {
	cfg  Config
	open Opener

	requests chan *ApprovalRequest
	done     chan struct{}

	mu        sync.Mutex
	sessions  map[string]*session
	closed    bool
	auditDir  string
	auditCkpt string
	auditKeys string
	closeOnce sync.Once
	closeErr  error
}

type session struct {
	session Backend
	control Approver

	mu            sync.Mutex
	snapshot      *nabdbrowse.Snapshot
	unknownLocked bool
}

func (s *session) currentSnapshot() *nabdbrowse.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

func (s *session) setSnapshot(snap *nabdbrowse.Snapshot) {
	s.mu.Lock()
	s.snapshot = snap
	s.mu.Unlock()
}

func (s *session) locked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unknownLocked
}

func (s *session) lockUnknown() {
	s.mu.Lock()
	s.unknownLocked = true
	s.mu.Unlock()
}

func (s *session) unlockUnknown() {
	s.mu.Lock()
	s.unknownLocked = false
	s.mu.Unlock()
}

// NewManager validates configuration and returns a manager. No browser process
// or audit file is created until a session is started.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.Opener == nil && strings.TrimSpace(cfg.Workspace) == "" {
		return nil, errors.New("browser: workspace is required")
	}
	if cfg.Mode == "" {
		cfg.Mode = DefaultMode
	}
	if !validMode(cfg.Mode) {
		return nil, fmt.Errorf("browser: invalid mode %q", cfg.Mode)
	}
	if cfg.Profile == "" {
		cfg.Profile = DefaultProfile
	}
	if !validProfile(cfg.Profile) {
		return nil, fmt.Errorf("browser: invalid profile %q", cfg.Profile)
	}
	m := &Manager{
		cfg:      cfg,
		open:     cfg.Opener,
		requests: make(chan *ApprovalRequest, 1),
		done:     make(chan struct{}),
		sessions: make(map[string]*session),
	}
	if m.open == nil {
		m.open = defaultOpener
	}
	return m, nil
}

func defaultOpener(ctx context.Context, opts nabdbrowse.Options) (Backend, Approver, error) {
	sess, ctrl, err := nabdbrowse.OpenWithControl(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	if ctrl == nil {
		_ = sess.Close()
		return nil, nil, errors.New("browser: library returned no human control handle")
	}
	return sess, ctrl, nil
}

// WaitApproval blocks until a human decision is required, the manager closes,
// or ctx is cancelled.
func (m *Manager) WaitApproval(ctx context.Context) (*ApprovalRequest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case req := <-m.requests:
		return req, nil
	case <-m.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Sessions lists open sessions for the host UI.
func (m *Manager) Sessions() []SessionInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for id, h := range m.sessions {
		info := SessionInfo{SessionID: id, Mode: string(h.session.Mode()), TargetID: h.session.TargetID()}
		info.Locked = h.locked()
		out = append(out, info)
	}
	return out
}

// ResolveStartRequest normalizes and validates a StartRequest against the
// manager's profile containment policy without creating directories on disk.
// When profile is "persistent" and req.UserDataDir is supplied by the model, it
// must be a clean relative profile name confined inside <Workspace>/.nabd/browse-profiles.
func (m *Manager) ResolveStartRequest(req StartRequest) (StartRequest, string, error) {
	if m == nil {
		return StartRequest{}, "", errors.New("browser: manager is nil")
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = m.cfg.Mode
	}
	if mode == "" {
		mode = DefaultMode
	}
	if !validMode(mode) {
		return StartRequest{}, "", fmt.Errorf("browser: invalid mode %q (use interactive-approval, read-only or custom)", req.Mode)
	}
	profile := strings.TrimSpace(req.Profile)
	if profile == "" {
		profile = m.cfg.Profile
	}
	if profile == "" {
		profile = DefaultProfile
	}
	if !validProfile(profile) {
		return StartRequest{}, "", fmt.Errorf("browser: invalid profile %q (use ephemeral or persistent)", req.Profile)
	}

	rawUserDir := strings.TrimSpace(req.UserDataDir)
	hostDefaultDir := strings.TrimSpace(m.cfg.UserDataDir)
	if profile != string(nabdbrowse.ProfilePersistent) {
		if rawUserDir != "" || hostDefaultDir != "" {
			return StartRequest{}, "", errors.New("browser: user_data_dir requires profile \"persistent\"")
		}
		return StartRequest{Mode: mode, Profile: profile}, "", nil
	}

	if rawUserDir != "" {
		relProfile, hostPath, err := resolveConfinedProfileDir(m.cfg.Workspace, rawUserDir)
		if err != nil {
			return StartRequest{}, "", err
		}
		return StartRequest{Mode: mode, Profile: profile, UserDataDir: relProfile}, hostPath, nil
	}

	if hostDefaultDir != "" {
		cleanHost, err := validateHostProfileDir(hostDefaultDir)
		if err != nil {
			return StartRequest{}, "", err
		}
		return StartRequest{Mode: mode, Profile: profile}, cleanHost, nil
	}

	return StartRequest{}, "", errors.New("browser: persistent profile requires a relative profile name in user_data_dir")
}

func resolveConfinedProfileDir(workspace, rawRel string) (string, string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", "", errors.New("browser: persistent user_data_dir requires a configured workspace")
	}
	for _, r := range rawRel {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return "", "", errors.New("browser: user_data_dir contains invalid control characters")
		}
	}
	if filepath.IsAbs(rawRel) || filepath.VolumeName(rawRel) != "" ||
		strings.HasPrefix(rawRel, "/") || strings.HasPrefix(rawRel, `\`) ||
		strings.ContainsRune(rawRel, 0) {
		return "", "", errors.New("browser: user_data_dir must be a relative profile name under .nabd/browse-profiles (absolute paths are not allowed)")
	}
	slash := filepath.ToSlash(rawRel)
	parts := strings.Split(slash, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", errors.New("browser: user_data_dir contains invalid path segment")
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", "", errors.New("browser: user_data_dir segments must not end with '.' or space")
		}
		lower := strings.ToLower(seg)
		switch lower {
		case ".git", ".nabd", auditDirName, profileDirName, shotDirName:
			return "", "", fmt.Errorf("browser: user_data_dir cannot contain reserved segment %q", seg)
		}
		cleanParts = append(cleanParts, seg)
	}
	if len(cleanParts) == 0 || len(cleanParts) > 4 {
		return "", "", errors.New("browser: user_data_dir depth must be between 1 and 4 segments")
	}
	relJoined := strings.Join(cleanParts, "/")
	relFromWS := filepath.Join(".nabd", profileDirName, filepath.FromSlash(relJoined))
	if err := ensureNoSymlinksUnderBase(workspace, relFromWS); err != nil {
		return "", "", err
	}
	hostPath := filepath.Join(filepath.Clean(workspace), relFromWS)
	return relJoined, hostPath, nil
}

func validateHostProfileDir(dir string) (string, error) {
	for _, r := range dir {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return "", errors.New("browser: configured UserDataDir contains invalid control characters")
		}
	}
	abs, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return "", fmt.Errorf("browser: resolve configured UserDataDir: %w", err)
	}
	for _, seg := range strings.Split(filepath.ToSlash(abs), "/") {
		if strings.EqualFold(seg, ".git") {
			return "", errors.New("browser: configured UserDataDir cannot reside inside .git")
		}
	}
	if err := ensureNoSymlinksAbs(abs); err != nil {
		return "", err
	}
	return abs, nil
}

func ensureNoSymlinksUnderBase(baseDir, rel string) error {
	cleanBase := filepath.Clean(baseDir)
	if info, err := os.Lstat(cleanBase); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("browser: workspace path cannot be a symlink")
	}
	cur := cleanBase
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("browser: inspect profile path %s: %w", seg, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("browser: symlink not allowed in profile path (%s)", seg)
		}
	}
	return nil
}

func ensureNoSymlinksAbs(absPath string) error {
	vol := filepath.VolumeName(absPath)
	rest := strings.TrimPrefix(absPath, vol)
	rest = strings.TrimLeft(rest, `\/`)
	cur := vol + string(filepath.Separator)
	if vol == "" {
		cur = string(filepath.Separator)
	}
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' }) {
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("browser: inspect configured UserDataDir: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("browser: symlink not allowed in configured UserDataDir (%s)", seg)
		}
	}
	return nil
}

// Start opens a new guarded session.
func (m *Manager) Start(ctx context.Context, req StartRequest) (SessionInfo, error) {
	if err := ctx.Err(); err != nil {
		return SessionInfo{}, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return SessionInfo{}, ErrClosed
	}
	if len(m.sessions) >= maxSessions {
		m.mu.Unlock()
		return SessionInfo{}, fmt.Errorf("browser: too many open sessions (limit %d); close one with browser_close", maxSessions)
	}
	m.mu.Unlock()

	resolved, userDataDir, err := m.ResolveStartRequest(req)
	if err != nil {
		return SessionInfo{}, err
	}

	if resolved.Profile == string(nabdbrowse.ProfilePersistent) && resolved.UserDataDir != "" {
		wsRoot, rErr := os.OpenRoot(filepath.Clean(m.cfg.Workspace))
		if rErr != nil {
			return SessionInfo{}, fmt.Errorf("browser: open workspace root for persistent profile: %w", rErr)
		}
		_ = wsRoot.Mkdir(".nabd", 0o700)
		relProfile := filepath.Join(".nabd", profileDirName, filepath.FromSlash(resolved.UserDataDir))
		mkErr := wsRoot.MkdirAll(relProfile, 0o700)
		_ = wsRoot.Close()
		if mkErr != nil {
			return SessionInfo{}, fmt.Errorf("browser: create persistent profile directory: %w", mkErr)
		}
		_ = os.Chmod(userDataDir, 0o700)
	}

	if err := m.prepareAudit(); err != nil {
		return SessionInfo{}, err
	}
	m.mu.Lock()
	opts := nabdbrowse.Options{
		Mode:                nabdbrowse.Mode(resolved.Mode),
		ProfileMode:         nabdbrowse.ProfileMode(resolved.Profile),
		UserDataDir:         userDataDir,
		AuditDir:            m.auditDir,
		AuditCheckpointPath: m.auditCkpt,
		AuditKeysPath:       m.auditKeys,
	}
	m.mu.Unlock()
	applyDevBypass(&opts)

	sess, ctrl, err := m.open(ctx, opts)
	if err != nil {
		return SessionInfo{}, err
	}
	h := &session{session: sess, control: ctrl}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = sess.Close()
		return SessionInfo{}, ErrClosed
	}
	m.sessions[sess.ID()] = h
	m.mu.Unlock()

	return SessionInfo{SessionID: sess.ID(), TargetID: sess.TargetID(), Mode: string(sess.Mode())}, nil
}

// prepareAudit creates the dedicated 0700 audit directory and pins the
// checkpoint/keys paths outside it, as the library requires.
func (m *Manager) prepareAudit() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auditDir != "" {
		return nil
	}
	dir := strings.TrimSpace(m.cfg.AuditDir)
	if dir == "" {
		if strings.TrimSpace(m.cfg.Workspace) == "" {
			return nil
		}
		dir = filepath.Join(m.cfg.Workspace, ".nabd", auditDirName)
	}
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("browser: create audit directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("browser: set audit directory permissions: %w", err)
	}
	ckpt := strings.TrimSpace(m.cfg.AuditCheckpointPath)
	if ckpt == "" {
		ckpt = filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".checkpoint")
	}
	keys := strings.TrimSpace(m.cfg.AuditKeysPath)
	if keys == "" {
		keys = filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".keys")
	}
	m.auditDir, m.auditCkpt, m.auditKeys = dir, filepath.Clean(ckpt), filepath.Clean(keys)
	return nil
}

// CloseSession closes and removes one session.
func (m *Manager) CloseSession(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("session_id is required")
	}
	m.mu.Lock()
	h, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownSession, id)
	}
	return h.session.Close()
}

// Close closes every open session. It is idempotent and unblocks pending
// approval waits without granting them.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		close(m.done)
		handles := make([]*session, 0, len(m.sessions))
		for id, h := range m.sessions {
			handles = append(handles, h)
			delete(m.sessions, id)
		}
		m.mu.Unlock()

		errs := make([]error, 0, len(handles))
		for _, h := range handles {
			if err := h.session.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		m.closeErr = errors.Join(errs...)
	})
	return m.closeErr
}

// Goto navigates a session. Navigation invalidates refs, so the cached
// snapshot is dropped.
func (m *Manager) Goto(ctx context.Context, sessionID, rawURL, intent string) (*nabdbrowse.GotoResult, error) {
	h, err := m.mutableSession(sessionID)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.GotoResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Goto(ctx, rawURL, callOpts(id, intent)...)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	h.setSnapshot(nil)
	return res, nil
}

// Snapshot captures a fresh accessibility snapshot and remembers it, because
// refs can only be constructed from the snapshot that produced them.
func (m *Manager) Snapshot(ctx context.Context, sessionID string) (*nabdbrowse.Snapshot, error) {
	return m.SnapshotWithOptions(ctx, sessionID, nabdbrowse.SnapshotOptions{})
}

// SnapshotWithOptions captures a snapshot with library options (for example
// InteractiveOnly) and remembers it for ref binding.
func (m *Manager) SnapshotWithOptions(ctx context.Context, sessionID string, opts nabdbrowse.SnapshotOptions) (*nabdbrowse.Snapshot, error) {
	h, err := m.lookup(sessionID)
	if err != nil {
		return nil, err
	}
	snap, err := h.session.SnapshotWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	h.setSnapshot(snap)
	return snap, nil
}

// Extract returns sanitized readable items in plain text; it never evaluates
// JavaScript.
func (m *Manager) Extract(ctx context.Context, sessionID string) (*nabdbrowse.ExtractResult, error) {
	return m.ExtractWithOptions(ctx, sessionID, nabdbrowse.ExtractOptions{Format: nabdbrowse.ExtractFormatText})
}

// ExtractWithOptions returns sanitized readable items in the requested format.
// The format is validated here, before the request reaches the browser.
func (m *Manager) ExtractWithOptions(ctx context.Context, sessionID string, opts nabdbrowse.ExtractOptions) (*nabdbrowse.ExtractResult, error) {
	format, err := NormalizeExtractFormat(string(opts.Format))
	if err != nil {
		return nil, err
	}
	h, err := m.lookup(sessionID)
	if err != nil {
		return nil, err
	}
	opts.Format = format
	return h.session.ExtractWithOptions(ctx, opts)
}

// NormalizeExtractFormat validates a model-facing format name. "text" is the
// default; "markdown" is the only other supported format and everything else
// is refused explicitly rather than guessed at.
func NormalizeExtractFormat(name string) (nabdbrowse.ExtractFormat, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", string(nabdbrowse.ExtractFormatText):
		return nabdbrowse.ExtractFormatText, nil
	case string(nabdbrowse.ExtractFormatMarkdown):
		return nabdbrowse.ExtractFormatMarkdown, nil
	default:
		return "", fmt.Errorf("browser: unsupported extract format %q (use \"text\" or \"markdown\")", name)
	}
}

// Click clicks the ref from the latest snapshot.
func (m *Manager) Click(ctx context.Context, a Action) (*nabdbrowse.ActionResult, error) {
	h, ref, err := m.mutableRef(a)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.ActionResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Click(ctx, ref, callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// Fill fills one input. Sensitive values must arrive through SecretRef.
func (m *Manager) Fill(ctx context.Context, a Action) (*nabdbrowse.ActionResult, error) {
	h, ref, err := m.mutableRef(a)
	if err != nil {
		return nil, err
	}
	value, err := resolveValue(a.Value, a.SecretRef)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.ActionResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Fill(ctx, ref, value, callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// FillForm fills several fields of one snapshot atomically.
func (m *Manager) FillForm(ctx context.Context, a Action) (*nabdbrowse.FillFormResult, error) {
	h, err := m.mutableSession(a.SessionID)
	if err != nil {
		return nil, err
	}
	snap, err := m.requireSnapshot(h, a.SnapshotID)
	if err != nil {
		return nil, err
	}
	if len(a.Fields) == 0 {
		return nil, errors.New("fields must contain at least one entry")
	}
	fields := make([]nabdbrowse.FillFormField, 0, len(a.Fields))
	for i, f := range a.Fields {
		if f.Ref <= 0 {
			return nil, staleRefError(fmt.Sprintf("fields[%d].ref must come from the latest snapshot", i))
		}
		value, err := resolveValue(f.Value, f.SecretRef)
		if err != nil {
			return nil, fmt.Errorf("fields[%d]: %w", i, err)
		}
		fields = append(fields, nabdbrowse.FillFormField{Ref: snap.Ref(f.Ref), Value: value})
	}
	var res *nabdbrowse.FillFormResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.FillForm(ctx, snap, fields, callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// Select chooses an option on a select/combobox ref.
func (m *Manager) Select(ctx context.Context, a Action) (*nabdbrowse.ActionResult, error) {
	if strings.TrimSpace(a.Option) == "" {
		return nil, errors.New("option is required")
	}
	h, ref, err := m.mutableRef(a)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.ActionResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Select(ctx, ref, a.Option, callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// Press dispatches a key to a ref.
func (m *Manager) Press(ctx context.Context, a Action) (*nabdbrowse.ActionResult, error) {
	if strings.TrimSpace(a.Key) == "" {
		return nil, errors.New("key is required")
	}
	h, ref, err := m.mutableRef(a)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.ActionResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.PressKey(ctx, ref, a.Key, callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// Scroll scrolls a ref, or the whole page when Ref is zero.
func (m *Manager) Scroll(ctx context.Context, a Action) (*nabdbrowse.ActionResult, error) {
	switch strings.ToLower(strings.TrimSpace(a.Direction)) {
	case "up", "down", "left", "right":
	default:
		return nil, errors.New("direction must be one of up, down, left or right")
	}
	h, err := m.mutableSession(a.SessionID)
	if err != nil {
		return nil, err
	}
	snap, err := m.requireSnapshot(h, a.SnapshotID)
	if err != nil {
		return nil, err
	}
	ref := snap.Page()
	if a.Ref > 0 {
		ref = snap.Ref(a.Ref)
	}
	var res *nabdbrowse.ActionResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Scroll(ctx, ref, strings.ToLower(a.Direction), callOpts(id, a.Intent)...)
		return callErr
	})
	return res, err
}

// Screenshot saves a PNG outside the conversation and returns only metadata.
func (m *Manager) Screenshot(ctx context.Context, sessionID, intent string) (*ShotInfo, error) {
	h, err := m.lookup(sessionID)
	if err != nil {
		return nil, err
	}
	var res *nabdbrowse.ScreenshotResult
	err = m.withApproval(ctx, h, func(id string) error {
		var callErr error
		res, callErr = h.session.Screenshot(ctx, callOpts(id, intent)...)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	if res == nil || len(res.PNG) == 0 {
		return nil, errors.New("browser returned an empty screenshot")
	}
	dir := m.shotDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("browser: create screenshot directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("browser: set screenshot directory permissions: %w", err)
	}
	name := fmt.Sprintf("%s-%d-%s.png", safeSegment(h.session.ID()), m.now().UnixNano(), randomHex(4))
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, res.PNG, 0o600); err != nil {
		return nil, fmt.Errorf("browser: write screenshot: %w", err)
	}
	sum := sha256.Sum256(res.PNG)
	display := full
	if ws := strings.TrimSpace(m.cfg.Workspace); ws != "" {
		if rel, relErr := filepath.Rel(ws, full); relErr == nil {
			display = rel
		}
	}
	return &ShotInfo{
		Path:     filepath.ToSlash(display),
		MimeType: res.MimeType,
		Bytes:    len(res.PNG),
		SHA256:   hex.EncodeToString(sum[:]),
	}, nil
}

// ResolveUnknownOutcome lifts the mutation lock after an explicit human
// decision in the host UI. It is intentionally not registered as a model tool.
func (m *Manager) ResolveUnknownOutcome(sessionID string, res nabdbrowse.UnknownResolution) error {
	h, err := m.lookup(sessionID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(res.ResolvedBy) == "" {
		return errors.New("browser: resolved_by is required for a human resolution")
	}
	if err := h.control.ResolveUnknownOutcome(res); err != nil {
		return err
	}
	h.unlockUnknown()
	return nil
}

// ResolveUnknownOutcomeFromUI is the TUI path for lifting an UNKNOWN_OUTCOME
// lock. The operator identity is stamped here, never taken from the model.
func (m *Manager) ResolveUnknownOutcomeFromUI(sessionID, note string) error {
	note = strings.TrimSpace(note)
	if note == "" {
		note = "human verified the page state in the TUI"
	}
	return m.ResolveUnknownOutcome(sessionID, nabdbrowse.UnknownResolution{
		ResolvedBy: "human-tui",
		Note:       note,
	})
}

// withApproval runs act once; on APPROVAL_REQUIRED it blocks for an explicit
// human decision, then approves the single-use id and retries exactly once.
func (m *Manager) withApproval(ctx context.Context, h *session, act func(approvalID string) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := act("")
	if err == nil {
		return nil
	}
	pub := asPublicError(err)
	if pub == nil {
		return err
	}
	switch pub.Code {
	case nabdbrowse.ErrCodeUnknownOutcome:
		h.lockUnknown()
		return pub
	case nabdbrowse.ErrCodeApprovalRequired:
	default:
		return err
	}

	id, _ := pub.Details["approval_id"].(string)
	if strings.TrimSpace(id) == "" {
		return errors.New("APPROVAL_REQUIRED without an approval id; refusing to continue")
	}
	req := newApprovalRequest(id, h.session.ID(), pub)

	select {
	case m.requests <- req:
	case <-ctx.Done():
		m.rejectPending(h, id)
		return ctx.Err()
	case <-m.done:
		m.rejectPending(h, id)
		return ErrClosed
	}

	var approved bool
	select {
	case approved = <-req.decision:
	case <-ctx.Done():
		m.rejectPending(h, id)
		return ctx.Err()
	case <-m.done:
		m.rejectPending(h, id)
		return ErrClosed
	}
	if !approved {
		if rerr := h.control.Reject(id); rerr != nil {
			return fmt.Errorf("%w (the rejection could not be recorded: %v)", ErrHumanRejected, rerr)
		}
		return ErrHumanRejected
	}
	if err := h.control.Approve(id); err != nil {
		return fmt.Errorf("browser: human approval could not be applied: %w", err)
	}
	if err := act(id); err != nil {
		if pub := asPublicError(err); pub != nil && pub.Code == nabdbrowse.ErrCodeUnknownOutcome {
			h.lockUnknown()
		}
		return err
	}
	return nil
}

func (m *Manager) rejectPending(h *session, id string) {
	// A rejected or abandoned pending approval must not stay grantable.
	if h == nil || h.control == nil {
		return
	}
	_ = h.control.Reject(id)
}

func newApprovalRequest(id, sessionID string, pub *nabdbrowse.Error) *ApprovalRequest {
	req := &ApprovalRequest{approvalID: id, SessionID: sessionID, decision: make(chan bool, 1)}
	if pub != nil {
		if s, ok := pub.Details["summary"].(nabdbrowse.ApprovalSummary); ok {
			req.Action = s.Action
			req.Origin = s.Origin
			req.Role = s.Role
			req.Name = s.Name
			req.Reasons = append([]string(nil), s.Reasons...)
			req.ExpiresAt = s.ExpiresAt
		}
	}
	req.summary = buildSummaryLine(req)
	return req
}

func buildSummaryLine(r *ApprovalRequest) string {
	action := r.Action
	if action == "" {
		action = "mutating action"
	}
	origin := r.Origin
	if origin == "" {
		origin = "(origin withheld)"
	}
	parts := []string{"browse " + action, "origin=" + origin, "session=" + r.SessionID}
	if r.Role != "" {
		parts = append(parts, "role="+r.Role)
	}
	if r.Name != "" {
		parts = append(parts, "name="+r.Name)
	}
	if len(r.Reasons) > 0 {
		parts = append(parts, "reasons="+strings.Join(r.Reasons, ","))
	}
	if !r.ExpiresAt.IsZero() {
		parts = append(parts, "expires="+r.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return flattenLine(strings.Join(parts, " | "), maxSummaryLine)
}

// flattenLine turns untrusted multi-line text into one display line while
// keeping valid UTF-8 (Arabic text is preserved, control/bidi characters are
// not allowed to reorder or repaint the approval card).
func flattenLine(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' || r == '\u00a0' {
			space = true
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			r == '\u061c' || r == '\u200e' || r == '\u200f' ||
			(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u206f') ||
			r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\ufeff' {
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) <= max {
		return out
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return strings.TrimSpace(out[:cut]) + "…"
}

func (m *Manager) lookup(id string) (*session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("session_id is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	h, ok := m.sessions[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSession, id)
	}
	return h, nil
}

// mutableSession returns a session that is not locked by UNKNOWN_OUTCOME.
func (m *Manager) mutableSession(id string) (*session, error) {
	h, err := m.lookup(id)
	if err != nil {
		return nil, err
	}
	if h.locked() {
		return nil, ErrUnknownOutcomeLocked
	}
	return h, nil
}

// mutableRef validates the snapshot binding before any action is attempted, so
// a guessable ref cannot be reused after a newer snapshot exists.
func (m *Manager) mutableRef(a Action) (*session, nabdbrowse.Ref, error) {
	h, err := m.mutableSession(a.SessionID)
	if err != nil {
		return nil, nabdbrowse.Ref{}, err
	}
	snap, err := m.requireSnapshot(h, a.SnapshotID)
	if err != nil {
		return nil, nabdbrowse.Ref{}, err
	}
	if a.Ref <= 0 {
		return nil, nabdbrowse.Ref{}, staleRefError("ref must be a positive number from the latest snapshot")
	}
	return h, snap.Ref(a.Ref), nil
}

func (m *Manager) requireSnapshot(h *session, snapshotID string) (*nabdbrowse.Snapshot, error) {
	snap := h.currentSnapshot()
	if snap == nil {
		return nil, staleRefError("no snapshot is cached for this session; call browser_snapshot first")
	}
	if strings.TrimSpace(snapshotID) == "" {
		return nil, staleRefError("snapshot_id is required; call browser_snapshot and use its snapshot_id")
	}
	if snapshotID != snap.SnapshotID {
		return nil, staleRefError("snapshot_id is not the latest snapshot; call browser_snapshot again")
	}
	return snap, nil
}

func staleRefError(msg string) *nabdbrowse.Error {
	return &nabdbrowse.Error{
		Code:      nabdbrowse.ErrCodeStaleRef,
		Reason:    "STALE_REF",
		Message:   msg,
		Retryable: true,
		NextStep:  "call browser_snapshot and use the fresh snapshot_id and ref",
	}
}

func asPublicError(err error) *nabdbrowse.Error {
	var pub *nabdbrowse.Error
	if errors.As(err, &pub) {
		return pub
	}
	return nil
}

func callOpts(approvalID, intent string) []nabdbrowse.CallOption {
	var opts []nabdbrowse.CallOption
	if strings.TrimSpace(approvalID) != "" {
		opts = append(opts, nabdbrowse.WithApprovalID(approvalID))
	}
	if strings.TrimSpace(intent) != "" {
		opts = append(opts, nabdbrowse.WithIntent(intent))
	}
	return opts
}

// resolveValue enforces the secret_ref contract: values for sensitive fields
// never appear in tool arguments or logs.
func resolveValue(value, secretRef string) (string, error) {
	ref := strings.TrimSpace(secretRef)
	direct := strings.TrimSpace(value)
	if ref != "" && direct != "" {
		return "", errors.New("provide either value or secret_ref for a field, never both")
	}
	if ref == "" {
		if direct == "" {
			return "", errors.New("value or secret_ref is required for this field")
		}
		return direct, nil
	}
	envName := "NBROWSE_SECRET_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(ref))
	secret, ok := os.LookupEnv(envName)
	if !ok || secret == "" {
		return "", fmt.Errorf("secret_ref %q is not configured (set %s in the host environment)", ref, envName)
	}
	return secret, nil
}

func validMode(mode string) bool {
	switch mode {
	case "interactive-approval", "read-only", "custom":
		return true
	default:
		return false
	}
}

func validProfile(profile string) bool {
	return profile == "ephemeral" || profile == "persistent"
}

func (m *Manager) shotDir() string {
	if strings.TrimSpace(m.cfg.ShotDir) != "" {
		return m.cfg.ShotDir
	}
	return filepath.Join(m.cfg.Workspace, ".nabd", shotDirName)
}

func (m *Manager) now() time.Time {
	if m.cfg.Now != nil {
		return m.cfg.Now()
	}
	return time.Now()
}

func safeSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "session"
	}
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
