package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/transcript"
)

const schema = `
CREATE TABLE IF NOT EXISTS files (
    path   TEXT PRIMARY KEY,
    offset INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS tool_calls (
    tool_use_id            TEXT PRIMARY KEY,
    session_id             TEXT NOT NULL,
    project                TEXT NOT NULL,
    agent_id               TEXT,
    subagent               INTEGER NOT NULL GENERATED ALWAYS AS (agent_id IS NOT NULL) VIRTUAL,
    started_at             TEXT NOT NULL,
    tool                   TEXT NOT NULL,
    input                  TEXT NOT NULL,
    seconds                REAL,
    is_error               INTEGER,
    error                  TEXT,
    denial_kind            TEXT,
    permission_decision    TEXT,
    permission_source      TEXT,
    permission_reason_type TEXT,
    result_chars           INTEGER
) STRICT;

CREATE TABLE IF NOT EXISTS prompts (
    uuid       TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    project    TEXT NOT NULL,
    timestamp  TEXT NOT NULL,
    prompt     TEXT NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS turns (
    uuid        TEXT PRIMARY KEY,
    session_id  TEXT NOT NULL,
    project     TEXT NOT NULL,
    timestamp   TEXT NOT NULL,
    duration_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS hooks (
    uuid        TEXT NOT NULL,
    idx         INTEGER NOT NULL,
    session_id  TEXT NOT NULL,
    project     TEXT NOT NULL,
    agent_id    TEXT,
    timestamp   TEXT NOT NULL,
    event       TEXT NOT NULL,
    name        TEXT NOT NULL,
    command     TEXT NOT NULL,
    tool_use_id TEXT,
    duration_ms INTEGER NOT NULL,
    PRIMARY KEY (uuid, idx)
) STRICT;
`

const (
	insertCall = `
INSERT INTO tool_calls (tool_use_id, session_id, project, agent_id, started_at, tool, input)
VALUES (?, ?, ?, nullif(?, ''), ?, ?, ?) ON CONFLICT DO NOTHING`

	// The transcript of a forked subagent holds copies of the calls of its
	// parent, and the result of a copy can differ from the real one. So a
	// result counts only for a call of the same agent. The transcript of a
	// forked session has no agent ID to tell its copies apart, so the
	// first result of a call wins.
	updateResult = `
UPDATE tool_calls SET
    seconds = round(unixepoch(?, 'subsec') - unixepoch(started_at, 'subsec'), 3),
    is_error = ?,
    error = nullif(?, ''),
    denial_kind = nullif(?, ''),
    permission_decision = nullif(?, ''),
    permission_source = nullif(?, ''),
    permission_reason_type = nullif(?, '')
WHERE tool_use_id = ? AND agent_id IS nullif(?, '') AND is_error IS NULL`

	// A row that a run wrote before the column existed holds a result
	// without its size, so the size does not depend on is_error.
	updateSize = `
UPDATE tool_calls SET result_chars = ?
WHERE tool_use_id = ? AND agent_id IS nullif(?, '') AND result_chars IS NULL`

	hasSize = `
SELECT count(*) FROM pragma_table_info('tool_calls') WHERE name = 'result_chars'`

	// Without the read positions, the next run reads every transcript
	// again and fills in the sizes.
	addSize = `
ALTER TABLE tool_calls ADD COLUMN result_chars INTEGER;
DELETE FROM files;`

	insertPrompt = `
INSERT INTO prompts (uuid, session_id, project, timestamp, prompt)
VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`

	insertTurn = `
INSERT INTO turns (uuid, session_id, project, timestamp, duration_ms)
VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`

	insertHook = `
INSERT INTO hooks (uuid, idx, session_id, project, agent_id, timestamp, event, name, command, tool_use_id, duration_ms)
VALUES (?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?, nullif(?, ''), ?) ON CONFLICT DO NOTHING`

	upsertOffset = `
INSERT INTO files (path, offset) VALUES (?, ?)
ON CONFLICT (path) DO UPDATE SET offset = excluded.offset`
)

// Store is an open audit database.
type Store struct {
	db *sql.DB
}

// Batch is a set of records and the read positions that they bring the
// transcripts to.
type Batch struct {
	// Offsets maps the path of each transcript to the number of bytes
	// that were read.
	Offsets map[string]int64

	Records transcript.Records
}

// Open opens the database at path. It creates the database and its
// parent directory when they do not exist, and it gives only the owner
// access to the file.
func Open(ctx context.Context, path string) (*Store, error) {
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err != nil {
		return nil, fmt.Errorf("creating the database directory: %w", err)
	}

	// SQLite creates a database with the default mode of the process, so
	// the file has to exist before SQLite opens it. SQLite gives the WAL
	// files the mode of the database.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("creating the database: %w", err)
	}

	// The mode above does not change a file that exists.
	err = errors.Join(f.Chmod(0o600), f.Close())
	if err != nil {
		return nil, fmt.Errorf("restricting the database to its owner: %w", err)
	}

	// Without the escapes, SQLite ends the path at a question mark or a
	// number sign and decodes percent signs.
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+
		"?_txlock=immediate&_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, fmt.Errorf("opening the database: %w", err)
	}

	_, err = db.ExecContext(ctx, schema)
	if err != nil {
		//nolint:errcheck // The schema error is the one to report.
		_ = db.Close()

		return nil, fmt.Errorf("creating the schema: %w", err)
	}

	err = migrate(ctx, db)
	if err != nil {
		//nolint:errcheck // The migration error is the one to report.
		_ = db.Close()

		return nil, err
	}

	return &Store{db: db}, nil
}

// migrate adds the column result_chars to a database that lacks it.
func migrate(ctx context.Context, db *sql.DB) error {
	// The transaction takes the write lock first, so that two runs cannot
	// both add the column.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning the migration: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Rollback does nothing after a commit.

	var columns int

	err = tx.QueryRowContext(ctx, hasSize).Scan(&columns)
	if err != nil {
		return fmt.Errorf("reading the columns: %w", err)
	}

	if columns > 0 {
		return nil
	}

	_, err = tx.ExecContext(ctx, addSize)
	if err != nil {
		return fmt.Errorf("adding a column: %w", err)
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("committing the migration: %w", err)
	}

	return nil
}

// Close closes the database.
func (s *Store) Close() error {
	err := s.db.Close()
	if err != nil {
		return fmt.Errorf("closing the database: %w", err)
	}

	return nil
}

// Offsets returns the number of bytes that earlier batches read of each
// transcript, by path.
func (s *Store) Offsets(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, offset FROM files`)
	if err != nil {
		return nil, fmt.Errorf("reading offsets: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports the read errors.

	offsets := map[string]int64{}

	for rows.Next() {
		var (
			path   string
			offset int64
		)

		err := rows.Scan(&path, &offset)
		if err != nil {
			return nil, fmt.Errorf("reading offsets: %w", err)
		}

		offsets[path] = offset
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("reading offsets: %w", err)
	}

	return offsets, nil
}

// Write commits b in one transaction. The first copy of a record wins,
// so write the records of a parent before the records of its forks.
func (s *Store) Write(ctx context.Context, b *Batch) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning a batch: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Rollback does nothing after a commit.

	err = writeBatch(ctx, tx, b)
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("committing a batch: %w", err)
	}

	return nil
}

func writeBatch(ctx context.Context, tx *sql.Tx, b *Batch) error {
	err := execAll(ctx, tx, insertCall, b.Records.Calls, func(c *transcript.Call) []any {
		return []any{c.ToolUseID, c.SessionID, c.Project, c.AgentID, c.Timestamp, c.Tool, c.Input}
	})
	if err != nil {
		return fmt.Errorf("writing tool calls: %w", err)
	}

	err = execAll(ctx, tx, updateResult, b.Records.Results, func(r *transcript.Result) []any {
		return []any{
			r.Timestamp, r.IsError, r.Error, r.DenialKind,
			r.Permission.Decision, r.Permission.Source, r.Permission.ReasonType,
			r.ToolUseID, r.AgentID,
		}
	})
	if err != nil {
		return fmt.Errorf("writing tool results: %w", err)
	}

	err = execAll(ctx, tx, updateSize, b.Records.Results, func(r *transcript.Result) []any {
		return []any{r.Chars, r.ToolUseID, r.AgentID}
	})
	if err != nil {
		return fmt.Errorf("writing the sizes of tool results: %w", err)
	}

	err = execAll(ctx, tx, insertPrompt, b.Records.Prompts, func(p *transcript.Prompt) []any {
		return []any{p.UUID, p.SessionID, p.Project, p.Timestamp, p.Text}
	})
	if err != nil {
		return fmt.Errorf("writing prompts: %w", err)
	}

	err = execAll(ctx, tx, insertTurn, b.Records.Turns, func(t *transcript.Turn) []any {
		return []any{t.UUID, t.SessionID, t.Project, t.Timestamp, t.DurationMS}
	})
	if err != nil {
		return fmt.Errorf("writing turns: %w", err)
	}

	err = execAll(ctx, tx, insertHook, b.Records.Hooks, func(h *transcript.Hook) []any {
		return []any{
			h.UUID, h.Index, h.SessionID, h.Project, h.AgentID, h.Timestamp,
			h.Event, h.Name, h.Command, h.ToolUseID, h.DurationMS,
		}
	})
	if err != nil {
		return fmt.Errorf("writing hooks: %w", err)
	}

	for path, offset := range b.Offsets {
		_, err = tx.ExecContext(ctx, upsertOffset, path, offset)
		if err != nil {
			return fmt.Errorf("writing offsets: %w", err)
		}
	}

	return nil
}

// execAll runs query one time for each record, with the arguments that
// args returns.
func execAll[T any](ctx context.Context, tx *sql.Tx, query string, records []T, args func(*T) []any) error {
	if len(records) == 0 {
		return nil
	}

	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("preparing: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // The transaction reports the write errors.

	for i := range records {
		_, err = stmt.ExecContext(ctx, args(&records[i])...)
		if err != nil {
			return fmt.Errorf("executing: %w", err)
		}
	}

	return nil
}
