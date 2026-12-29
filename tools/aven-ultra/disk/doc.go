// Package disk measures the space of a file system.
package disk

import (
	"fmt"
	"syscall"
)

// Usage holds the space of a file system in bytes.
type Usage struct {
	Size uint64

	// Free is the space that a user can still write.
	Free uint64
}

// Measure returns the space of the file system that holds a path.
func Measure(path string) (Usage, error) {
	var stat syscall.Statfs_t

	err := syscall.Statfs(path, &stat)
	if err != nil {
		return Usage{}, fmt.Errorf("reading the free space of %s: %w", path, err)
	}

	unit := blockSize(&stat)

	return Usage{Size: stat.Blocks * unit, Free: stat.Bavail * unit}, nil
}
