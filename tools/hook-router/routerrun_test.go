package main

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routerEnv makes the test binary run [main] instead of the tests (see
// [TestMain]), so that a test can measure a process of the router.
const routerEnv = "HOOK_ROUTER_TEST_MAIN"

// routerResult is what a process of the router returned to Claude Code.
type routerResult struct {
	stdout string
	stderr string
	code   int
}

// runRouter runs the router in a process of its own with args as its
// flags and payload as its stdin.
func runRouter(t *testing.T, payload string, args ...string) routerResult {
	t.Helper()

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)

	cmd.Env = append(os.Environ(), routerEnv+"=1")
	cmd.Stdin = strings.NewReader(payload)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	var exit *exec.ExitError

	if !errors.As(err, &exit) {
		require.NoError(t, err)
	}

	return routerResult{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// runRow is a row of the runs table, with the rule of the decision that
// it names.
type runRow struct {
	rule                    string
	session, agent, toolUse string
	event, route, tool      string
	wall, cpu, peak         int64
	childCPU, childPeak     int64
}

// readRuns returns the runs of the event database at path in the order of
// their writes.
func readRuns(t *testing.T, path string) []runRow {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, db.Close())
	}()

	rows, err := db.QueryContext(t.Context(), `
		SELECT coalesce(d.rule, ''), r.session_id, r.agent_id, r.tool_use_id, r.event, r.route, r.tool,
			r.wall_us, r.user_us + r.system_us, r.peak_rss_bytes,
			r.children_user_us + r.children_system_us, r.children_peak_rss_bytes
		FROM runs r LEFT JOIN decisions d ON d.id = r.decision_id ORDER BY r.id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []runRow

	for rows.Next() {
		var r runRow

		require.NoError(t, rows.Scan(
			&r.rule, &r.session, &r.agent, &r.toolUse, &r.event, &r.route, &r.tool,
			&r.wall, &r.cpu, &r.peak, &r.childCPU, &r.childPeak,
		))

		got = append(got, r)
	}

	require.NoError(t, rows.Err())

	return got
}

// TestRouterRecordsRun checks that each run of the router gets one row,
// whether or not the run decided a call.
func TestRouterRecordsRun(t *testing.T) {
	t.Parallel()

	const denyPush = `[{"command":"git","args":["push"],"reason":"no"}]`

	tcs := map[string]struct {
		args    []string
		payload string
		// want holds the text columns of the row.
		want runRow
		code int
		// child is true for a run that starts a program.
		child bool
	}{
		"decision": {
			args: []string{"--event", "PreToolUse", "--tool", "Bash", "--command-rules", denyPush},
			payload: `{"session_id":"s1","agent_id":"a1","tool_use_id":"toolu_1","tool_name":"Bash",
				"tool_input":{"command":"git push"}}`,
			want: runRow{
				rule: "command-deny", session: "s1", agent: "a1", toolUse: "toolu_1",
				event: "PreToolUse", route: "Bash", tool: "Bash",
			},
		},
		"no decision": {
			args: []string{"--event", "PreToolUse", "--tool", "Bash", "--command-rules", denyPush},
			payload: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Bash",
				"tool_input":{"command":"ls"}}`,
			want: runRow{session: "s1", toolUse: "toolu_1", event: "PreToolUse", route: "Bash", tool: "Bash"},
		},
		"tool call": {
			args:    []string{"--event", "PostToolUse", "--tool", "ToolCall"},
			payload: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Read","duration_ms":3}`,
			want:    runRow{session: "s1", toolUse: "toolu_1", event: "PostToolUse", route: "ToolCall", tool: "Read"},
		},
		"event without a tool": {
			args:    []string{"--event", "SubagentStart"},
			payload: `{"session_id":"s1","agent_id":"a1"}`,
			want:    runRow{session: "s1", agent: "a1", event: "SubagentStart"},
		},
		"payload outside the agent scope": {
			args:    []string{"--event", "PostToolUse", "--agent-scope", "subagent"},
			payload: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Edit"}`,
			want:    runRow{session: "s1", toolUse: "toolu_1", event: "PostToolUse", tool: "Edit"},
		},
		"linter that blocks": {
			args: []string{
				"--event", "PostToolUse",
				"--linter-rules", `[{"pathGlob":"**","command":["sh","-c","echo '-:1:1: Bad.'; exit 1"]}]`,
			},
			payload: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Write",
				"tool_input":{"file_path":"@file@"}}`,
			want:  runRow{session: "s1", toolUse: "toolu_1", event: "PostToolUse", tool: "Write"},
			code:  2,
			child: true,
		},
		"payload that does not parse": {
			args:    []string{"--event", "PreToolUse", "--tool", "Bash"},
			payload: `not json`,
			want:    runRow{event: "PreToolUse", route: "Bash"},
		},
		"flag that does not parse": {
			args:    []string{"--event", "PreToolUse", "--tool", "Bash", "--command-rules", "{"},
			payload: `{"session_id":"s1"}`,
			want:    runRow{event: "PreToolUse", route: "Bash"},
			code:    1,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "events.db")
			file := filepath.Join(dir, "notes.txt")
			require.NoError(t, os.WriteFile(file, []byte("text\n"), 0o600))

			payload := strings.ReplaceAll(tc.payload, "@file@", file)
			start := time.Now()
			got := runRouter(t, payload, append(tc.args, "--events-db", path)...)
			elapsed := time.Since(start)

			assert.Equal(t, tc.code, got.code, got.stderr)

			rows := readRuns(t, path)
			require.Len(t, rows, 1)

			row := rows[0]

			assert.Positive(t, row.wall)
			assert.LessOrEqual(t, row.wall, elapsed.Microseconds())
			assert.Positive(t, row.cpu)
			assert.Greater(t, row.peak, int64(1<<20), "the peak is in bytes")

			if tc.child {
				assert.Positive(t, row.childCPU)
				assert.Greater(t, row.childPeak, int64(1<<20), "the peak is in bytes")
			} else {
				assert.Zero(t, row.childCPU)
				assert.Zero(t, row.childPeak)
			}

			row.wall, row.cpu, row.peak, row.childCPU, row.childPeak = 0, 0, 0, 0, 0
			assert.Equal(t, tc.want, row)
		})
	}
}

// TestRouterStartFlag checks that the wall time counts from --start-us.
func TestRouterStartFlag(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.db")
	start := time.Now().Add(-time.Hour).UnixMicro()

	got := runRouter(t, `{}`, "--event", "Notification", "--events-db", path,
		"--start-us", strconv.FormatInt(start, 10))
	require.Zero(t, got.code, got.stderr)

	rows := readRuns(t, path)
	require.Len(t, rows, 1)
	assert.GreaterOrEqual(t, rows[0].wall, time.Hour.Microseconds())
}

// TestRouterRunNotRecorded checks that a run without a row returns the
// same output and exit code, and that the log names the cause.
func TestRouterRunNotRecorded(t *testing.T) {
	t.Parallel()

	const payload = `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"git push"}}`

	args := []string{
		"--event", "PreToolUse", "--tool", "Bash",
		"--command-rules", `[{"command":"git","args":["push"],"reason":"no"}]`,
	}

	want := runRouter(t, payload, args...)
	require.Contains(t, want.stdout, `"deny"`)

	locked := filepath.Join(t.TempDir(), "events.db")
	lockEvents(t, locked)

	tcs := map[string]struct {
		path string
		err  string
	}{
		"locked":       {path: locked, err: "database is locked"},
		"not openable": {path: t.TempDir(), err: "opening event database"},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			log := filepath.Join(t.TempDir(), "router.log")
			got := runRouter(t, payload, append(args, "--events-db", tc.path, "--log-file", log)...)

			assert.Equal(t, want, got)

			records, err := os.ReadFile(log)
			require.NoError(t, err)
			assert.Contains(t, string(records), "run not recorded")
			assert.Contains(t, string(records), tc.err)
		})
	}
}
