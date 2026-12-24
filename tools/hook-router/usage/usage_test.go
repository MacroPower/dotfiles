package usage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/usage"
)

const (
	mib = 1 << 20

	// allocEnv makes the test binary run [helper] instead of the tests.
	// Its value is the memory in MiB that the helper touches.
	allocEnv = "USAGE_TEST_ALLOC_MIB"

	// burnTime is the CPU time that each helper uses at least.
	burnTime = 50 * time.Millisecond
)

// report is what [helper] prints.
type report struct {
	SelfCPU      time.Duration `json:"selfCPU"`
	SelfPeak     int64         `json:"selfPeak"`
	ChildrenCPU  time.Duration `json:"childrenCPU"`
	ChildrenPeak int64         `json:"childrenPeak"`
}

func TestMain(m *testing.M) {
	if size := os.Getenv(allocEnv); size != "" {
		err := helper(context.Background(), size)
		if err != nil {
			panic(err)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

// helper touches size MiB of memory, uses CPU time, and prints the
// [report] of its process. When the command line has an argument, it
// first starts a second helper that touches 1 MiB.
func helper(ctx context.Context, size string) error {
	n, err := strconv.Atoi(size)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", allocEnv, err)
	}

	block := make([]byte, n*mib)
	for i := range block {
		block[i] = 1
	}

	var r report

	for r.SelfCPU < burnTime {
		for i := range block {
			block[i]++
		}

		self, err := usage.Self()
		if err != nil {
			return fmt.Errorf("reading own usage: %w", err)
		}

		r.SelfCPU = self.User + self.System
		r.SelfPeak = self.PeakRSSBytes
	}

	if len(os.Args) > 1 {
		cmd := exec.CommandContext(ctx, os.Args[0])

		cmd.Env = append(os.Environ(), allocEnv+"=1")
		cmd.Stdout = os.Stdout

		err = cmd.Run()
		if err != nil {
			return fmt.Errorf("running child helper: %w", err)
		}
	}

	children, err := usage.Children()
	if err != nil {
		return fmt.Errorf("reading usage of children: %w", err)
	}

	r.ChildrenCPU = children.User + children.System
	r.ChildrenPeak = children.PeakRSSBytes

	err = json.NewEncoder(os.Stdout).Encode(r)
	if err != nil {
		return fmt.Errorf("printing report: %w", err)
	}

	return nil
}

// runHelper runs a [helper] that touches size MiB and returns the
// reports that it and its child print. The child ends first, so its
// report comes first.
func runHelper(t *testing.T, size int, args ...string) []report {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)

	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", allocEnv, size))
	cmd.Stderr = os.Stderr

	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())

	var got []report

	for dec := json.NewDecoder(out); dec.More(); {
		var r report

		require.NoError(t, dec.Decode(&r))

		got = append(got, r)
	}

	require.NoError(t, cmd.Wait())

	return got
}

// TestSelf checks the unit of the peak memory. A peak in kilobytes is
// less than the lower bound, and a peak that takes the factor twice is
// more than the upper bound.
func TestSelf(t *testing.T) {
	t.Parallel()

	got := runHelper(t, 200)
	require.Len(t, got, 1)

	assert.GreaterOrEqual(t, got[0].SelfCPU, burnTime)
	assert.Greater(t, got[0].SelfPeak, int64(200*mib))
	assert.Less(t, got[0].SelfPeak, int64(2000*mib))
	assert.Zero(t, got[0].ChildrenCPU, "the helper started no child")
	assert.Zero(t, got[0].ChildrenPeak, "the helper started no child")
}

func TestChildren(t *testing.T) {
	t.Parallel()

	runHelper(t, 200)

	got, err := usage.Children()
	require.NoError(t, err)

	assert.GreaterOrEqual(t, got.User+got.System, burnTime)
	assert.Greater(t, got.PeakRSSBytes, int64(200*mib))
	assert.Less(t, got.PeakRSSBytes, int64(2000*mib))
}
