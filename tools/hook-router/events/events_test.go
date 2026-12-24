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

	_, err = db.RecordDecision(t.Context(), d)
	require.NoError(t, err)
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

func TestRecordRun(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)

	// The second decision has an ID that differs from the ID of the run.
	_, err = db.RecordDecision(t.Context(), events.Decision{Rule: "other", Action: events.ActionAllow})
	require.NoError(t, err)

	id, err := db.RecordDecision(t.Context(), events.Decision{Rule: "command-deny", Action: events.ActionDeny})
	require.NoError(t, err)

	before := time.Now().Add(-time.Second)

	require.NoError(t, db.RecordRun(t.Context(), events.Run{
		SessionID:  "s1",
		AgentID:    "a1",
		ToolUseID:  "toolu_1",
		Event:      "PreToolUse",
		Route:      "MCP",
		Tool:       "mcp__x__y",
		DecisionID: &id,
		Wall:       2*time.Second + 1500*time.Nanosecond,
		Self:       events.Usage{User: 2 * time.Millisecond, System: 3 * time.Millisecond, PeakRSSBytes: 4},
		Children:   events.Usage{User: 5 * time.Millisecond, System: 6 * time.Millisecond, PeakRSSBytes: 7},
	}))
	require.NoError(t, db.RecordRun(t.Context(), events.Run{Event: "Stop"}))
	require.NoError(t, db.Close())

	type row struct {
		rule                    *string
		text                    [6]string
		wall, user, system, rss int64
		childUser, childSystem  int64
		childRSS                int64
	}

	rows, err := openRaw(t, path).QueryContext(t.Context(), `
		SELECT r.created_at, r.session_id, r.agent_id, r.tool_use_id, r.event, r.route, r.tool, d.rule,
			r.wall_us, r.user_us, r.system_us, r.peak_rss_bytes,
			r.children_user_us, r.children_system_us, r.children_peak_rss_bytes
		FROM runs r LEFT JOIN decisions d ON d.id = r.decision_id ORDER BY r.id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []row

	for rows.Next() {
		var (
			r         row
			createdAt string
		)

		require.NoError(t, rows.Scan(
			&createdAt, &r.text[0], &r.text[1], &r.text[2], &r.text[3], &r.text[4], &r.text[5], &r.rule,
			&r.wall, &r.user, &r.system, &r.rss, &r.childUser, &r.childSystem, &r.childRSS,
		))

		created, err := time.Parse(time.RFC3339, createdAt)
		require.NoError(t, err)
		assert.WithinRange(t, created, before, time.Now().Add(time.Second))

		got = append(got, r)
	}

	require.NoError(t, rows.Err())

	rule := "command-deny"

	assert.Equal(t, []row{
		{
			rule: &rule,
			text: [6]string{"s1", "a1", "toolu_1", "PreToolUse", "MCP", "mcp__x__y"},
			wall: 2_000_001, user: 2000, system: 3000, rss: 4,
			childUser: 5000, childSystem: 6000, childRSS: 7,
		},
		{text: [6]string{3: "Stop"}},
	}, got)
}

// A database that an earlier hook-router created has only the decisions
// table. Open must add the other tables and keep the rows.
func TestOpen_AddsMissingTables(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")
	record(t, path, events.Decision{Action: events.ActionAllow})

	raw := openRaw(t, path)
	_, err := raw.ExecContext(t.Context(), `DROP TABLE tool_calls; DROP TABLE runs`)
	require.NoError(t, err)

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, db.RecordToolCall(t.Context(), events.ToolCall{Result: events.ResultSuccess}))
	require.NoError(t, db.RecordRun(t.Context(), events.Run{}))
	require.NoError(t, db.Close())

	for _, table := range []string{"decisions", "tool_calls", "runs"} {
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

	_, err = db.RecordDecision(t.Context(), events.Decision{Action: events.ActionAllow})
	require.NoError(t, err)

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

	_, err = db.RecordDecision(t.Context(), events.Decision{Action: events.ActionDeny})
	elapsed := time.Since(start)

	require.ErrorContains(t, err, "database is locked")

	err = db.RecordToolCall(t.Context(), events.ToolCall{Result: events.ResultSuccess})
	require.ErrorContains(t, err, "database is locked")

	err = db.RecordRun(t.Context(), events.Run{})
	require.ErrorContains(t, err, "database is locked")
	require.NoError(t, db.Close())

	// SQLite waits in a series of sleeps. The Go runtime can end a sleep
	// early, because it sends SIGURG to its own threads. The lower bound
	// therefore checks only that the write waited. The upper bound leaves
	// room for a slow machine, and it is far below the busy timeout of
	// the state database.
	assert.GreaterOrEqual(t, elapsed, 50*time.Millisecond)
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
