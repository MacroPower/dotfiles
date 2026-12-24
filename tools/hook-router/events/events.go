package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// schema creates the decisions table. The statement does not take the
// write lock when the table exists.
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
)`

// busyTimeoutMs is the time in milliseconds that a statement waits for
// the lock of another process. A tool call waits for the write, so the
// time is short.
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

// RecordDecision appends a row for dec. It returns an error when another
// process holds the write lock for longer than the busy timeout.
func (d *DB) RecordDecision(ctx context.Context, dec Decision) error {
	_, err := d.db.ExecContext(ctx,
		`INSERT INTO decisions (session_id, agent_id, tool_use_id, tool, rule, pattern, action)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		dec.SessionID, dec.AgentID, dec.ToolUseID, dec.Tool, dec.Rule, dec.Pattern, string(dec.Action))
	if err != nil {
		return fmt.Errorf("recording decision: %w", err)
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
