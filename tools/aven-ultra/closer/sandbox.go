package closer

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const (
	// mountInfo is the file that lists the mount points of this process.
	// Darwin does not have the file.
	mountInfo = "/proc/self/mountinfo"

	// nullDevice is the device number 1,3 of /dev/null on Linux.
	nullDevice = 1<<8 | 3
)

// octalEscape matches a character that the kernel escapes in a mount
// point, such as \040 for a space.
var octalEscape = regexp.MustCompile(`\\[0-7]{3}`)

// mountPoints returns the mount points in the mount namespace of this
// process. Field 5 of each line of the mountinfo file names one mount
// point. The kernel writes each space, tab, newline, and backslash in that
// field as an octal escape. The function returns none when it cannot read
// the file.
func mountPoints(file string) map[string]bool {
	points := map[string]bool{}

	data, err := os.ReadFile(file)
	if err != nil {
		return points
	}

	for line := range strings.Lines(string(data)) {
		fields := strings.Split(line, " ")
		if len(fields) < 5 {
			continue
		}

		points[octalEscape.ReplaceAllStringFunc(fields[4], func(escaped string) string {
			char, err := strconv.ParseUint(escaped[1:], 8, 8)
			if err != nil {
				return escaped
			}

			return string([]byte{byte(char)})
		})] = true
	}

	return points
}

// sandboxStub reports whether a path is a mount point that the Linux
// sandbox of Claude Code made.
//
// bubblewrap needs a path to mount on. For each missing path that a
// sandboxed command must not write, the sandbox creates an empty file and
// mounts /dev/null over it. The path then reads as /dev/null. When a
// sandbox starts while another sandboxed command holds such a file, the new
// sandbox finds the empty file and mounts it over itself. The path then
// reads as an empty regular file whose real path is a mount point.
func sandboxStub(path string, mounts map[string]bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}

	if stat, ok := info.Sys().(*syscall.Stat_t); ok && info.Mode()&os.ModeCharDevice != 0 {
		return uint64(stat.Rdev) == nullDevice //nolint:gosec,unconvert // the type differs between the systems
	}

	return info.Mode().IsRegular() && info.Size() == 0 && mounts[realPath(path)]
}
