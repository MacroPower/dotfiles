package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/archive"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/compact"
)

const (
	// rawJobLog is a part of a Dagger job log as GitHub returns it.
	rawJobLog = "2026-12-26T18:52:26.5049961Z \x1b[95m50 : \x1b[0m\x1b[90;2m┆ \x1b[0mHTTP GET <host> && retry\n" +
		"2026-12-26T18:52:26.5050304Z \x1b[95m50 : \x1b[0mHTTP GET\x1b[31m ERROR\x1b[0m"

	// shortJobLog is rawJobLog without the timestamps and the escape
	// sequences.
	shortJobLog = "50 : ┆ HTTP GET <host> && retry\n50 : HTTP GET ERROR"
)

// jobLogsPayload builds the PostToolUse payload of a get_job_logs call
// with the given tool_response.
func jobLogsPayload(t *testing.T, response any) []byte {
	t.Helper()

	b, err := json.Marshal(map[string]any{
		"session_id":      "s1",
		"hook_event_name": "PostToolUse",
		"tool_name":       "mcp__github__get_job_logs",
		"tool_input":      map[string]any{"owner": "octo-org", "repo": "widgets", "job_id": 7},
		"tool_response":   response,
	})
	require.NoError(t, err)

	return b
}

// jobLogsText returns the JSON text of a result.
func jobLogsText(t *testing.T, result any) string {
	t.Helper()

	b, err := json.Marshal(result)
	require.NoError(t, err)

	return string(b)
}

// updatedJobLogs returns the updatedToolOutput of a decision, or nil
// when the handler wrote none.
func updatedJobLogs(t *testing.T, buf []byte) any {
	t.Helper()

	if len(buf) == 0 {
		return nil
	}

	var decision struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Updated any    `json:"updatedToolOutput"`
		} `json:"hookSpecificOutput"`
	}

	require.NoError(t, json.Unmarshal(buf, &decision))
	assert.Equal(t, "PostToolUse", decision.Output.Event)

	return decision.Output.Updated
}

func TestPostJobLogs(t *testing.T) {
	t.Parallel()

	// The low MinBytes lets the small logs pass the size gate.
	enabled := compact.Config{Enable: true, StripAnsi: true, MinBytes: 1, Streams: []string{"stdout"}}

	oneJob := map[string]any{
		"job_id":          160754695652,
		"logs_content":    rawJobLog,
		"message":         "Job logs content retrieved successfully",
		"original_length": 2,
	}

	const wantOneJob = `{"job_id":160754695652,` +
		`"logs_content":"50 : ┆ HTTP GET <host> && retry\n50 : HTTP GET ERROR",` +
		`"message":"Job logs content retrieved successfully","original_length":2}`

	cases := map[string]struct {
		cfg      compact.Config
		response any
		want     any
	}{
		"string of structured content": {
			cfg:      enabled,
			response: jobLogsText(t, oneJob),
			want:     wantOneJob,
		},
		"list of content blocks": {
			cfg: enabled,
			response: []any{
				map[string]any{
					"type": "text", "text": jobLogsText(t, oneJob),
					"annotations": map[string]any{"priority": 0.5},
				},
				map[string]any{"type": "text", "text": "not JSON"},
				map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"},
			},
			want: []any{
				map[string]any{
					"type": "text", "text": wantOneJob,
					"annotations": map[string]any{"priority": 0.5},
				},
				map[string]any{"type": "text", "text": "not JSON"},
				map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"},
			},
		},
		"failed jobs of a run": {
			cfg: enabled,
			response: jobLogsText(t, map[string]any{
				"failed_jobs": 3,
				"logs": []any{
					map[string]any{"job_id": 1, "job_name": "lint", "logs_content": rawJobLog},
					map[string]any{"job_id": 2, "job_name": "test", "logs_content": "plain"},
					map[string]any{"job_id": 3, "job_name": "scan", "error": "not found"},
				},
				"run_id": 9,
			}),
			want: `{"failed_jobs":3,"logs":[` +
				`{"job_id":1,"job_name":"lint","logs_content":"50 : ┆ HTTP GET <host> && retry\n50 : HTTP GET ERROR"},` +
				`{"job_id":2,"job_name":"test","logs_content":"plain"},` +
				`{"error":"not found","job_id":3,"job_name":"scan"}],"run_id":9}`,
		},
		"log without anything to remove": {
			cfg:      enabled,
			response: jobLogsText(t, map[string]any{"job_id": 7, "logs_content": shortJobLog}),
		},
		"log below minBytes": {
			cfg:      compact.Config{Enable: true, StripAnsi: true, Streams: []string{"stdout"}},
			response: jobLogsText(t, oneJob),
		},
		"disabled": {
			cfg:      compact.Config{StripAnsi: true, MinBytes: 1, Streams: []string{"stdout"}},
			response: jobLogsText(t, oneJob),
		},
		"URL of the log": {
			cfg:      enabled,
			response: jobLogsText(t, map[string]any{"job_id": 7, "logs_url": "https://example.com/log"}),
		},
		"message of a result in a file": {
			cfg: enabled,
			response: "Error: result (422,025 characters across 1 line) exceeds maximum allowed tokens." +
				" Output has been saved to /tmp/mcp-github-get_job_logs-1.txt.",
		},
		"null": {cfg: enabled},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout bytes.Buffer

			cfg := config{compactor: compact.New(tc.cfg)}
			input := bytes.NewReader(jobLogsPayload(t, tc.response))

			err := run(t.Context(), input, &stdout, "PostToolUse", "JobLogs", nil, cfg, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			assert.Equal(t, tc.want, updatedJobLogs(t, stdout.Bytes()))
		})
	}

	t.Run("unparsable payload", func(t *testing.T) {
		t.Parallel()

		var stdout bytes.Buffer

		cfg := config{compactor: compact.New(enabled)}

		require.NoError(t, handlePostJobLogs([]byte("{"), &stdout, cfg, slog.New(slog.DiscardHandler)))
		assert.Empty(t, stdout.Bytes())
	})
}

func TestPostJobLogsArchive(t *testing.T) {
	t.Parallel()

	// The long log pays for its pointer, and the short one does not.
	long := strings.Repeat(rawJobLog+"\n", 20)
	response := jobLogsText(t, map[string]any{"logs": []any{
		map[string]any{"job_id": 1, "logs_content": long},
		map[string]any{"job_id": 2, "logs_content": rawJobLog},
	}})

	handle := func(t *testing.T, dir string) any {
		t.Helper()

		var stdout bytes.Buffer

		cfg := config{
			compactor: compact.New(compact.Config{
				Enable: true, StripAnsi: true, MinBytes: 1, Streams: []string{"stdout"},
			}),
			outputArchive: archive.New(dir),
		}

		err := handlePostJobLogs(jobLogsPayload(t, response), &stdout, cfg, slog.New(slog.DiscardHandler))
		require.NoError(t, err)

		return updatedJobLogs(t, stdout.Bytes())
	}

	t.Run("pointer to the original log", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		text, ok := handle(t, dir).(string)
		require.True(t, ok)

		var got struct {
			Logs []struct {
				Content string `json:"logs_content"`
			} `json:"logs"`
		}

		require.NoError(t, json.Unmarshal([]byte(text), &got))
		require.Len(t, got.Logs, 2)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1)

		path := filepath.Join(dir, entries[0].Name())
		assert.Equal(t,
			strings.Repeat(shortJobLog+"\n", 20)+"\n"+archive.PointerMarker("logs_content", path, len(long)),
			got.Logs[0].Content,
		)
		assert.Equal(t, rawJobLog, got.Logs[1].Content)

		original, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, long, string(original))
	})

	t.Run("failed write keeps the original log", func(t *testing.T) {
		t.Parallel()

		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		assert.Nil(t, handle(t, filepath.Join(file, "outputs")))
	})
}
