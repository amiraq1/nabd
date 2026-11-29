package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readAllEvents(t *testing.T, path string) []Event {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var events []Event
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode event in %s: %v (%q)", path, err, line)
		}
		events = append(events, ev)
	}
	return events
}

func TestRotationDefaultsAndExactThresholdBoundary(t *testing.T) {
	dirRoot := t.TempDir()
	root, err := os.OpenRoot(dirRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	defLog, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if defLog.effectiveMaxBytes() != 2<<20 {
		t.Fatalf("default max bytes = %d, want %d", defLog.effectiveMaxBytes(), 2<<20)
	}
	if defLog.effectiveMaxArchives() != 5 {
		t.Fatalf("default max archives = %d, want 5", defLog.effectiveMaxArchives())
	}

	// Measure exact serialized size of one event and set threshold = 2 * lineLen.
	probeLog, err := openWithLimits(root, 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	probeLog.now = func() time.Time { return fixedTime }
	if err := probeLog.Write(Event{Event: "requested", Tool: "read_file", Detail: "x-01"}); err != nil {
		t.Fatal(err)
	}
	raw1, err := os.ReadFile(filepath.Join(dirRoot, fileName))
	if err != nil {
		t.Fatal(err)
	}
	lineLen := int64(len(raw1))

	// Reopen in fresh temp dir with exact threshold = 2 * lineLen.
	dirBound := t.TempDir()
	rootBound, err := os.OpenRoot(dirBound)
	if err != nil {
		t.Fatal(err)
	}
	defer rootBound.Close()
	log, err := openWithLimits(rootBound, 2*lineLen, 5)
	if err != nil {
		t.Fatal(err)
	}
	log.now = func() time.Time { return fixedTime }

	for i := 1; i <= 2; i++ {
		if err := log.Write(Event{Event: "requested", Tool: "read_file", Detail: fmt.Sprintf("x-%02d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dirBound, stateFileName)); !os.IsNotExist(err) {
		t.Fatalf("unexpected rotation at exact threshold (2*lineLen): state err=%v", err)
	}

	// 3rd event crosses threshold -> rotates BEFORE appending 3rd event.
	if err := log.Write(Event{Event: "requested", Tool: "read_file", Detail: "x-03"}); err != nil {
		t.Fatal(err)
	}
	st, err := log.readStateFile()
	if err != nil {
		t.Fatalf("readStateFile: %v", err)
	}
	if len(st.Archives) != 1 || st.Archives[0].FirstSequence != 1 || st.Archives[0].LastSequence != 2 {
		t.Fatalf("unexpected archives after threshold crossing: %+v", st.Archives)
	}
	if st.Archives[0].Size > 2*lineLen {
		t.Fatalf("archive exceeded threshold: %d > %d", st.Archives[0].Size, 2*lineLen)
	}
	activeEvents := readAllEvents(t, filepath.Join(dirBound, fileName))
	if len(activeEvents) != 1 || activeEvents[0].Sequence != 3 {
		t.Fatalf("unexpected active log events after rotation: %+v", activeEvents)
	}

	// Single oversized event on an empty workspace writes cleanly without infinite rotation loop.
	dirHuge := t.TempDir()
	rootHuge, err := os.OpenRoot(dirHuge)
	if err != nil {
		t.Fatal(err)
	}
	defer rootHuge.Close()
	hugeLog, err := openWithLimits(rootHuge, 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := hugeLog.Write(Event{Event: "requested", Tool: "read_file", Detail: strings.Repeat("a", 180)}); err != nil {
		t.Fatalf("single oversized event failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirHuge, stateFileName)); !os.IsNotExist(err) {
		t.Fatalf("oversized single event on empty log should not rotate: err=%v", err)
	}
	if err := hugeLog.Write(Event{Event: "applied", Tool: "read_file", Detail: "small"}); err != nil {
		t.Fatalf("write after oversized event failed: %v", err)
	}
	hugeState, err := hugeLog.readStateFile()
	if err != nil || len(hugeState.Archives) != 1 {
		t.Fatalf("expected oversized active file to rotate before next write: st=%+v err=%v", hugeState, err)
	}
}

func TestMultiRotationAndRetentionSHAAndHMAC(t *testing.T) {
	for _, mode := range []string{modeSHA256, modeHMACSHA256} {
		t.Run(mode, func(t *testing.T) {
			const secretAnchor = "rotation-hmac-anchor-secret"
			if mode == modeHMACSHA256 {
				t.Setenv(AnchorEnv, secretAnchor)
			} else {
				t.Setenv(AnchorEnv, "")
			}

			dirRoot := t.TempDir()
			root, err := os.OpenRoot(dirRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			log, err := openWithLimits(root, 420, 5)
			if err != nil {
				t.Fatal(err)
			}
			const totalEvents = 25
			for i := 1; i <= totalEvents; i++ {
				if err := log.Write(Event{
					Event:  "requested",
					Tool:   "edit_file",
					Detail: fmt.Sprintf("item-%03d", i),
				}); err != nil {
					t.Fatalf("write %d: %v", i, err)
				}
			}
			if err := log.Verify(); err != nil {
				t.Fatalf("Verify: %v", err)
			}

			st, err := log.readStateFile()
			if err != nil {
				t.Fatalf("readStateFile: %v", err)
			}
			if st.Generation <= 5 || len(st.Archives) != 5 {
				t.Fatalf("expected >5 rotations pruned to 5 archives, got gen=%d archives=%d", st.Generation, len(st.Archives))
			}
			if st.PrunedThroughSeq == 0 {
				t.Fatal("expected non-zero pruned_through_seq after >5 rotations")
			}

			// Verify contiguous chain from pruned_through_seq + 1 through totalEvents.
			var retained []Event
			for _, a := range st.Archives {
				retained = append(retained, readAllEvents(t, filepath.Join(dirRoot, dir, a.Name))...)
			}
			retained = append(retained, readAllEvents(t, filepath.Join(dirRoot, fileName))...)

			if len(retained) == 0 || retained[0].Sequence != st.PrunedThroughSeq+1 {
				t.Fatalf("first retained seq = %+v, want %d", retained[0].Sequence, st.PrunedThroughSeq+1)
			}
			if retained[0].PrevHash != st.PrunedThroughHash {
				t.Fatalf("first retained prev_hash = %q, want %q", retained[0].PrevHash, st.PrunedThroughHash)
			}
			for i := 1; i < len(retained); i++ {
				if retained[i].Sequence != retained[i-1].Sequence+1 {
					t.Fatalf("sequence gap: %d -> %d", retained[i-1].Sequence, retained[i].Sequence)
				}
				if retained[i].PrevHash != retained[i-1].Hash {
					t.Fatalf("hash link broken at seq %d", retained[i].Sequence)
				}
			}
			if retained[len(retained)-1].Sequence != totalEvents {
				t.Fatalf("last seq = %d, want %d", retained[len(retained)-1].Sequence, totalEvents)
			}

			// Ensure no anchor secret or derived key leaked into audit.state.json.
			stateRaw, err := os.ReadFile(filepath.Join(dirRoot, stateFileName))
			if err != nil {
				t.Fatal(err)
			}
			if mode == modeHMACSHA256 {
				ancDigest := sha256.Sum256([]byte(secretAnchor))
				ancHex := hex.EncodeToString(ancDigest[:])
				if strings.Contains(string(stateRaw), secretAnchor) || strings.Contains(string(stateRaw), ancHex) {
					t.Fatalf("audit.state.json leaked anchor or derived key: %s", stateRaw)
				}
				// Wrong or stripped anchor must fail closed on Open without deleting state/archives.
				t.Setenv(AnchorEnv, "wrong-anchor")
				if _, err := openWithLimits(root, 420, 5); err == nil {
					t.Fatal("Open accepted wrong HMAC anchor on rotated log")
				}
				t.Setenv(AnchorEnv, "")
				if _, err := openWithLimits(root, 420, 5); err == nil {
					t.Fatal("Open accepted missing HMAC anchor on rotated log")
				}
				t.Setenv(AnchorEnv, secretAnchor)
			}

			reopened, err := openWithLimits(root, 420, 5)
			if err != nil {
				t.Fatalf("reopen failed: %v", err)
			}
			if reopened.sequence != totalEvents {
				t.Fatalf("reopened sequence = %d, want %d", reopened.sequence, totalEvents)
			}
		})
	}
}

func TestLegacyUnrotatedLogCompatibilityAndRotation(t *testing.T) {
	t.Setenv(AnchorEnv, "")
	dirRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dirRoot, dir), 0o700); err != nil {
		t.Fatal(err)
	}

	legacy := Event{
		Time:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Event:    "requested",
		Tool:     "read_file",
		Sequence: 1,
		PrevHash: strings.Repeat("0", 64),
	}
	unkeyed := &Log{mode: modeSHA256}
	h, err := unkeyed.computeEventHash(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Hash = h
	rawLine, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	rawLine = append(rawLine, '\n')
	if err := os.WriteFile(filepath.Join(dirRoot, fileName), rawLine, 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dirRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Threshold slightly larger than legacy v0 line so first Write rotates it into Archive 1.
	log, err := openWithLimits(root, int64(len(rawLine))+10, 5)
	if err != nil {
		t.Fatalf("Open legacy v0 failed: %v", err)
	}
	if err := log.Write(Event{Event: "applied", Tool: "read_file", Detail: "after-v0"}); err != nil {
		t.Fatalf("Write rotating legacy v0 failed: %v", err)
	}
	if err := log.Verify(); err != nil {
		t.Fatalf("Verify after rotating legacy v0 failed: %v", err)
	}
	st, err := log.readStateFile()
	if err != nil || len(st.Archives) != 1 {
		t.Fatalf("expected 1 archive containing legacy v0, got st=%+v err=%v", st, err)
	}
	archEvents := readAllEvents(t, filepath.Join(dirRoot, dir, st.Archives[0].Name))
	if len(archEvents) != 1 || archEvents[0].Version != 0 {
		t.Fatalf("expected unmodified legacy v0 event in archive, got %+v", archEvents)
	}
	activeEvents := readAllEvents(t, filepath.Join(dirRoot, fileName))
	if len(activeEvents) != 1 || activeEvents[0].Sequence != 2 || activeEvents[0].PrevHash != archEvents[0].Hash {
		t.Fatalf("unexpected v1 continuation after v0 archive: %+v", activeEvents)
	}
}

func TestRotationTamperCollisionAndMissingArtifactDetection(t *testing.T) {
	setupRotated := func(t *testing.T) (string, *os.Root, *Log, statePayload) {
		t.Helper()
		t.Setenv(AnchorEnv, "tamper-test-anchor")
		dirRoot := t.TempDir()
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		log, err := openWithLimits(root, 400, 5)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 8; i++ {
			if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: fmt.Sprintf("rec-%d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		st, err := log.readStateFile()
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Archives) < 2 {
			t.Fatalf("expected >=2 archives, got %d", len(st.Archives))
		}
		return dirRoot, root, log, st.statePayload
	}

	t.Run("tampered_archive_detected_and_preserved", func(t *testing.T) {
		dirRoot, root, log, st := setupRotated(t)
		archPath := filepath.Join(dirRoot, dir, st.Archives[0].Name)
		raw, err := os.ReadFile(archPath)
		if err != nil {
			t.Fatal(err)
		}
		tampered := bytes.Replace(raw, []byte(`"edit_file"`), []byte(`"read_file"`), 1)
		if bytes.Equal(raw, tampered) {
			t.Fatal("test did not alter archive")
		}
		if err := os.WriteFile(archPath, tampered, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := log.Verify(); err == nil {
			t.Fatal("Verify accepted tampered archive")
		}
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted tampered archive")
		}
		if _, statErr := os.Stat(archPath); statErr != nil {
			t.Fatalf("corrupt archive must not be deleted automatically: %v", statErr)
		}
	})

	t.Run("missing_archive_detected", func(t *testing.T) {
		dirRoot, root, log, st := setupRotated(t)
		archPath := filepath.Join(dirRoot, dir, st.Archives[0].Name)
		if err := os.Remove(archPath); err != nil {
			t.Fatal(err)
		}
		if err := log.Verify(); err == nil {
			t.Fatal("Verify accepted missing archive")
		}
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted missing archive")
		}
	})

	t.Run("unexpected_extra_archive_rejected", func(t *testing.T) {
		dirRoot, root, log, _ := setupRotated(t)
		extraPath := filepath.Join(dirRoot, dir, "audit.000099.1-1.log")
		if err := os.WriteFile(extraPath, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := log.Verify(); err == nil {
			t.Fatal("Verify accepted unexpected extra archive")
		}
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted unexpected extra archive")
		}
	})

	t.Run("missing_or_corrupt_state_rejected", func(t *testing.T) {
		dirRoot, root, log, _ := setupRotated(t)
		statePath := filepath.Join(dirRoot, stateFileName)
		orig, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		tampered := bytes.Replace(orig, []byte(`"generation":`), []byte(`"generation":99,"x":`), 1)
		if err := os.WriteFile(statePath, tampered, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := log.Verify(); err == nil {
			t.Fatal("Verify accepted tampered audit.state.json")
		}
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted rotated archives without audit.state.json")
		}
	})

	t.Run("archive_name_collision_fails_closed_without_overwrite", func(t *testing.T) {
		t.Setenv(AnchorEnv, "")
		dirRoot := t.TempDir()
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		log, err := openWithLimits(root, 400, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: "one"}); err != nil {
			t.Fatal(err)
		}
		if err := log.Write(Event{Event: "applied", Tool: "edit_file", Detail: "two"}); err != nil {
			t.Fatal(err)
		}
		// Plant existing file at exact deterministic archive name for gen=1, seq 1-2.
		collisionName := archiveNameFor(1, 1, 2)
		collisionPath := filepath.Join(dirRoot, dir, collisionName)
		const keepContent = "DO-NOT-OVERWRITE\n"
		if err := os.WriteFile(collisionPath, []byte(keepContent), 0o600); err != nil {
			t.Fatal(err)
		}

		// Third write will attempt rotation to collisionName and must fail closed.
		if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: strings.Repeat("z", 120)}); err == nil {
			t.Fatal("rotation succeeded despite archive name collision")
		}
		got, err := os.ReadFile(collisionPath)
		if err != nil || string(got) != keepContent {
			t.Fatalf("existing archive at collision path was overwritten: got=%q err=%v", got, err)
		}
	})

	t.Run("directory_in_place_of_state_or_archive_rejected", func(t *testing.T) {
		dirRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dirRoot, stateFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, err := Open(root); err == nil {
			t.Fatal("Open accepted directory as audit.state.json")
		}
	})
}

func TestRotationCrashRecoveryAndFailureInjection(t *testing.T) {
	t.Run("crash_after_each_rotation_stage_recovers_cleanly", func(t *testing.T) {
		stages := []string{
			"after_t2_intent",
			"after_t3_rename",
			"after_t4_commit",
			"after_t6a_prune_state",
			"after_t6b_remove",
		}
		for _, stage := range stages {
			t.Run(stage, func(t *testing.T) {
				t.Setenv(AnchorEnv, "crash-recovery-anchor")
				dirRoot := t.TempDir()
				root, err := os.OpenRoot(dirRoot)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()

				const maxBytes = 400
				const maxArchives = 2
				log, err := openWithLimits(root, maxBytes, maxArchives)
				if err != nil {
					t.Fatal(err)
				}

				// Prime enough writes so we have 2 archives (for t2..t4 tests) or are about to prune (for t6 tests).
				primeCount := 2
				if strings.HasPrefix(stage, "after_t6") {
					primeCount = 8
				}
				for i := 0; i < primeCount; i++ {
					if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: fmt.Sprintf("prime-%02d", i)}); err != nil {
						t.Fatal(err)
					}
				}
				beforeSeq := log.sequence

				injected := errors.New("simulated crash at " + stage)
				triggered := false
				log.onRotationStage = func(s string) error {
					if s == stage && !triggered {
						triggered = true
						return injected
					}
					return nil
				}

				// Trigger writes until the target stage fires.
				var hitErr error
				var writtenBeforeCrash uint64
				for i := 0; i < 6; i++ {
					err := log.Write(Event{Event: "applied", Tool: "edit_file", Detail: fmt.Sprintf("trigger-%02d-%s", i, strings.Repeat("x", 90))})
					if err != nil {
						hitErr = err
						break
					}
					writtenBeforeCrash++
				}
				if !triggered || !errors.Is(hitErr, injected) {
					t.Fatalf("stage %s was not triggered: triggered=%v err=%v", stage, triggered, hitErr)
				}

				// Fresh read-only Open must succeed without mutating disk or failing on pending state.
				reopened, err := openWithLimits(root, maxBytes, maxArchives)
				if err != nil {
					t.Fatalf("Open after crash at %s failed: %v", stage, err)
				}
				if err := reopened.Verify(); err != nil {
					t.Fatalf("Verify after crash at %s failed: %v", stage, err)
				}

				// Next Write on reopened log must recover pending rotation/prune and append cleanly.
				if err := reopened.Write(Event{Event: "applied", Tool: "edit_file", Detail: "post-crash-recovery"}); err != nil {
					t.Fatalf("post-crash Write at %s failed: %v", stage, err)
				}
				if err := reopened.Verify(); err != nil {
					t.Fatalf("Verify after post-crash Write at %s failed: %v", stage, err)
				}

				// For t2/t3/t4 the triggering event wasn't committed yet; for t6a/t6b it was already committed!
				wantSeq := beforeSeq + writtenBeforeCrash + 1
				if strings.HasPrefix(stage, "after_t6") {
					wantSeq = beforeSeq + writtenBeforeCrash + 2
				}
				if reopened.sequence != wantSeq {
					t.Fatalf("post-crash seq at %s = %d, want %d", stage, reopened.sequence, wantSeq)
				}
			})
		}
	})

	t.Run("retention_remove_failure_preserves_committed_event_and_recovers", func(t *testing.T) {
		t.Setenv(AnchorEnv, "prune-failure-anchor")
		dirRoot := t.TempDir()
		root, err := os.OpenRoot(dirRoot)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		log, err := openWithLimits(root, 400, 2)
		if err != nil {
			t.Fatal(err)
		}

		injected := errors.New("injected: remove archive failed")
		failRemove := true
		log.removeFile = func(name string) error {
			if failRemove {
				return injected
			}
			return root.Remove(name)
		}

		var pruneErr error
		wroteCount := 0
		for i := 0; i < 12; i++ {
			err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: fmt.Sprintf("evt-%02d-%s", i, strings.Repeat("p", 80))})
			wroteCount++
			if err != nil {
				pruneErr = err
				break
			}
		}
		if !errors.Is(pruneErr, injected) {
			t.Fatalf("expected injected remove error, got %v", pruneErr)
		}
		// The triggering event was written in T5 before T6 pruning failed; verify it survived!
		if log.sequence != uint64(wroteCount) {
			t.Fatalf("sequence = %d, want %d (event must not be dropped)", log.sequence, wroteCount)
		}

		// Reopen and verify: pending_prune exists and chain is still 100% valid.
		failRemove = false
		reopened, err := openWithLimits(root, 400, 2)
		if err != nil {
			t.Fatalf("Open while pending_prune failed: %v", err)
		}
		if reopened.sequence != uint64(wroteCount) {
			t.Fatalf("reopened sequence = %d, want %d (committed event lost!)", reopened.sequence, wroteCount)
		}
		if err := reopened.Write(Event{Event: "applied", Tool: "edit_file", Detail: "resume-prune"}); err != nil {
			t.Fatalf("Write after remove recovery failed: %v", err)
		}
		st, err := reopened.readStateFile()
		if err != nil {
			t.Fatal(err)
		}
		if len(st.PendingPrune) != 0 || len(st.Archives) != 2 {
			t.Fatalf("expected pending_prune cleared and 2 archives kept, got archives=%d pendingPrune=%v", len(st.Archives), st.PendingPrune)
		}
		if err := reopened.Verify(); err != nil {
			t.Fatalf("final Verify failed: %v", err)
		}
	})

	t.Run("write_sync_create_rename_and_syncdir_failures", func(t *testing.T) {
		cases := []struct {
			name string
			arm  func(l *Log, fail *bool)
		}{
			{
				name: "writeFile_fails_on_rotation_state",
				arm: func(l *Log, fail *bool) {
					l.writeFile = func(f *os.File, data []byte) (int, error) {
						if *fail && strings.Contains(f.Name(), stateTmpPrefix) {
							return 0, errors.New("injected write error")
						}
						return f.Write(data)
					}
				},
			},
			{
				name: "syncFile_fails_on_active_append",
				arm: func(l *Log, fail *bool) {
					l.syncFile = func(f *os.File) error {
						// Unix handles carry the .nabd-relative name while Windows
						// handles carry an absolute path, so match both forms. On
						// Windows the rotation seal handle shares this name, and a
						// failing fsync there is the same fail-closed guarantee.
						name := filepath.ToSlash(f.Name())
						if *fail && (name == fileName || strings.HasSuffix(name, "/"+fileName)) {
							return errors.New("injected fsync error")
						}
						return f.Sync()
					}
				},
			},
			{
				name: "createFile_fails_on_new_active_after_rotation",
				arm: func(l *Log, fail *bool) {
					l.createFile = func(name string) error {
						if *fail && name == fileName {
							return errors.New("injected create error")
						}
						return nil
					}
				},
			},
			{
				name: "renameFile_fails_on_archive_rename",
				arm: func(l *Log, fail *bool) {
					l.renameFile = func(src, dst string) error {
						if *fail && src == fileName {
							return errors.New("injected rename error")
						}
						return l.root.Rename(src, dst)
					}
				},
			},
			{
				name: "syncDir_fails_during_rotation",
				arm: func(l *Log, fail *bool) {
					l.syncDir = func(d *os.File) error {
						if *fail {
							return errors.New("injected syncDir error")
						}
						return syncDirectory(d)
					}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(AnchorEnv, "fault-injection-anchor")
				dirRoot := t.TempDir()
				root, err := os.OpenRoot(dirRoot)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()

				log, err := openWithLimits(root, 400, 5)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 2; i++ {
					if err := log.Write(Event{Event: "requested", Tool: "edit_file", Detail: fmt.Sprintf("init-%d", i)}); err != nil {
						t.Fatal(err)
					}
				}
				fail := true
				tc.arm(log, &fail)

				var sawErr error
				for i := 0; i < 4; i++ {
					if err := log.Write(Event{Event: "applied", Tool: "edit_file", Detail: fmt.Sprintf("rot-%d-%s", i, strings.Repeat("k", 90))}); err != nil {
						sawErr = err
						break
					}
				}
				if sawErr == nil {
					t.Fatalf("expected injected failure for %s", tc.name)
				}

				fail = false
				reopened, err := openWithLimits(root, 400, 5)
				if err != nil {
					t.Fatalf("Open after %s failure: %v", tc.name, err)
				}
				if err := reopened.Write(Event{Event: "applied", Tool: "edit_file", Detail: "recovered"}); err != nil {
					t.Fatalf("Write recovery after %s failure: %v", tc.name, err)
				}
				if err := reopened.Verify(); err != nil {
					t.Fatalf("Verify recovery after %s failure: %v", tc.name, err)
				}
			})
		}
	})
}
