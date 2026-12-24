package usage_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSelf_LargeParent checks that the peak of a process does not count
// the memory of the process that started it.
func TestSelf_LargeParent(t *testing.T) {
	t.Parallel()

	got := runHelper(t, 200, "child")
	require.Len(t, got, 2)

	child, parent := got[0], got[1]

	assert.Greater(t, parent.SelfPeak, int64(200*mib))
	assert.Less(t, child.SelfPeak, int64(100*mib))
	assert.Positive(t, child.SelfPeak)
}
