package disk

import "syscall"

// blockSize returns the size of the blocks that a file system counts.
func blockSize(stat *syscall.Statfs_t) uint64 {
	return uint64(stat.Bsize)
}
