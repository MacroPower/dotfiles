package events_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "modernc.org/sqlite"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// openRaw opens the database at path without the settings of
// [events.Open], for the checks of a test.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, db.Close())
	})

	return db
}

// lock holds the write lock of the database at path until the test
// ends.
func lock(t *testing.T, path string) {
	t.Helper()

	conn, err := openRaw(t, path).Conn(t.Context())
	require.NoError(t, err)

	_, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	require.NoError(t, err)

	t.Cleanup(func() {
		_, err := conn.ExecContext(context.WithoutCancel(t.Context()), "ROLLBACK")
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	})
}

// record opens the database at path, records d, and closes it.
func record(t *testing.T, path string, d events.Decision) {
	t.Helper()

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, db.RecordDecision(t.Context(), d))
	require.NoError(t, db.Close())
}

func TestRecordDecision(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing", "events.db")
	want := []events.Decision{
		{
			SessionID: "s1",
			AgentID:   "a1",
			ToolUseID: "toolu_1",
			Tool:      "Bash",
			Rule:      "command-deny",
			Pattern:   "gh api",
			Action:    events.ActionDeny,
		},
		{SessionID: "s1", Tool: "Write", Rule: "write-guard", Action: events.ActionAsk},
	}

	before := time.Now().Add(-time.Second)

	for _, d := range want {
		record(t, path, d)
	}

	rows, err := openRaw(t, path).QueryContext(t.Context(), `
		SELECT created_at, session_id, agent_id, tool_use_id, tool, rule, pattern, action
		FROM decisions ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []events.Decision

	for rows.Next() {
		var (
			d         events.Decision
			createdAt string
		)

		require.NoError(t, rows.Scan(
			&createdAt, &d.SessionID, &d.AgentID, &d.ToolUseID, &d.Tool, &d.Rule, &d.Pattern, &d.Action,
		))

		created, err := time.Parse(time.RFC3339, createdAt)
		require.NoError(t, err)
		assert.WithinRange(t, created, before, time.Now().Add(time.Second))

		got = append(got, d)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, want, got)
}

// millis returns the DurationMS field of an [events.ToolCall] that ran
// for n milliseconds.
func millis(n int64) *int64 { return &n }

func TestRecordToolCall(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")
	want := []events.ToolCall{
		{
			SessionID:  "s1",
			AgentID:    "a1",
			ToolUseID:  "toolu_1",
			Tool:       "Bash",
			DurationMS: millis(12_345),
			Result:     events.ResultSuccess,
		},
		{SessionID: "s1", ToolUseID: "toolu_2", Tool: "Read", DurationMS: millis(0), Result: events.ResultFailure},
		{SessionID: "s1", ToolUseID: "toolu_3", Tool: "Write", Result: events.ResultSuccess},
	}

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)

	before := time.Now().Add(-time.Second)

	for _, call := range want {
		require.NoError(t, db.RecordToolCall(t.Context(), call))
	}

	require.NoError(t, db.Close())

	rows, err := openRaw(t, path).QueryContext(t.Context(), `
		SELECT created_at, session_id, agent_id, tool_use_id, tool, duration_ms, result
		FROM tool_calls ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []events.ToolCall

	for rows.Next() {
		var (
			call      events.ToolCall
			createdAt string
		)

		require.NoError(t, rows.Scan(
			&createdAt, &call.SessionID, &call.AgentID, &call.ToolUseID, &call.Tool, &call.DurationMS, &call.Result,
		))

		created, err := time.Parse(time.RFC3339, createdAt)
		require.NoError(t, err)
		assert.WithinRange(t, created, before, time.Now().Add(time.Second))

		got = append(got, call)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, want, got)
}

// A database that an earlier hook-router created has only the decisions
// table. Open must add the other table and keep the rows.
func TestOpen_AddsMissingTable(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")
	record(t, path, events.Decision{Action: events.ActionAllow})

	raw := openRaw(t, path)
	_, err := raw.ExecContext(t.Context(), `DROP TABLE tool_calls`)
	require.NoError(t, err)

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, db.RecordToolCall(t.Context(), events.ToolCall{Result: events.ResultSuccess}))
	require.NoError(t, db.Close())

	for _, table := range []string{"decisions", "tool_calls"} {
		var count int

		require.NoError(t, raw.QueryRowContext(t.Context(), `SELECT count(*) FROM `+table).Scan(&count))
		assert.Equal(t, 1, count, table)
	}
}

func TestOpen_PrivateWAL(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, db.Close())
	})

	require.NoError(t, db.RecordDecision(t.Context(), events.Decision{Action: events.ActionAllow}))

	// SQLite creates the -wal and -shm files only in WAL mode.
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), file)
	}

	var mode string

	require.NoError(t, openRaw(t, path).QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode))
	assert.Equal(t, "wal", mode)
}

func TestRecordDecision_Locked(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")
	record(t, path, events.Decision{Action: events.ActionAllow})
	lock(t, path)

	start := time.Now()

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err, "a lock does not stop the open of a database that has its schema")

	err = db.RecordDecision(t.Context(), events.Decision{Action: events.ActionDeny})
	elapsed := time.Since(start)

	require.ErrorContains(t, err, "database is locked")

	err = db.RecordToolCall(t.Context(), events.ToolCall{Result: events.ResultSuccess})
	require.ErrorContains(t, err, "database is locked")
	require.NoError(t, db.Close())

	// The upper bound leaves room for a slow machine, and it is far
	// below the busy timeout of the state database.
	assert.GreaterOrEqual(t, elapsed, 200*time.Millisecond)
	assert.Less(t, elapsed, 5*time.Second)
}

func TestOpen_Unopenable(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		// setup returns the path of the database.
		setup func(t *testing.T, dir string) string
		err   string
	}{
		"parent is a file": {
			setup: func(t *testing.T, dir string) string {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))

				return filepath.Join(dir, "file", "events.db")
			},
			err: "creating event database directory",
		},
		"path is a directory": {
			setup: func(_ *testing.T, dir string) string { return dir },
			err:   "creating event schema",
		},
		"file is not a database": {
			setup: func(t *testing.T, dir string) string {
				t.Helper()

				path := filepath.Join(dir, "events.db")
				require.NoError(t, os.WriteFile(path, []byte("this text is not a SQLite database"), 0o600))

				return path
			},
			err: "creating event schema",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := events.Open(t.Context(), tc.setup(t, t.TempDir()))
			require.ErrorContains(t, err, tc.err)
		})
	}
}

// The prune of the session state must not reach a row of the event
// database, however old the row is.
func TestPruneStaleKeepsDecisions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "events.db")
	record(t, path, events.Decision{Action: events.ActionAllow})

	raw := openRaw(t, path)
	_, err := raw.ExecContext(t.Context(), `UPDATE decisions SET created_at = '2020-01-01T00:00:00.000Z'`)
	require.NoError(t, err)

	store, err := state.Open(t.Context(), filepath.Join(dir, "state.db"))
	require.NoError(t, err)
	require.NoError(t, store.PruneStale(t.Context()))
	require.NoError(t, store.Close())

	var count int

	require.NoError(t, raw.QueryRowContext(t.Context(), `SELECT count(*) FROM decisions`).Scan(&count))
	assert.Equal(t, 1, count)
}
