package runs_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

func TestWriteFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "new", "file")

	for _, text := range []string{"first", "second"} {
		require.NoError(t, runs.WriteFile(file, text))

		got, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, text, string(got))
	}

	// A write that fails leaves no other file behind.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "new", "taken"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new", "taken", "x"), nil, 0o644))
	require.Error(t, runs.WriteFile(filepath.Join(dir, "new", "taken"), "text"))

	entries, err := os.ReadDir(filepath.Join(dir, "new"))
	require.NoError(t, err)
	assert.Len(t, entries, 2)
}

func TestLock(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "lock")

	unlock, err := runs.Lock(file)
	require.NoError(t, err)

	taken := make(chan struct{})

	go func() {
		defer close(taken)

		again, err := runs.Lock(file)
		if assert.NoError(t, err) {
			again()
		}
	}()

	select {
	case <-taken:
		t.Fatal("two holders of one lock")
	case <-time.After(50 * time.Millisecond):
	}

	unlock()
	<-taken
}

func TestEncode(t *testing.T) {
	t.Parallel()

	value := map[string]any{"b": []int{1}, "a": "<x> & é"}

	text, err := runs.Encode(value, "")
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":"<x> & é","b":[1]}`, text)

	text, err = runs.Encode(value, " ")
	require.NoError(t, err)
	assert.JSONEq(t, "{\n \"a\": \"<x> & é\",\n \"b\": [\n  1\n ]\n}", text)
}

func TestTryLock(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "lock")

	unlock, locked, err := runs.TryLock(file)
	require.NoError(t, err)
	assert.True(t, locked)

	other, locked, err := runs.TryLock(file)
	require.NoError(t, err)
	assert.False(t, locked)

	// The second caller does not release the lock of the first one.
	other()

	_, locked, err = runs.TryLock(file)
	require.NoError(t, err)
	assert.False(t, locked)

	unlock()

	unlock, locked, err = runs.TryLock(file)
	require.NoError(t, err)
	assert.True(t, locked)
	unlock()
}

func TestResolve(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "real"), 0o755))
	require.NoError(t, os.Symlink("real", filepath.Join(dir, "link")))

	for path, want := range map[string]string{
		"real": "real", "link": "real", "link/a/b": "real/a/b", "missing/../link/a": "real/a",
	} {
		got, err := runs.Resolve(dir + "/" + path)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, want), got)
	}
}

func TestAppendFile(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "notes.md")

	for _, line := range []string{"one\n", "two\n"} {
		require.NoError(t, runs.AppendFile(file, line))
	}

	got, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "one\ntwo\n", string(got))

	require.ErrorIs(t, runs.AppendFile(filepath.Join(file, "x"), "one\n"), syscall.ENOTDIR)
}
