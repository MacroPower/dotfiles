package usage

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// maxRSSUnit is the number of bytes in one unit of ru_maxrss. Linux
// reports kilobytes of 1024 bytes.
const maxRSSUnit = 1024

// errNoPeak reports that /proc/self/status has no line for the peak
// resident memory.
var errNoPeak = errors.New("no VmHWM line in /proc/self/status")

// selfPeakRSS returns the peak resident memory of this process in bytes.
//
// It does not use the peak that getrusage reports. That value survives
// an exec, and a process that a vfork creates starts with the peak of
// its parent. The peak of hook-router is then the peak of Claude Code.
// The VmHWM line of /proc/self/status starts from zero at each exec.
func selfPeakRSS(int64) (int64, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, fmt.Errorf("reading peak memory: %w", err)
	}

	// The line reads "VmHWM:	    2676 kB", with kB for 1024 bytes.
	for line := range bytes.Lines(status) {
		fields := bytes.Fields(line)
		if len(fields) < 2 || string(fields[0]) != "VmHWM:" {
			continue
		}

		kib, err := strconv.ParseInt(string(fields[1]), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parsing peak memory: %w", err)
		}

		return kib * 1024, nil
	}

	return 0, errNoPeak
}
