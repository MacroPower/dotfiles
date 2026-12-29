package review

import (
	"fmt"
	"syscall"
)

// freeSpace returns the count of bytes that a user can still write to the
// file system of a path.
func freeSpace(path string) (uint64, error) {
	var stat syscall.Statfs_t

	err := syscall.Statfs(path, &stat)
	if err != nil {
		return 0, fmt.Errorf("reading the free space of %s: %w", path, err)
	}

	// Linux counts the blocks in fragments, not in units of Bsize.
	return stat.Bavail * uint64(stat.Frsize), nil //nolint:gosec // a size is not negative
}
