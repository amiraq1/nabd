package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/amiraq1/nabd/internal/safefs"
)

const staleSecureTempAge = 24 * time.Hour

var secureTempBasenames = [...]string{"config.json", "api_key", "gemini_api_key"}

func isSecureTempName(name string) bool {
	for _, base := range secureTempBasenames {
		suffix, ok := strings.CutPrefix(name, base+".tmp-")
		if !ok || suffix == "" {
			continue
		}
		n, err := strconv.ParseUint(suffix, 10, 32)
		return err == nil && strconv.FormatUint(n, 10) == suffix
	}
	return false
}

func cleanupStaleSecureTempFiles(configDir string, now time.Time, remove func(string) error) error {
	if strings.TrimSpace(configDir) == "" {
		return errors.New("configuration directory must not be empty")
	}
	if remove == nil {
		remove = os.Remove
	}

	dirInfo, err := os.Lstat(configDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect Nabd configuration directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return errors.New("refusing to scan a non-directory or symlinked Nabd configuration directory")
	}

	dir, err := os.Open(configDir)
	if err != nil {
		return fmt.Errorf("open Nabd configuration directory: %w", err)
	}
	defer dir.Close()
	openedDirInfo, err := dir.Stat()
	if err != nil {
		return fmt.Errorf("verify Nabd configuration directory: %w", err)
	}
	if !openedDirInfo.IsDir() || !os.SameFile(dirInfo, openedDirInfo) {
		return errors.New("Nabd configuration directory changed during cleanup")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("list Nabd configuration directory: %w", err)
	}

	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !isSecureTempName(name) {
			continue
		}
		path := filepath.Join(configDir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect stale Nabd temporary file %q: %w", name, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleSecureTempAge {
			continue
		}

		f, openedInfo, err := safefs.OpenFileNoFollow(path, safefs.OpenPolicy{StrictPrivateMode: true})
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, safefs.ErrSymlink) || errors.Is(err, safefs.ErrNotRegularFile) || errors.Is(err, safefs.ErrNotDirectory) {
				continue
			}
			errs = append(errs, fmt.Errorf("open stale Nabd temporary file %q: %w", name, err))
			continue
		}
		if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || now.Sub(openedInfo.ModTime()) < staleSecureTempAge {
			_ = f.Close()
			continue
		}

		unlock, locked, lockErr := tryLockSecureTempFile(f)
		if lockErr != nil {
			_ = f.Close()
			errs = append(errs, fmt.Errorf("lock stale Nabd temporary file %q: %w", name, lockErr))
			continue
		}
		if !locked {
			_ = f.Close()
			continue
		}

		currentInfo, statErr := os.Lstat(path)
		if statErr == nil && currentInfo.Mode()&os.ModeSymlink == 0 && currentInfo.Mode().IsRegular() && os.SameFile(openedInfo, currentInfo) {
			if removeErr := remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("remove stale Nabd temporary file %q: %w", name, removeErr))
			}
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("recheck stale Nabd temporary file %q: %w", name, statErr))
		}
		if unlockErr := unlock(); unlockErr != nil {
			errs = append(errs, fmt.Errorf("unlock stale Nabd temporary file %q: %w", name, unlockErr))
		}
		if closeErr := f.Close(); closeErr != nil {
			errs = append(errs, fmt.Errorf("close stale Nabd temporary file %q: %w", name, closeErr))
		}
	}
	return errors.Join(errs...)
}
