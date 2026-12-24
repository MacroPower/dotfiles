package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/store"
)

func TestOpen(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		name   string
		create bool
	}{
		"new file":                      {name: "audit.db"},
		"file that others can read":     {name: "audit.db", create: true},
		"characters with a URI meaning": {name: "a?b%20#c.db"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "state")
			path := filepath.Join(dir, tc.name)

			if tc.create {
				require.NoError(t, os.Mkdir(dir, 0o700))
				require.NoError(t, os.WriteFile(path, nil, 0o600))
				// A chmod sets the mode whatever the umask is.
				require.NoError(t, os.Chmod(path, 0o644))
			}

			st, err := store.Open(t.Context(), path)
			require.NoError(t, err)
			require.NoError(t, st.Write(t.Context(), &store.Batch{Offsets: map[string]int64{"s1.jsonl": 7}}))
			require.NoError(t, st.Close())

			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, tc.name, entries[0].Name())

			info, err := entries[0].Info()
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode())
			assert.Positive(t, info.Size())

			st, err = store.Open(t.Context(), path)
			require.NoError(t, err)

			got, err := st.Offsets(t.Context())
			require.NoError(t, err)
			assert.Equal(t, map[string]int64{"s1.jsonl": 7}, got)
			require.NoError(t, st.Close())
		})
	}
}
