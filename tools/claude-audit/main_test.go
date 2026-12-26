package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/store"
)

const mainTranscript = "-repo/s1.jsonl"

// These functions return the lines of a transcript. The argument second
// gives the time of a line as the seconds after 10:00:00.

func callLine(agent, tool, id string, second float64) string {
	return fmt.Sprintf(
		`{"type":"assistant","uuid":"call-%s","sessionId":"s1","agentId":%q,"timestamp":%q,`+
			`"message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":{"n":1}}]}}`+"\n",
		id, agent, timestamp(second), id, tool,
	)
}

// resultLine returns the line of the result of the call t1.
func resultLine(agent, text string, second float64) string {
	return fmt.Sprintf(
		`{"type":"user","uuid":"result-t1","sessionId":"s1","agentId":%q,"timestamp":%q,`+
			`"toolDenialKind":"user-rejected",`+
			`"permissionDecision":{"decision":"reject","source":"hook","reasonType":"hook"},`+
			`"message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":%q}]}}`+"\n",
		agent, timestamp(second), text,
	)
}

func promptLine(uuid, text string) string {
	return fmt.Sprintf(
		`{"type":"user","uuid":%q,"sessionId":"s1","timestamp":%q,"origin":{"kind":"human"},`+
			`"message":{"content":%q}}`+"\n",
		uuid, timestamp(0), text,
	)
}

func turnLine(uuid string) string {
	return fmt.Sprintf(
		`{"type":"system","subtype":"turn_duration","uuid":%q,"sessionId":"s1","timestamp":%q,"durationMs":1500}`+"\n",
		uuid, timestamp(0),
	)
}

// hookLine returns the line of the hook run h1.
func hookLine(agent string) string {
	return fmt.Sprintf(
		`{"type":"attachment","uuid":"h1","sessionId":"s1","agentId":%q,"timestamp":%q,"attachment":{"type":"hook_success",`+
			`"hookEvent":"PreToolUse","hookName":"PreToolUse:Bash","command":"check","toolUseID":"t1","durationMs":42}}`+"\n",
		agent,
		timestamp(0),
	)
}

func timestamp(second float64) string {
	return fmt.Sprintf("2026-12-01T10:00:%06.3fZ", second)
}

// fixture is a projects directory and the database that the runs of a
// test load it into.
type fixture struct {
	projects string
	db       string
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	dir := t.TempDir()

	return fixture{
		projects: filepath.Join(dir, "projects"),
		db:       filepath.Join(dir, "state", "audit.db"),
	}
}

// append adds lines to the transcript at path, relative to the projects
// directory.
func (f fixture) append(t *testing.T, path string, lines ...string) {
	t.Helper()

	path = filepath.Join(f.projects, path)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)

	_, err = file.WriteString(strings.Join(lines, ""))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// load runs the command and returns the number of lines that it read
// and the number of them that it skipped.
func (f fixture) load(t *testing.T) stats {
	t.Helper()

	st, err := store.Open(t.Context(), f.db)
	require.NoError(t, err)

	got, err := load(t.Context(), st, f.projects)
	require.NoError(t, err)
	require.NoError(t, st.Close())

	return got
}

// query returns the rows of a query, with the columns of each row
// joined by a vertical bar.
func (f fixture) query(t *testing.T, query string) []string {
	t.Helper()

	return queryDB(t, f.db, query)
}

// exec runs a statement on the database.
func (f fixture) exec(t *testing.T, statement string) {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+f.db)
	require.NoError(t, err)

	_, err = db.ExecContext(t.Context(), statement)
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func queryDB(t *testing.T, path, query string) []string {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	defer func() { require.NoError(t, db.Close()) }()

	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err)

	defer func() { require.NoError(t, rows.Close()) }()

	columns, err := rows.Columns()
	require.NoError(t, err)

	var got []string

	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))

		for i := range values {
			targets[i] = &values[i]
		}

		require.NoError(t, rows.Scan(targets...))

		texts := make([]string, len(columns))
		for i, value := range values {
			texts[i] = fmt.Sprint(value)
		}

		got = append(got, strings.Join(texts, "|"))
	}

	require.NoError(t, rows.Err())

	return got
}

const allCalls = `SELECT * FROM tool_calls ORDER BY tool_use_id`

func TestLoadTables(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.append(t, mainTranscript,
		promptLine("p1", "fix it"),
		callLine("", "Bash", "t1", 1),
		hookLine(""),
		resultLine("", "no", 13.25),
		turnLine("d1"),
	)
	f.append(t, "-repo/s1/subagents/agent-a1.jsonl", callLine("a1", "Read", "t2", 2))
	f.append(t, "-repo/s1/subagents/workflows/w1/agent-a2.jsonl", callLine("a2", "Read", "t3", 3))
	f.append(t, "-repo/s1/tool-results/notes.txt", "not a transcript\n")

	assert.Equal(t, stats{files: 3, lines: 7}, f.load(t))

	assert.Equal(t, []string{
		`t1|s1|-repo|<nil>|0|2026-12-01T10:00:01.000Z|Bash|{"n":1}|12.25|1|no|user-rejected|reject|hook|hook|2`,
		`t2|s1|-repo|a1|1|2026-12-01T10:00:02.000Z|Read|{"n":1}|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>`,
		`t3|s1|-repo|a2|1|2026-12-01T10:00:03.000Z|Read|{"n":1}|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>`,
	}, f.query(t, allCalls))
	assert.Equal(t,
		[]string{"p1|s1|-repo|2026-12-01T10:00:00.000Z|fix it"},
		f.query(t, `SELECT * FROM prompts`),
	)
	assert.Equal(t,
		[]string{"d1|s1|-repo|2026-12-01T10:00:00.000Z|1500"},
		f.query(t, `SELECT * FROM turns`),
	)
	assert.Equal(t,
		[]string{"h1|0|s1|-repo|<nil>|2026-12-01T10:00:00.000Z|PreToolUse|PreToolUse:Bash|check|t1|42"},
		f.query(t, `SELECT * FROM hooks`),
	)
}

func TestLoadReadsOnlyNewLines(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.append(t, mainTranscript, callLine("", "Bash", "t1", 1))
	assert.Equal(t, stats{files: 1, lines: 1}, f.load(t))
	assert.Equal(t, stats{}, f.load(t))

	// The second run pairs the result with the call of the first run.
	f.append(t, mainTranscript, resultLine("", "no", 3))
	assert.Equal(t, stats{files: 1, lines: 1}, f.load(t))
	assert.Equal(t, []string{"t1|2|1|no"}, f.query(t, `SELECT tool_use_id, seconds, is_error, error FROM tool_calls`))
}

// TestLoadAddsSizes loads into a database without the column
// result_chars. The run fills in the size of a call that an earlier run
// loaded, and it keeps the row of a transcript that no longer exists.
func TestLoadAddsSizes(t *testing.T) {
	t.Parallel()

	const deleted = "-repo/s2.jsonl"

	f := newFixture(t)
	f.append(t, mainTranscript, callLine("", "Bash", "t1", 1), resultLine("", "no", 3))
	f.append(t, deleted, callLine("", "Bash", "t2", 1))
	f.load(t)
	f.exec(t, `ALTER TABLE tool_calls DROP COLUMN result_chars`)
	require.NoError(t, os.Remove(filepath.Join(f.projects, deleted)))

	const sizes = `SELECT tool_use_id, seconds, result_chars FROM tool_calls ORDER BY 1`

	assert.Equal(t, stats{files: 1, lines: 2}, f.load(t))
	assert.Equal(t, []string{"t1|2|2", "t2|<nil>|<nil>"}, f.query(t, sizes))

	// Later runs read only new lines again.
	assert.Equal(t, stats{}, f.load(t))
}

func TestLoadUnfinishedLine(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	line := callLine("", "Bash", "t1", 1)
	f.append(t, mainTranscript, promptLine("p1", "fix it"), line[:20])
	assert.Equal(t, stats{files: 1, lines: 1}, f.load(t))

	f.append(t, mainTranscript, line[20:])
	assert.Equal(t, stats{files: 1, lines: 1}, f.load(t))
	assert.Equal(t, []string{"t1"}, f.query(t, `SELECT tool_use_id FROM tool_calls`))
}

func TestLoadSkipsInvalidLines(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.append(t, mainTranscript,
		callLine("", "Bash", "t1", 1), "{\"type\":\"assis\n", "\n", callLine("", "Bash", "t2", 2),
	)

	assert.Equal(t, stats{files: 1, lines: 3, skipped: 1}, f.load(t))
	assert.Equal(t, []string{"t1", "t2"}, f.query(t, `SELECT tool_use_id FROM tool_calls ORDER BY 1`))
}

// TestLoadRewrittenTranscript replaces a transcript with a shorter file
// and with a longer one. The rows of the first run remain, and the
// lines that both files hold do not add rows.
func TestLoadRewrittenTranscript(t *testing.T) {
	t.Parallel()

	first := []string{
		promptLine("p1", "one"),
		callLine("", "Bash", "t1", 1),
		resultLine("", "no", 2),
		hookLine(""),
		turnLine("d1"),
	}

	tests := map[string]struct {
		after []string
		want  stats
	}{
		"shorter": {
			after: []string{promptLine("p1", "one"), promptLine("p2", "two")},
			want:  stats{files: 1, lines: 2},
		},
		"longer": {
			after: append([]string{promptLine("p2", strings.Repeat("two", 100))}, first...),
			want:  stats{files: 1, lines: 6},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.append(t, mainTranscript, first...)
			f.load(t)
			require.NoError(t, os.Remove(filepath.Join(f.projects, mainTranscript)))
			f.append(t, mainTranscript, tc.after...)

			assert.Equal(t, tc.want, f.load(t))
			assert.Equal(t, []string{"p1", "p2"}, f.query(t, `SELECT uuid FROM prompts ORDER BY 1`))
			assert.Equal(t, []string{"t1|1"}, f.query(t, `SELECT tool_use_id, seconds FROM tool_calls`))
			assert.Equal(t, []string{"h1"}, f.query(t, `SELECT uuid FROM hooks`))
			assert.Equal(t, []string{"d1"}, f.query(t, `SELECT uuid FROM turns`))
		})
	}
}

// TestLoadForkedSubagent loads a parent together with a fork that holds
// copies of the lines of the parent under its own agent ID, and with
// another result. The path of each fork sorts before the path of its
// parent.
func TestLoadForkedSubagent(t *testing.T) {
	t.Parallel()

	const dir = "-repo/s1/subagents/"

	original := func(agent string) []string {
		return []string{callLine(agent, "Agent", "t1", 1), hookLine(agent), resultLine(agent, "real", 9)}
	}
	fork := func(agent string) []string {
		return []string{callLine(agent, "Agent", "t1", 1), hookLine(agent), resultLine(agent, "a copy", 2)}
	}

	tests := map[string]struct {
		files map[string][]string
		agent string
	}{
		"fork of the main conversation": {
			files: map[string][]string{
				mainTranscript:             original(""),
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":1}`},
			},
			agent: "<nil>",
		},
		"fork without metadata": {
			files: map[string][]string{
				mainTranscript:         original(""),
				dir + "agent-a1.jsonl": fork("a1"),
			},
			agent: "<nil>",
		},
		"fork of a subagent": {
			files: map[string][]string{
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":2}`},
				dir + "agent-a2.jsonl":     original("a2"),
				dir + "agent-a2.meta.json": {`{"spawnDepth":1}`},
			},
			agent: "a2",
		},
		"fork of a teammate": {
			files: map[string][]string{
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":1}`},
				dir + "agent-a2.jsonl":     original("a2"),
				dir + "agent-a2.meta.json": {`{"spawnDepth":0}`},
			},
			agent: "a2",
		},
		"fork of a nested subagent": {
			files: map[string][]string{
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":4}`},
				dir + "agent-a2.jsonl":     original("a2"),
				dir + "agent-a2.meta.json": {`{"spawnDepth":3}`},
			},
			agent: "a2",
		},
		"fork of a fork": {
			files: map[string][]string{
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":2}`},
				dir + "agent-a2.jsonl":     original("a2"),
				dir + "agent-a2.meta.json": {`{"isFork":true,"spawnDepth":1}`},
			},
			agent: "a2",
		},
		"parent with invalid metadata": {
			files: map[string][]string{
				dir + "agent-a1.jsonl":     fork("a1"),
				dir + "agent-a1.meta.json": {`{"isFork":true,"spawnDepth":2}`},
				dir + "agent-a2.jsonl":     original("a2"),
				dir + "agent-a2.meta.json": {`{"isFork":`},
			},
			agent: "a2",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			for path, lines := range tc.files {
				f.append(t, path, lines...)
			}

			f.load(t)

			assert.Equal(t,
				[]string{"t1|" + tc.agent + "|8|real|4"},
				f.query(t, `SELECT tool_use_id, agent_id, seconds, error, result_chars FROM tool_calls`),
			)
			assert.Equal(t,
				[]string{"h1|" + tc.agent},
				f.query(t, `SELECT uuid, agent_id FROM hooks`),
			)
		})
	}
}

// TestLoadForkedSubagentOpenCall loads a fork that already holds its own
// result of a call before the parent holds the real one. The row does
// not hold a result until a run reads the result of the parent.
func TestLoadForkedSubagentOpenCall(t *testing.T) {
	t.Parallel()

	const (
		fork  = "-repo/s1/subagents/agent-a1"
		calls = `SELECT tool_use_id, agent_id, seconds, is_error, error FROM tool_calls`
	)

	f := newFixture(t)
	f.append(t, mainTranscript, callLine("", "Agent", "t1", 1))
	f.append(t, fork+".jsonl", callLine("a1", "Agent", "t1", 1), resultLine("a1", "copy", 2))
	f.append(t, fork+".meta.json", `{"isFork":true,"spawnDepth":1}`)
	f.load(t)
	assert.Equal(t, []string{"t1|<nil>|<nil>|<nil>|<nil>"}, f.query(t, calls))

	f.append(t, mainTranscript, resultLine("", "real", 9))
	f.load(t)
	assert.Equal(t, []string{"t1|<nil>|8|1|real"}, f.query(t, calls))
}

// TestLoadForkedSession loads a main transcript, and then the transcript
// of a forked session that holds a copy of its call. The row keeps the
// values of the first transcript.
func TestLoadForkedSession(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		"call with another result": {callLine("", "Bash", "t1", 1), resultLine("", "copy", 30)},
		"call without a result":    {callLine("", "Bash", "t1", 1)},
	}

	for name, lines := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.append(t, mainTranscript, callLine("", "Bash", "t1", 1), resultLine("", "real", 5))
			f.load(t)

			for _, line := range lines {
				f.append(t, "-repo/s2.jsonl", strings.ReplaceAll(line, `"sessionId":"s1"`, `"sessionId":"s2"`))
			}

			assert.Equal(t, stats{files: 1, lines: len(lines)}, f.load(t))
			assert.Equal(t,
				[]string{"t1|s1|4|real"},
				f.query(t, `SELECT tool_use_id, session_id, seconds, error FROM tool_calls`),
			)
		})
	}
}

// TestLoadCommitsInBatches cancels a run before its last batch commits.
// The earlier batches remain in the database, and the next run
// continues after them.
func TestLoadCommitsInBatches(t *testing.T) {
	t.Parallel()

	const calls = batchSize*2 + 1

	f := newFixture(t)

	lines := make([]string, calls)
	for i := range lines {
		lines[i] = callLine("", "Bash", fmt.Sprintf("t%d", i), 1)
	}

	f.append(t, mainTranscript, lines...)

	st, err := store.Open(t.Context(), f.db)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	l := newLoader(st, nil)
	require.NoError(t, l.file(ctx, filepath.Join(f.projects, mainTranscript), "-repo"))
	cancel()
	require.ErrorIs(t, l.flush(ctx), context.Canceled)
	require.NoError(t, st.Close())

	count := `SELECT count(*) FROM tool_calls`
	assert.Equal(t, []string{fmt.Sprint(batchSize * 2)}, f.query(t, count))
	assert.Equal(t, stats{files: 1, lines: 1}, f.load(t))
	assert.Equal(t, []string{fmt.Sprint(calls)}, f.query(t, count))
}

// TestLoadCommitsFilesWithoutRecords reads as many transcripts as one
// batch holds. None of their lines gives a record, and the batch still
// commits.
func TestLoadCommitsFilesWithoutRecords(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	st, err := store.Open(t.Context(), f.db)
	require.NoError(t, err)

	l := newLoader(st, nil)

	for i := range batchSize {
		path := fmt.Sprintf("-repo/s%d.jsonl", i)
		f.append(t, path, "{\"type\":\"mode\"}\n")
		require.NoError(t, l.file(t.Context(), filepath.Join(f.projects, path), "-repo"))
	}

	require.NoError(t, st.Close())
	assert.Equal(t, []string{fmt.Sprint(batchSize)}, f.query(t, `SELECT count(*) FROM files`))
}

func TestRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")

	f := fixture{projects: filepath.Join(home, ".claude", "projects")}
	f.append(t, mainTranscript, callLine("", "Bash", "t1", 1), "broken\n")

	var stdout bytes.Buffer

	require.NoError(t, run(t.Context(), nil, &stdout))

	db := filepath.Join(home, ".local", "state", "claude-audit", "audit.db")
	assert.Equal(t,
		"Loaded 1 new lines of 1 transcripts into "+db+".\n"+
			"Skipped 1 lines that are not valid transcript JSON.\n",
		stdout.String(),
	)

	info, err := os.Stat(db)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode())

	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	require.NoError(t, run(t.Context(), nil, &stdout))
	assert.Equal(t,
		[]string{"t1"},
		queryDB(t, filepath.Join(state, "claude-audit", "audit.db"), `SELECT tool_use_id FROM tool_calls`),
	)
}

// TestRunRelativeProjects stores absolute paths, so that a run from
// another directory finds the read positions.
func TestRunRelativeProjects(t *testing.T) {
	f := newFixture(t)
	f.append(t, mainTranscript, callLine("", "Bash", "t1", 1))
	t.Chdir(filepath.Dir(f.projects))

	args := []string{"--projects", filepath.Base(f.projects), "--db", f.db}
	require.NoError(t, run(t.Context(), args, &bytes.Buffer{}))
	assert.Equal(t,
		[]string{filepath.Join(f.projects, mainTranscript)},
		f.query(t, `SELECT path FROM files`),
	)
}

func TestRunErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	db := filepath.Join(dir, "audit.db")

	err := run(t.Context(), []string{"--db", db, "extra"}, &bytes.Buffer{})
	require.ErrorIs(t, err, errArguments)

	err = run(t.Context(), []string{"--db", db, "--projects", filepath.Join(dir, "missing")}, &bytes.Buffer{})
	require.ErrorIs(t, err, os.ErrNotExist)
}
