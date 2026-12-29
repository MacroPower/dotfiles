package disk

import "syscall"

// blockSize returns the size of the blocks that a file system counts.
// Linux counts them in fragments, not in units of Bsize.
func blockSize(stat *syscall.Statfs_t) uint64 {
	return uint64(stat.Frsize) //nolint:gosec // a size is not negative
}
