//go:build !windows

package safefs

// HardenPrivateFile is a no-op outside Windows: POSIX mode bits (0600) set at
// creation already restrict the file, and OpenFileNoFollow enforces them.
func HardenPrivateFile(string) error { return nil }

// PermissionHint returns remediation text for a rejected private file.
func PermissionHint(path string) string {
	return "restrict the file to its owner and verify it: chmod 600 " + path + " && ls -l " + path
}
