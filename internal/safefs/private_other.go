//go:build !windows

package safefs

// HardenPrivateFile is a no-op outside Windows: POSIX mode bits (0600) set at
// creation already restrict the file, and OpenFileNoFollow enforces them.
func HardenPrivateFile(string) error { return nil }
