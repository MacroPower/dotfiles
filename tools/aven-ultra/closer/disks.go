package closer

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/disk"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// ended is what the status command and the watch command print for a run
// that has ended.
const endedText = "no task is pending, inflight, approved, or proposed"

// gigabyte is the count of bytes that the disk floor and the output call a
// GB.
const gigabyte = 1 << 30

// defaultDiskPaths returns the disk paths with which a run starts. Most
// build caches fill the home directory of the user, which another file
// system can hold.
func defaultDiskPaths(repo string) []string {
	home, err := os.UserHomeDir()
	if err != nil || !isDir(home) {
		return []string{repo}
	}

	return unique([]string{repo, home})
}

// diskPaths returns the paths whose file systems the run watches.
func (c *config) diskPaths() []string {
	if c.DiskPaths == nil {
		return defaultDiskPaths(c.Repo)
	}

	return c.DiskPaths
}

// measured is one watched path and the space of its file system.
type measured struct {
	err    error
	path   string
	usage  disk.Usage
	device uint64
}

// measure measures the file system that holds a path.
func measure(path string) measured {
	m := measured{path: path}

	info, err := os.Stat(path) //nolint:gosec // a path of the config
	if err != nil {
		m.err = err

		return m
	}

	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		m.device = uint64(stat.Dev) //nolint:gosec,unconvert // the type differs between the systems
	}

	m.usage, m.err = disk.Measure(path)

	return m
}

// cause returns the text of the system error that kept the command from
// measuring the path.
func (m *measured) cause() string {
	var errno syscall.Errno

	if errors.As(m.err, &errno) {
		return errno.Error()
	}

	return m.err.Error()
}

// diskText is the line of one watched file system.
type diskText struct {
	text string
	low  bool
}

// disks returns one line per watched file system.
//
// The line names the first disk path that the file system holds, so two
// paths on one file system give one line. A file system is low when its
// free space is less than the floor in GB, or less than its percent floor.
// The percent floor of a file system is the highest percent floor of the
// disk paths that it holds, and it applies to no other file system. A path
// that the command cannot measure counts as low, so that the watch command
// reports the path.
//
// The worktrees of the tasks fill the file system of the work clones, so
// the run watches the directory of the run records too.
func (r *run) disks() []diskText {
	cfg := &r.st.Config

	paths := unique(append(slices.Clone(cfg.diskPaths()), os.Getenv(runs.Dir)))
	all := make([]measured, 0, len(paths))
	highest := map[uint64]string{}

	for _, path := range paths {
		m := measure(path)
		all = append(all, m)

		if m.err == nil && cfg.DiskFloorPercent[path] > cfg.DiskFloorPercent[highest[m.device]] {
			highest[m.device] = path
		}
	}

	var (
		found []diskText
		seen  []uint64
	)

	for n := range all {
		m := &all[n]

		switch {
		case m.err != nil:
			found = append(found, diskText{text: m.path + ": cannot measure the free space, " + m.cause(), low: true})
		case !slices.Contains(seen, m.device):
			seen = append(seen, m.device)
			found = append(found, m.text(cfg, highest[m.device]))
		}
	}

	return found
}

// text returns the line of the file system. by is the disk path that gives
// it its percent floor, or an empty text.
func (m *measured) text(cfg *config, by string) diskText {
	size, free := float64(m.usage.Size)/gigabyte, float64(m.usage.Free)/gigabyte
	floor, source := cfg.DiskFloorGB, ""

	if percent := cfg.DiskFloorPercent[by]; size*percent/100 > floor {
		floor = size * percent / 100
		source = fmt.Sprintf(" set by --disk-floor-percent %s=%.6g", by, percent)
	}

	share := 0.0
	if size > 0 {
		share = 100 * free / size
	}

	text := fmt.Sprintf("%s: %.0f GB free of %.0f GB (%.0f%%), ", m.path, free, size, share)
	low := free < floor

	if low {
		text += "less than the "
	}

	text += "floor "

	if low {
		text += "of "
	}

	return diskText{text: fmt.Sprintf("%s%.0f GB%s", text, floor, source), low: low}
}

// setupWatch adds the flags of the watch command.
func setupWatch(fs *flag.FlagSet) func(*run, []string) error {
	interval := secondsFlag(fs, "interval", defaultInterval, fmt.Sprintf(
		"wait `SECONDS` between two measurements. The default is %d", defaultInterval))

	return onRun(func(r *run, _ []string) error { return r.watch(*interval) })
}

// watch prints one DISK line per low file system and one ENDED line for a
// run that has ended, and then it returns. It measures again until one of
// them applies.
func (r *run) watch(interval float64) error {
	for {
		var err error

		r.st, err = loadState(r.dir)
		if err != nil {
			return err
		}

		stop := r.st.ended()

		for _, d := range r.disks() {
			if d.low {
				r.printf("DISK %s", d.text)

				stop = true
			}
		}

		if r.st.ended() {
			r.printf("ENDED %s", endedText)
		}

		if stop {
			return nil
		}

		time.Sleep(time.Duration(interval * float64(time.Second)))
	}
}
