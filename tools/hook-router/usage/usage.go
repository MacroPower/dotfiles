package usage

import (
	"fmt"
	"syscall"
	"time"
)

// Usage is what one process, or a group of processes, used.
type Usage struct {
	// User is the CPU time in user mode.
	User time.Duration

	// System is the CPU time in the kernel.
	System time.Duration

	// PeakRSSBytes is the peak resident memory in bytes, on Linux and
	// on macOS.
	PeakRSSBytes int64
}

// Self returns the usage of this process, without its children.
func Self() (Usage, error) {
	u, err := read(syscall.RUSAGE_SELF)
	if err != nil {
		return Usage{}, err
	}

	u.PeakRSSBytes, err = selfPeakRSS(u.PeakRSSBytes)
	if err != nil {
		return Usage{}, err
	}

	return u, nil
}

// Children returns the usage of the child processes that ended and that
// this process waited for. It is zero when no such child exists. It
// includes the descendants that those children waited for.
func Children() (Usage, error) {
	return read(syscall.RUSAGE_CHILDREN)
}

// read returns the usage that getrusage reports for who.
func read(who int) (Usage, error) {
	var ru syscall.Rusage

	err := syscall.Getrusage(who, &ru)
	if err != nil {
		return Usage{}, fmt.Errorf("reading resource usage: %w", err)
	}

	return Usage{
		User:         time.Duration(ru.Utime.Nano()),
		System:       time.Duration(ru.Stime.Nano()),
		PeakRSSBytes: ru.Maxrss * maxRSSUnit,
	}, nil
}
