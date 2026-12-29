package disk_test

import (
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/disk"
)

func TestMeasure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	usage, err := disk.Measure(dir)
	require.NoError(t, err)
	assert.Positive(t, usage.Size)
	assert.LessOrEqual(t, usage.Free, usage.Size)

	_, err = disk.Measure(filepath.Join(dir, "missing"))
	require.ErrorIs(t, err, fs.ErrNotExist)
}
