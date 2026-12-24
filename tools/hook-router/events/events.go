package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// schema creates the tables. The statements do not take the write lock
// when the tables exist.
//
// Each created_at is a UTC time in the format of the timestamps in the
// transcripts of Claude Code, such as 2026-01-31T14:05:09.123Z.
const schema = `
CREATE TABLE IF NOT EXISTS decisions (
    id          INTEGER PRIMARY KEY,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    session_id  TEXT NOT NULL,
    agent_id    TEXT NOT NULL,
    tool_use_id TEXT NOT NULL,
    tool        TEXT NOT NULL,
    rule        TEXT NOT NULL,
    pattern     TEXT NOT NULL,
    action      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tool_calls (
    id          INTEGER PRIMARY KEY,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    session_id  TEXT NOT NULL,
    agent_id    TEXT NOT NULL,
    tool_use_id TEXT NOT NULL,
    tool        TEXT NOT NULL,
    duration_ms INTEGER,
    result      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
    id                      INTEGER PRIMARY KEY,
    created_at              TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    session_id              TEXT NOT NULL,
    agent_id                TEXT NOT NULL,
    tool_use_id             TEXT NOT NULL,
    event                   TEXT NOT NULL,
    route                   TEXT NOT NULL,
    tool                    TEXT NOT NULL,
    decision_id             INTEGER REFERENCES decisions (id),
    wall_us                 INTEGER NOT NULL,
    user_us                 INTEGER NOT NULL,
    system_us               INTEGER NOT NULL,
    peak_rss_bytes          INTEGER NOT NULL,
    children_user_us        INTEGER NOT NULL,
    children_system_us      INTEGER NOT NULL,
    children_peak_rss_bytes INTEGER NOT NULL
)`

// busyTimeoutMs is the time in milliseconds that a statement waits for
// the lock of another process. A tool call waits for the write of its
// decision, so the time is short.
const busyTimeoutMs = 250

// Action is what a [Decision] does with its tool call.
type Action string

const (
	// ActionDeny blocks the call.
	ActionDeny Action = "deny"

	// ActionAsk forces a permission prompt.
	ActionAsk Action = "ask"

	// ActionAllow runs the call without a permission prompt.
	ActionAllow Action = "allow"
)

// Decision is one decision on a tool call.
//
// AgentID is empty for a call of the main conversation. ToolUseID is
// empty for a decision on a PermissionRequest event, because its
// payload does not carry the ID.
//
// Rule names the check that decided the call, such as "command-deny".
// Pattern tells apart the entries of a check that reads a list, such as
// "gh api" for a command rule. It is empty for every other check.
type Decision struct {
	SessionID string
	AgentID   string
	ToolUseID string
	Tool      string
	Rule      string
	Pattern   string
	Action    Action
}

// Result tells how a [ToolCall] ended.
type Result string

const (
	// ResultSuccess is the result of a call that returned normally.
	ResultSuccess Result = "success"

	// ResultFailure is the result of a call that ended in an error,
	// such as a Bash command with a nonzero exit code.
	ResultFailure Result = "failure"
)

// ToolCall is one finished tool call.
//
// AgentID is empty for a call of the main conversation. DurationMS is
// the run time of the call in milliseconds. It is nil when Claude Code
// did not report the run time, and the row then holds NULL.
type ToolCall struct {
	DurationMS *int64
	SessionID  string
	AgentID    string
	ToolUseID  string
	Tool       string
	Result     Result
}

// Usage is the CPU time and the peak resident memory of the processes
// that a [Run] measured.
type Usage struct {
	User         time.Duration
	System       time.Duration
	PeakRSSBytes int64
}

// Run is one run of hook-router, which handles one hook event.
//
// Event and Route are the values of the --event and --tool flags. Tool
// is the tool name of the payload. Claude Code starts a run for each hook
// entry that fires for one event of one tool. Route tells apart only the
// entries with different --tool values. SessionID, AgentID, ToolUseID,
// and Tool are empty when the payload leaves them out.
//
// DecisionID is the ID that [DB.RecordDecision] returned in this run. It
// is nil when the run did not record a decision, and the row then holds
// NULL.
//
// Self is the usage of hook-router. Children is the usage of the
// programs that it ran, such as git and the formatters, and its peak is
// the peak of the largest one.
//
// The row holds each time in whole microseconds.
type Run struct {
	DecisionID *int64
	SessionID  string
	AgentID    string
	ToolUseID  string
	Event      string
	Route      string
	Tool       string
	Self       Usage
	Children   Usage
	Wall       time.Duration
}

// DB is the event database. Create one with [Open].
type DB struct {
	db *sql.DB
}

// Open opens the event database at path. It creates the file, its
// directory, and the schema when they do not exist. Only the user can
// read the file that it creates.
func Open(ctx context.Context, path string) (*DB, error) {
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, fmt.Errorf("creating event database directory: %w", err)
	}

	err = createPrivate(path)
	if err != nil {
		return nil, err
	}

	// busy_timeout belongs to a connection, so the DSN sets it for each
	// connection that the pool opens.
	dsn := fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)",
		path, busyTimeoutMs,
	)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening event database: %w", err)
	}

	db.SetMaxOpenConns(1)

	_, err = db.ExecContext(ctx, schema)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("creating event schema: %w", err), db.Close())
	}

	return &DB{db: db}, nil
}

// createPrivate creates an empty file at path that only the user can
// read and write. It leaves an existing file alone. SQLite gives its
// -wal and -shm files the mode of the database file.
func createPrivate(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("creating event database: %w", err)
	}

	err = f.Close()
	if err != nil {
		return fmt.Errorf("closing new event database: %w", err)
	}

	return nil
}

// RecordDecision appends a row for dec and returns the ID of the row. It
// returns an error when another process holds the write lock for longer
// than the busy timeout.
func (d *DB) RecordDecision(ctx context.Context, dec Decision) (int64, error) {
	res, err := d.db.ExecContext(ctx,
		`INSERT INTO decisions (session_id, agent_id, tool_use_id, tool, rule, pattern, action)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		dec.SessionID, dec.AgentID, dec.ToolUseID, dec.Tool, dec.Rule, dec.Pattern, string(dec.Action))
	if err != nil {
		return 0, fmt.Errorf("recording decision: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("reading decision ID: %w", err)
	}

	return id, nil
}

// RecordToolCall appends a row for call. It returns an error when
// another process holds the write lock for longer than the busy
// timeout.
func (d *DB) RecordToolCall(ctx context.Context, call ToolCall) error {
	_, err := d.db.ExecContext(ctx,
		`INSERT INTO tool_calls (session_id, agent_id, tool_use_id, tool, duration_ms, result)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		call.SessionID, call.AgentID, call.ToolUseID, call.Tool, call.DurationMS, string(call.Result))
	if err != nil {
		return fmt.Errorf("recording tool call: %w", err)
	}

	return nil
}

// RecordRun appends a row for run. It returns an error when another
// process holds the write lock for longer than the busy timeout.
func (d *DB) RecordRun(ctx context.Context, run Run) error {
	_, err := d.db.ExecContext(ctx,
		`INSERT INTO runs (session_id, agent_id, tool_use_id, event, route, tool, decision_id,
			wall_us, user_us, system_us, peak_rss_bytes,
			children_user_us, children_system_us, children_peak_rss_bytes)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.SessionID, run.AgentID, run.ToolUseID, run.Event, run.Route, run.Tool, run.DecisionID,
		run.Wall.Microseconds(),
		run.Self.User.Microseconds(), run.Self.System.Microseconds(), run.Self.PeakRSSBytes,
		run.Children.User.Microseconds(), run.Children.System.Microseconds(), run.Children.PeakRSSBytes)
	if err != nil {
		return fmt.Errorf("recording run: %w", err)
	}

	return nil
}

// Close releases the database connection.
func (d *DB) Close() error {
	err := d.db.Close()
	if err != nil {
		return fmt.Errorf("closing event database: %w", err)
	}

	return nil
}
