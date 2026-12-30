// Package memory measures the memory that the commands of every session of
// a user share.
//
// On a host with systemd, a slice can limit the memory of all the processes
// below it. When these processes reach the limit, each of them waits for the
// kernel to free memory. [Measure] reads how much of the limit is free and
// how long the processes waited.
package memory

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Usage holds the memory of a slice.
type Usage struct {
	// Slice is the name of the slice, such as claude.slice.
	Slice string

	// Limit is the memory that the slice allows, in bytes.
	Limit uint64

	// Used is the memory that the kernel cannot free, in bytes. It leaves
	// out the file cache, because the kernel drops the cache when a process
	// needs memory.
	Used uint64

	// Pressure is the percent of the last 60 seconds in which every process
	// of the slice that had work waited for memory. It is 0 on a kernel
	// that does not record it.
	Pressure float64
}

// Free returns the memory below the limit, in bytes.
func (u Usage) Free() uint64 {
	return u.Limit - min(u.Limit, u.Used)
}

// Measure returns the memory of the nearest slice that holds this process
// and that has a memory limit. It reports false when no slice limits the
// process, such as on macOS. root is the directory that holds proc and sys,
// which is / outside a test.
func Measure(root string) (Usage, bool, error) {
	data, err := os.ReadFile(filepath.Join(root, "proc", "self", "cgroup"))
	if errors.Is(err, fs.ErrNotExist) {
		return Usage{}, false, nil
	}

	if err != nil {
		return Usage{}, false, fmt.Errorf("reading the control group of the process: %w", err)
	}

	for group := unified(string(data)); group != "/"; group = path.Dir(group) {
		if !strings.HasSuffix(group, ".slice") {
			continue
		}

		dir := filepath.Join(root, "sys", "fs", "cgroup", group)

		limit, limited, err := readLimit(dir)
		if err != nil {
			return Usage{}, false, err
		}

		if !limited {
			continue
		}

		u := Usage{Slice: path.Base(group), Limit: limit}

		u.Used, err = readUsed(dir)
		if err != nil {
			return Usage{}, false, err
		}

		u.Pressure, err = readPressure(dir)
		if err != nil {
			return Usage{}, false, err
		}

		return u, true, nil
	}

	return Usage{}, false, nil
}

// unified returns the path of the process in the version 2 hierarchy, whose
// line in /proc/self/cgroup starts with 0::. The path is / without such a
// line.
func unified(text string) string {
	for line := range strings.Lines(text) {
		if group, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "0::"); ok {
			return path.Clean("/" + group)
		}
	}

	return "/"
}

// readLimit returns the memory limit of a control group. It reports false
// for a group without a limit.
func readLimit(dir string) (uint64, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "memory.max"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}

	if err != nil {
		return 0, false, fmt.Errorf("reading the memory limit: %w", err)
	}

	text := strings.TrimSpace(string(data))
	if text == "max" {
		return 0, false, nil
	}

	limit, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("reading the memory limit of %s: %w", dir, err)
	}

	return limit, true, nil
}

// readUsed returns the sum of the anonymous memory and the shared memory of
// a control group. The kernel can free neither of them without swap.
func readUsed(dir string) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return 0, fmt.Errorf("reading the memory use: %w", err)
	}

	var used uint64

	for line := range strings.Lines(string(data)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name != "anon" && name != "shmem" {
			continue
		}

		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("reading the memory use of %s: %w", dir, err)
		}

		used += n
	}

	return used, nil
}

// readPressure returns the avg60 value of the full line of a control group.
func readPressure(dir string) (float64, error) {
	data, err := os.ReadFile(filepath.Join(dir, "memory.pressure"))
	if err != nil {
		// A kernel without pressure records has no such file, or it refuses
		// each read of the file.
		return 0, nil //nolint:nilerr // see the comment
	}

	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "full" {
			continue
		}

		for _, field := range fields[1:] {
			value, ok := strings.CutPrefix(field, "avg60=")
			if !ok {
				continue
			}

			pressure, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return 0, fmt.Errorf("reading the memory pressure of %s: %w", dir, err)
			}

			return pressure, nil
		}
	}

	return 0, nil
}
