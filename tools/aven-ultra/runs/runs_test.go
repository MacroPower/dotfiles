package runs_test

import (
	"os"
	"path/filepath"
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
