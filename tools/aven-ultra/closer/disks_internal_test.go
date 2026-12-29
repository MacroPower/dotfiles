package closer

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/disk"
)

// diskPattern returns the pattern of the line of a file system, which
// starts with a text such as the path. source follows the floor. It names
// the percent floor that applies.
func diskPattern(start string, low bool, source string) string {
	floor := "floor "
	if low {
		floor = "less than the floor of "
	}

	return "^" + regexp.QuoteMeta(start) + `: \d+ GB free of \d+ GB \(\d+%\), ` + floor + `\d+ GB` +
		regexp.QuoteMeta(source) + "$"
}

// atRoot replaces TMP in each text with the directory of the test. The
// repository and the home directory lie there as well.
func (f *fixture) atRoot(texts ...string) []string {
	found := []string{}
	for _, text := range texts {
		found = append(found, strings.ReplaceAll(text, "TMP", f.tmp))
	}

	return found
}

// assertDisks checks the disk paths and the percent floors of the run. A
// text such as "TMP/cache=25" gives a path with its percent floor.
func (f *fixture) assertDisks(cfg *config, want ...string) {
	f.t.Helper()

	paths, floors := []string{}, map[string]float64{}

	for _, text := range f.atRoot(want...) {
		var percents floorPercents

		path := text
		if !has(text) && percents.Set(text) == nil {
			path = percents[0].path
			floors[path] = percents[0].percent
		}

		paths = append(paths, path)
	}

	assert.Equal(f.t, paths, cfg.DiskPaths)
	assert.Equal(f.t, floors, cfg.DiskFloorPercent)
}

// makeDirs creates directories beside the repository.
func (f *fixture) makeDirs(names ...string) {
	f.t.Helper()

	for _, name := range names {
		require.NoError(f.t, os.Mkdir(filepath.Join(f.tmp, name), 0o755))
	}
}

// otherFileSystem returns a path on another file system than that of the
// test. It skips the test when no such path exists.
func (f *fixture) otherFileSystem() string {
	f.t.Helper()

	own := measure(f.tmp)
	require.NoError(f.t, own.err)

	for _, path := range []string{"/dev", "/dev/shm", "/run", "/"} {
		if m := measure(path); m.err == nil && m.device != own.device {
			return path
		}
	}

	f.t.Skip("no path sits on another file system")

	return ""
}

func TestInitSetsDisks(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		flags []string
		want  []string
		gb    float64
	}{
		"no flag":         {want: []string{"TMP/repo", "TMP/home"}},
		"--disk-floor-gb": {flags: []string{"--disk-floor-gb=12.5"}, gb: 12.5, want: []string{"TMP/repo", "TMP/home"}},
		"paths keep their order": {
			flags: []string{"--disk-path=TMP/other", "--disk-path=TMP/cache"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/other", "TMP/cache"},
		},
		"a default path appears once": {
			flags: []string{"--disk-path=TMP/home", "--disk-path=TMP/cache"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/cache"},
		},
		"a relative path": {
			flags: []string{"--disk-path=../cache"}, want: []string{"TMP/repo", "TMP/home", "TMP/cache"},
		},
		"a percent floor of a default path": {
			flags: []string{"--disk-floor-percent=TMP/home=25"}, want: []string{"TMP/repo", "TMP/home=25"},
		},
		"a percent floor adds its path": {
			flags: []string{"--disk-floor-percent=TMP/home=10", "--disk-floor-percent=TMP/cache=25"},
			want:  []string{"TMP/repo", "TMP/home=10", "TMP/cache=25"},
		},
		"the last percent floor of a path": {
			flags: []string{"--disk-floor-percent=TMP/cache=25", "--disk-floor-percent=TMP/cache=12.5"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/cache=12.5"},
		},
		"a floor of 0 percent adds no path": {
			flags: []string{"--disk-floor-percent=TMP/cache=0"}, want: []string{"TMP/repo", "TMP/home"},
		},
		"the last equals sign ends the path": {
			flags: []string{"--disk-floor-percent=TMP/a=b=25"}, want: []string{"TMP/repo", "TMP/home", "TMP/a=b=25"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.makeDirs("cache", "other", "a=b")
			f.init(f.atRoot(tc.flags...)...)

			cfg := f.state().Config
			f.assertDisks(&cfg, tc.want...)

			if tc.gb == 0 {
				tc.gb = defaultDiskFloor
			}

			assert.InDelta(t, tc.gb, cfg.DiskFloorGB, 0)
		})
	}
}

func TestConfigChangesDisks(t *testing.T) {
	t.Parallel()

	// Each case starts from a run with a percent floor for TMP/cache.
	tests := map[string]struct {
		flags []string
		want  []string

		// gone says whether the test removes TMP/cache first.
		gone bool
	}{
		"--disk-path adds a path": {
			flags: []string{"--disk-path=TMP/other"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/cache=25", "TMP/other"},
		},
		"--disk-path keeps one copy of a path": {
			flags: []string{"--disk-path=TMP/cache"}, want: []string{"TMP/repo", "TMP/home", "TMP/cache=25"},
		},
		"--no-disk-path removes a path and its floor": {
			flags: []string{"--no-disk-path=TMP/cache"}, want: []string{"TMP/repo", "TMP/home"}, gone: true,
		},
		"--no-disk-path removes a default path": {
			flags: []string{"--no-disk-path=TMP/home"}, want: []string{"TMP/repo", "TMP/cache=25"},
		},
		"both path flags": {
			flags: []string{"--disk-path=TMP/other", "--no-disk-path=TMP/repo", "--no-disk-path=TMP/cache"},
			want:  []string{"TMP/home", "TMP/other"},
		},
		"a floor for another disk path": {
			flags: []string{"--disk-floor-percent=TMP/home=10"},
			want:  []string{"TMP/repo", "TMP/home=10", "TMP/cache=25"},
		},
		"a floor adds its path": {
			flags: []string{"--disk-floor-percent=TMP/other=10"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/cache=25", "TMP/other=10"},
		},
		"a floor replaces the floor of its path": {
			flags: []string{"--disk-floor-percent=TMP/cache=12.5"},
			want:  []string{"TMP/repo", "TMP/home", "TMP/cache=12.5"},
		},
		"a floor of 0 percent keeps the path": {
			flags: []string{"--disk-floor-percent=TMP/cache=0"}, want: []string{"TMP/repo", "TMP/home", "TMP/cache"},
		},
		"a floor of 0 percent adds no path": {
			flags: []string{"--disk-floor-percent=TMP/other=0"}, want: []string{"TMP/repo", "TMP/home", "TMP/cache=25"},
		},
		"--no-disk-path wins over a floor of its path": {
			flags: []string{"--disk-floor-percent=TMP/cache=10", "--no-disk-path=TMP/cache"},
			want:  []string{"TMP/repo", "TMP/home"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.makeDirs("cache", "other")
			f.init(f.atRoot("--disk-floor-percent=TMP/cache=25")...)

			if tc.gone {
				require.NoError(t, os.Remove(filepath.Join(f.tmp, "cache")))
			}

			want := f.state().Config
			after := f.changeConfig(f.atRoot(tc.flags...)...)
			f.assertDisks(&after, tc.want...)

			want.DiskPaths, want.DiskFloorPercent = after.DiskPaths, after.DiskFloorPercent
			assert.Equal(t, want, after)
		})
	}
}

func TestDiskText(t *testing.T) {
	t.Parallel()

	const (
		home  = "/home"
		space = "/repo: 400 GB free of 1000 GB (40%), "
		by    = " set by --disk-floor-percent /home="
	)

	tests := map[string]struct {
		want    string
		size    uint64
		gb      float64
		percent float64
		low     bool
	}{
		"no floor":                        {size: 1000, want: space + "floor 0 GB"},
		"as much free space as the floor": {size: 1000, gb: 400, want: space + "floor 400 GB"},
		"less free space than the floor": {
			size: 1000,
			gb:   401,
			low:  true,
			want: space + "less than the floor of 401 GB",
		},
		"a percent floor": {size: 1000, percent: 12.5, want: space + "floor 125 GB" + by + "12.5"},
		"less than the percent floor": {
			size:    1000,
			percent: 50,
			low:     true,
			want:    space + "less than the floor of 500 GB" + by + "50",
		},
		"the floor in GB is higher": {size: 1000, gb: 100, percent: 5, want: space + "floor 100 GB"},
		"only the floor in percent is met": {
			size:    1000,
			gb:      500,
			percent: 25,
			low:     true,
			want:    space + "less than the floor of 500 GB",
		},
		"only the floor in GB is met": {
			size:    1000,
			gb:      300,
			percent: 50,
			low:     true,
			want:    space + "less than the floor of 500 GB" + by + "50",
		},

		// The proc file system of Linux reports a size of 0.
		"no size": {percent: 50, want: "/repo: 0 GB free of 0 GB (0%), floor 0 GB"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := measured{path: "/repo", usage: disk.Usage{
				Size: tc.size * gigabyte, Free: tc.size * gigabyte * 2 / 5,
			}}
			cfg := &config{DiskFloorGB: tc.gb, DiskFloorPercent: map[string]float64{home: tc.percent}}
			assert.Equal(t, diskText{text: tc.want, low: tc.low}, m.text(cfg, home))
		})
	}
}

func TestHighestPercentFloorOfFileSystemApplies(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		floors []string
		want   string
	}{
		"the later path":   {floors: []string{"TMP/home=1", "TMP/cache=100"}, want: "TMP/cache=100"},
		"the earlier path": {floors: []string{"TMP/home=100", "TMP/cache=1"}, want: "TMP/home=100"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.makeDirs("cache")

			flags := []string{"--disk-floor-gb=0"}
			for _, floor := range f.atRoot(tc.floors...) {
				flags = append(flags, "--disk-floor-percent="+floor)
			}

			f.init(flags...)

			// The files of the test take space, so no file system meets a floor
			// of 100 percent.
			source := " set by --disk-floor-percent " + f.atRoot(tc.want)[0]
			found := prefixed(f.cmd("status"), "disk ")
			require.Len(t, found, 1)
			assert.Regexp(t, diskPattern(f.repo, true, source), found[0])

			watched := strings.Split(f.cmd("watch"), "\n")
			require.Len(t, watched, 3)
			assert.Regexp(t, diskPattern("DISK "+f.repo, true, source), watched[0])
			assert.Equal(t, watchEnded, watched[1])
		})
	}
}

func TestEachFileSystemHasOwnFloor(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.otherFileSystem()
	percent := f.home + "=100"
	f.init("--disk-floor-gb=0", "--disk-path", other, "--disk-floor-percent", percent)
	f.setTasks(map[string]string{ref: stateInflight})

	found := prefixed(f.cmd("status"), "disk ")
	require.Len(t, found, 2)
	assert.Regexp(t, diskPattern(f.repo, true, " set by --disk-floor-percent "+percent), found[0])
	assert.Regexp(t, diskPattern(other, false, ""), found[1])

	// watch names only the file system that is low.
	assert.Len(t, prefixed(f.cmd("watch"), "DISK "), 1)

	f.cmd("config", "--disk-floor-percent", f.home+"=0")

	found = f.watchUntil("config", "--disk-floor-gb=1e12")
	require.Len(t, found, 2)
	assert.Regexp(t, diskPattern("DISK "+f.repo, true, ""), found[0])
	assert.Regexp(t, diskPattern("DISK "+other, true, ""), found[1])
}

func TestStatusPrintsOneLinePerFileSystem(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init("--disk-floor-gb=0")

	// Each line names the first path of the file system. The run watches the
	// directory of the work clones without a disk path too.
	for _, path := range []string{f.repo, f.home, filepath.Join(f.tmp, "runs")} {
		found := prefixed(f.cmd("status"), "disk ")
		require.Len(t, found, 1)
		assert.Regexp(t, diskPattern(path, false, ""), found[0])

		if slices.Contains(f.state().Config.DiskPaths, path) {
			f.cmd("config", "--no-disk-path", path)
		}
	}

	assert.Empty(t, f.state().Config.DiskPaths)
	assert.Equal(t, watchEnded+"\n", f.cmd("watch"))
}

func TestRunWithoutHomeWatchesRepository(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.home = filepath.Join(f.tmp, "absent")
	f.init("--disk-floor-gb=0")
	assert.Equal(t, []string{f.repo}, f.state().Config.DiskPaths)

	// watch reports each path that it cannot measure.
	assert.Equal(t, watchEnded+"\n", f.cmd("watch"))
}

func TestDiskPathWithoutMeasure(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.makeDirs("cache")

	cache := filepath.Join(f.tmp, "cache")
	f.init("--disk-floor-gb=0", "--disk-path", cache)
	require.NoError(t, os.Remove(cache))

	want := cache + ": cannot measure the free space, no such file or directory"
	found := prefixed(f.cmd("status"), "disk ")
	require.Len(t, found, 2)
	assert.Regexp(t, diskPattern(f.repo, false, ""), found[0])
	assert.Equal(t, want, found[1])
	assert.Equal(t, "DISK "+want+"\n"+watchEnded+"\n", f.cmd("watch"))
}

func TestStateWithoutDiskKeys(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.makeDirs("cache", "other")
	f.init(f.atRoot("--disk-floor-gb=0", "--disk-floor-percent=TMP/cache=100")...)
	f.dropKeys("config.diskFloorPercent", "config.diskPaths")

	found := prefixed(f.cmd("status"), "disk ")
	require.Len(t, found, 1)
	assert.Regexp(t, diskPattern(f.repo, false, ""), found[0])
	assert.Equal(t, watchEnded+"\n", f.cmd("watch"))

	// config adds to the default paths.
	cfg := f.changeConfig(f.atRoot("--disk-path=TMP/other", "--disk-floor-percent=TMP/home=25")...)
	f.assertDisks(&cfg, "TMP/repo", "TMP/home=25", "TMP/other")
}
