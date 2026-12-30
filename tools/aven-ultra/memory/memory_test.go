package memory_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/memory"
)

func TestMeasure(t *testing.T) {
	t.Parallel()

	const (
		process  = "proc/self/cgroup"
		user     = "sys/fs/cgroup/user.slice/"
		claude   = user + "claude.slice/"
		stat     = "anon 300\nfile 5000\nkernel 7\nshmem 20\nshmem_thp 9\n"
		pressure = "some avg10=1.00 avg60=2.00 avg300=3.00 total=4\n" +
			"full avg10=5.00 avg60=6.50 avg300=7.00 total=8\n"
	)

	tests := map[string]struct {
		files map[string]string
		err   string
		want  memory.Usage
		ok    bool
	}{
		"no control groups": {},
		"no slice with a limit": {
			files: map[string]string{process: "0::/user.slice/a.scope\n", user + "memory.max": "max\n"},
		},
		"only the scope has a limit": {
			files: map[string]string{process: "0::/user.slice/a.scope\n", user + "a.scope/memory.max": "10\n"},
		},
		"the root of a control group namespace": {files: map[string]string{process: "0::/\n"}},
		"only the version 1 hierarchies":        {files: map[string]string{process: "4:memory:/user.slice\n"}},
		"the file cache does not count": {
			files: map[string]string{
				process: "0::/user.slice/claude.slice/a.scope\n", claude + "a.scope/memory.max": "10\n",
				claude + "memory.max": "1000\n", claude + "memory.stat": stat, claude + "memory.pressure": pressure,
			},
			want: memory.Usage{Slice: "claude.slice", Limit: 1000, Used: 320, Pressure: 6.5}, ok: true,
		},
		"a slice without a limit inside the slice": {
			files: map[string]string{
				process: "0::/user.slice/claude.slice/claude-daemons.slice/a.scope\n",
				claude + "claude-daemons.slice/memory.max": "max\n",
				claude + "memory.max":                      "1000\n", claude + "memory.stat": stat,
			},
			want: memory.Usage{Slice: "claude.slice", Limit: 1000, Used: 320}, ok: true,
		},
		"a limit that is not a number": {
			files: map[string]string{process: "0::/user.slice\n", user + "memory.max": "many\n"},
			err:   "reading the memory limit of ",
		},
		"no memory use": {
			files: map[string]string{process: "0::/user.slice\n", user + "memory.max": "1000\n"},
			err:   "reading the memory use: ",
		},
		"a memory use that is not a number": {
			files: map[string]string{
				process: "0::/user.slice\n", user + "memory.max": "1000\n", user + "memory.stat": "anon many\n",
			},
			err: "reading the memory use of ",
		},
		"a memory pressure that is not a number": {
			files: map[string]string{
				process: "0::/user.slice\n", user + "memory.max": "1000\n", user + "memory.stat": stat,
				user + "memory.pressure": "full avg10=0.00 avg60=many\n",
			},
			err: "reading the memory pressure of ",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()

			for file, text := range tc.files {
				require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(root, file), []byte(text), 0o644))
			}

			got, ok, err := memory.Measure(root)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFree(t *testing.T) {
	t.Parallel()

	assert.Equal(t, uint64(70), memory.Usage{Limit: 100, Used: 30}.Free())
	assert.Zero(t, memory.Usage{Limit: 100, Used: 130}.Free())
}
