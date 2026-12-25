//go:build !windows

package main

import "os"

func renameSecureTempFile(tmpPath, targetPath string) error {
	return os.Rename(tmpPath, targetPath)
}
