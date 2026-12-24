package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/compact"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
)

// millis returns the DurationMS field of an [events.ToolCall] that ran
// for n milliseconds.
func millis(n int64) *int64 { return &n }

// readToolCalls returns the tool call rows of the event database at path
// in the order of their writes.
func readToolCalls(t *testing.T, path string) []events.ToolCall {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, db.Close())
	}()

	rows, err := db.QueryContext(t.Context(), `
		SELECT session_id, agent_id, tool_use_id, tool, duration_ms, result
		FROM tool_calls ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []events.ToolCall

	for rows.Next() {
		var c events.ToolCall

		require.NoError(t, rows.Scan(&c.SessionID, &c.AgentID, &c.ToolUseID, &c.Tool, &c.DurationMS, &c.Result))

		got = append(got, c)
	}

	require.NoError(t, rows.Err())

	return got
}

// TestRunRecordsToolCalls checks the row of each finished tool call.
func TestRunRecordsToolCalls(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		event string
		tool  string
		input string
		want  events.ToolCall
	}{
		"success": {
			event: "PostToolUse", tool: "ToolCall",
			input: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Bash","duration_ms":12345,
				"tool_response":{"stdout":"ok"}}`,
			want: events.ToolCall{
				SessionID: "s1", ToolUseID: "toolu_1", Tool: "Bash",
				DurationMS: millis(12345), Result: events.ResultSuccess,
			},
		},
		"success of an MCP tool in a subagent": {
			event: "PostToolUse", tool: "ToolCall",
			input: `{"session_id":"s1","agent_id":"a1","tool_use_id":"toolu_1","tool_name":"mcp__x__y",
				"duration_ms":0,"tool_response":[{"type":"text","text":"ok"}]}`,
			want: events.ToolCall{
				SessionID: "s1", AgentID: "a1", ToolUseID: "toolu_1", Tool: "mcp__x__y",
				DurationMS: millis(0), Result: events.ResultSuccess,
			},
		},
		"failure": {
			event: "PostToolUseFailure",
			input: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Bash","duration_ms":4187,
				"error":"Exit code 1","is_interrupt":false}`,
			want: events.ToolCall{
				SessionID: "s1", ToolUseID: "toolu_1", Tool: "Bash",
				DurationMS: millis(4187), Result: events.ResultFailure,
			},
		},
		"no duration": {
			event: "PostToolUse", tool: "ToolCall",
			input: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Read"}`,
			want: events.ToolCall{
				SessionID: "s1", ToolUseID: "toolu_1", Tool: "Read", Result: events.ResultSuccess,
			},
		},
		"duration with a fraction": {
			event: "PostToolUse", tool: "ToolCall",
			input: `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Read","duration_ms":7.5}`,
			want: events.ToolCall{
				SessionID: "s1", ToolUseID: "toolu_1", Tool: "Read",
				DurationMS: millis(8), Result: events.ResultSuccess,
			},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "events.db")
			cfg := config{openEvents: eventsOpener(path)}

			var stdout bytes.Buffer

			err := run(
				t.Context(), bytes.NewReader([]byte(tc.input)), &stdout,
				tc.event, tc.tool, nil, cfg, slog.New(slog.DiscardHandler),
			)
			require.NoError(t, err)

			assert.Empty(t, stdout.String())
			assert.Equal(t, []events.ToolCall{tc.want}, readToolCalls(t, path))
			assert.Empty(t, readDecisions(t, path))
		})
	}
}

// TestRunToolCallOnlyOnSentinel checks that the hook entry that compacts
// Bash output does not also record the call. Two hook entries of
// home/claude.nix fire for each Bash call, and the call must get one
// row.
func TestRunToolCallOnlyOnSentinel(t *testing.T) {
	t.Parallel()

	compactor, err := compact.Parse(`{"enable":true,"minRunLength":3,"minBytes":1,"streams":["stdout"]}`)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "events.db")
	cfg := config{compactor: compactor, openEvents: eventsOpener(path)}

	input, err := json.Marshal(map[string]any{
		"tool_name":     "Bash",
		"duration_ms":   5,
		"tool_response": map[string]any{"stdout": string(bytes.Repeat([]byte("same line\n"), 50))},
	})
	require.NoError(t, err)

	var compacted, recorded bytes.Buffer

	logger := slog.New(slog.DiscardHandler)

	require.NoError(t, run(t.Context(), bytes.NewReader(input), &compacted, "PostToolUse", "", nil, cfg, logger))
	assert.Contains(t, compacted.String(), "updatedToolOutput")
	assert.NoFileExists(t, path)

	require.NoError(t, run(t.Context(), bytes.NewReader(input), &recorded, "PostToolUse", "ToolCall", nil, cfg, logger))
	assert.Empty(t, recorded.String())
	assert.Len(t, readToolCalls(t, path), 1)
}

// TestRunToolCallNotRecorded checks that a call without a row does not
// fail the hook, and that the log names the cause.
func TestRunToolCallNotRecorded(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		// setup returns the path of the event database. A nil setup
		// leaves the recording off.
		setup func(t *testing.T) string
		input string
		msg   string
		err   string
	}{
		"recording off": {
			input: `{"tool_name":"Bash","tool_use_id":"toolu_1"}`,
		},
		"locked": {
			setup: func(t *testing.T) string {
				t.Helper()

				path := filepath.Join(t.TempDir(), "events.db")
				lockEvents(t, path)

				return path
			},
			input: `{"tool_name":"Bash","tool_use_id":"toolu_1"}`,
			msg:   "tool call not recorded",
			err:   "database is locked",
		},
		"not openable": {
			setup: func(t *testing.T) string {
				t.Helper()

				return t.TempDir()
			},
			input: `{"tool_name":"Bash","tool_use_id":"toolu_1"}`,
			msg:   "tool call not recorded",
			err:   "opening event database",
		},
		"invalid JSON": {
			setup: func(t *testing.T) string {
				t.Helper()

				return filepath.Join(t.TempDir(), "events.db")
			},
			input: `not json`,
			msg:   "invalid JSON, falling through",
			err:   "parsing hook input",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var cfg config

			if tc.setup != nil {
				cfg.openEvents = eventsOpener(tc.setup(t))
			}

			var stdout, log bytes.Buffer

			logger := slog.New(slog.NewJSONHandler(&log, nil))

			err := run(
				t.Context(), bytes.NewReader([]byte(tc.input)), &stdout,
				"PostToolUseFailure", "", nil, cfg, logger,
			)
			require.NoError(t, err)
			assert.Empty(t, stdout.String())

			if tc.msg == "" {
				assert.NotContains(t, log.String(), "not recorded")

				return
			}

			assert.Contains(t, log.String(), tc.msg)
			assert.Contains(t, log.String(), tc.err)
		})
	}
}
