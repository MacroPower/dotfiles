package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/mcprules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/msglint"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/sleepguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// eventsOpener returns the openEvents field of a [config] that records
// to the database at path.
func eventsOpener(path string) func(context.Context) (*events.DB, error) {
	return func(ctx context.Context) (*events.DB, error) {
		return events.Open(ctx, path)
	}
}

// readDecisions returns the rows of the event database at path in the
// order of their writes. A database that does not exist has no rows.
func readDecisions(t *testing.T, path string) []events.Decision {
	t.Helper()

	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}

	require.NoError(t, err)

	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, db.Close())
	}()

	rows, err := db.QueryContext(t.Context(), `
		SELECT session_id, agent_id, tool_use_id, tool, rule, pattern, action
		FROM decisions ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []events.Decision

	for rows.Next() {
		var d events.Decision

		require.NoError(t, rows.Scan(
			&d.SessionID, &d.AgentID, &d.ToolUseID, &d.Tool, &d.Rule, &d.Pattern, &d.Action,
		))

		got = append(got, d)
	}

	require.NoError(t, rows.Err())

	return got
}

// lockEvents creates the event database at path and holds its write lock
// until the test ends.
func lockEvents(t *testing.T, path string) {
	t.Helper()

	db, err := events.Open(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	holder, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)

	// The transaction belongs to one connection, and the close of the
	// pool ends it.
	holder.SetMaxOpenConns(1)

	_, err = holder.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, holder.Close())
	})
}

// TestRunRecordsDecisions checks the row that each rule writes to the
// event database, and that a call without a decision writes none.
func TestRunRecordsDecisions(t *testing.T) {
	t.Parallel()

	const toolUseID = "toolu_1"

	logger := slog.New(slog.DiscardHandler)
	transcript := promptSession(t)
	guarded, root, _ := guardFixture(t)

	mcp, err := mcprules.Parse(`{
		"allow": ["mcp__github__get_*"],
		"ask": ["mcp__github__merge_pull_request"],
		"deny": ["mcp__kagi"],
		"conditional": [
			{
				"tool": "mcp__git__git_push",
				"conditions": [{"field": "ref", "test": "matches", "pattern": "^fix/.+$"}]
			}
		]
	}`)
	require.NoError(t, err)

	const conditions = "`ref` matches `^fix/.+$`"

	lint := msglint.Config{Command: []string{"sh", "-c", `echo '-:1:1: Style::Rule: [Required] Bad.'; exit 1`}}
	rules := cmdrules.New(append(canonicalRules().Rules(), ghRules().Rules()...))

	command := func(s string) map[string]any { return map[string]any{"command": s} }

	tcs := map[string]struct {
		cfg    config
		event  string
		tool   string
		caller promptCaller
		// name is the tool name of the payload.
		name  string
		input map[string]any
		// want holds the Rule, Pattern, and Action of the row. A nil
		// want expects no row and no output.
		want *events.Decision
	}{
		"command deny rule": {
			cfg: config{commandRules: rules}, tool: "Bash", name: "Bash", input: command("cd /x && gh api repos/o/r"),
			want: &events.Decision{Rule: "command-deny", Pattern: "gh api", Action: events.ActionDeny},
		},
		"command ask rule": {
			cfg: config{commandRules: rules}, tool: "Bash", name: "Bash", input: command("gh auth status"),
			want: &events.Decision{Rule: "command-ask", Pattern: "gh", Action: events.ActionAsk},
		},
		"command ask rule for a Workflow agent": {
			cfg: config{commandRules: rules, promptGuard: true}, caller: workflowCaller,
			tool: "Bash", name: "Bash", input: command("gh auth status"),
			want: &events.Decision{Rule: "command-ask", Pattern: "gh", Action: events.ActionDeny},
		},
		"foreground sleep in a Monitor payload is allowed": {
			cfg: config{sleepGuard: sleepguard.Config{Enable: true, MaxSeconds: 1}}, tool: "Bash", name: "Monitor",
			input: command("sleep 60"),
		},
		"foreground sleep": {
			cfg:  config{sleepGuard: sleepguard.Config{Enable: true, MaxSeconds: 1}},
			tool: "Bash", name: "Bash", input: command("sleep 60"),
			want: &events.Decision{Rule: "foreground-sleep", Action: events.ActionDeny},
		},
		"rm guard": {
			cfg: config{rmGuard: true}, tool: "Bash", name: "Bash", input: command(`rm -rf "$DIR"/*`),
			want: &events.Decision{Rule: "rm-unresolvable-target", Action: events.ActionDeny},
		},
		"pkill guard": {
			cfg: config{pkillGuard: true}, tool: "Bash", name: "Bash", input: command("pkill -f scratch/srv"),
			want: &events.Decision{Rule: "pkill-self-match", Action: events.ActionDeny},
		},
		"message lint of a commit": {
			cfg: config{messageLint: lint}, tool: "Bash", name: "Bash", input: command(`git commit -m "x"`),
			want: &events.Decision{Rule: "message-lint", Action: events.ActionDeny},
		},
		"kubectl without a kubeconfig": {
			tool: "Bash", name: "Bash", input: command("kubectl get pods"),
			want: &events.Decision{Rule: "kubectl-no-kubeconfig", Action: events.ActionDeny},
		},
		"kubectl with its own kubeconfig": {
			cfg: config{kubeconfigPath: "/k"}, tool: "Bash", name: "Bash",
			input: command("kubectl --kubeconfig /other get pods"),
			want:  &events.Decision{Rule: "kubectl-kubeconfig-override", Action: events.ActionDeny},
		},
		"kubectl under auto-allow": {
			cfg:  config{kubeconfigPath: "/k", autoAllow: true},
			tool: "Bash", name: "Bash", input: command("kubectl get pods"),
			want: &events.Decision{Rule: "kubectl", Action: events.ActionAllow},
		},
		"kubectl without auto-allow": {
			cfg: config{kubeconfigPath: "/k"}, tool: "Bash", name: "Bash", input: command("kubectl get pods"),
		},
		"unsandboxed session": {
			cfg: config{unsandboxed: true}, tool: "Bash", name: "Bash", input: command("ls"),
			want: &events.Decision{Rule: "unsandboxed", Action: events.ActionAsk},
		},
		"search rewrite": {
			cfg:  config{searchRewrite: searchrewrite.Config{Grep: true}},
			tool: "Bash", name: "Bash", input: command("grep -r foo ."),
			want: &events.Decision{Rule: "search-rewrite", Action: events.ActionAllow},
		},
		"sandbox auto-allow": {
			cfg: config{autoAllow: true}, tool: "Bash", name: "Bash", input: command("ls"),
			want: &events.Decision{Rule: "sandbox-auto-allow", Action: events.ActionAllow},
		},
		"no Bash rule": {
			tool: "Bash", name: "Bash", input: command("ls"),
		},
		"MCP allow list": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__github__get_label",
			want: &events.Decision{Rule: "mcp-allow", Pattern: "mcp__github__get_*", Action: events.ActionAllow},
		},
		"MCP ask list": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__github__merge_pull_request",
			want: &events.Decision{
				Rule: "mcp-ask", Pattern: "mcp__github__merge_pull_request", Action: events.ActionAsk,
			},
		},
		"MCP deny list": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__kagi__kagi_extract",
			want: &events.Decision{Rule: "mcp-deny", Pattern: "mcp__kagi", Action: events.ActionDeny},
		},
		"MCP conditions met": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__git__git_push", input: map[string]any{"ref": "fix/x"},
			want: &events.Decision{Rule: "mcp-conditional-allow", Pattern: conditions, Action: events.ActionAllow},
		},
		"MCP conditions not met": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__git__git_push", input: map[string]any{"ref": "main"},
			want: &events.Decision{Rule: "mcp-conditional-ask", Pattern: conditions, Action: events.ActionAsk},
		},
		"message lint of an MCP call": {
			cfg: config{messageLint: msglint.Config{
				Command:    lint.Command,
				ToolFields: []msglint.ToolField{{Tool: "mcp__x__send", Fields: []string{"body"}}},
			}},
			tool: "MCP", name: "mcp__x__send", input: map[string]any{"body": "text"},
			want: &events.Decision{Rule: "message-lint", Action: events.ActionDeny},
		},
		"no MCP rule": {
			cfg: config{mcpRules: mcp}, tool: "MCP", name: "mcp__other__tool",
		},
		"write guard": {
			cfg: guarded, tool: "FileWrite", name: "Edit",
			input: map[string]any{"file_path": filepath.Join(root, "outside.md")},
			want:  &events.Decision{Rule: "write-guard", Action: events.ActionAsk},
		},
		"first ExitPlanMode call": {
			tool: "ExitPlanMode", name: "ExitPlanMode",
			want: &events.Decision{Rule: "plan-review", Action: events.ActionDeny},
		},
		"first ExitPlanMode call of a teammate": {
			tool: "ExitPlanMode", name: "ExitPlanMode", caller: promptCaller{agentID: "a1"},
		},
		"prompt of a Workflow agent": {
			cfg: config{promptGuard: true}, event: "PermissionRequest", caller: workflowCaller, name: "Write",
			want: &events.Decision{Rule: "unattended-prompt", Action: events.ActionDeny},
		},
		"prompt of the main conversation": {
			cfg: config{promptGuard: true}, event: "PermissionRequest", name: "Write",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			event := tc.event
			if event == "" {
				event = "PreToolUse"
			}

			var store *state.Store

			if tc.tool == "ExitPlanMode" {
				store = newTestStore(t)
			}

			path := filepath.Join(t.TempDir(), "events.db")
			cfg := tc.cfg
			cfg.openEvents = eventsOpener(path)

			input := promptPayload(t, transcript, tc.caller, map[string]any{
				"tool_name":   tc.name,
				"tool_use_id": toolUseID,
				"tool_input":  tc.input,
			})

			var stdout bytes.Buffer

			err := run(t.Context(), bytes.NewReader(input), &stdout, event, tc.tool, store, cfg, logger)
			require.NoError(t, err)

			if tc.want == nil {
				assert.Empty(t, stdout.String())
				assert.Empty(t, readDecisions(t, path))

				return
			}

			want := *tc.want
			want.SessionID = "s1"
			want.AgentID = tc.caller.agentID
			want.ToolUseID = toolUseID
			want.Tool = tc.name

			assert.Equal(t, []events.Decision{want}, readDecisions(t, path))

			if event == "PreToolUse" {
				assert.Equal(t, string(want.Action), preToolDecision(t, &stdout)["permissionDecision"])
			}
		})
	}
}

// TestRunRecordsPlanStoreDeny checks the row of the deny that an
// ExitPlanMode call gets when the state store does not take a write.
func TestRunRecordsPlanStoreDeny(t *testing.T) {
	t.Parallel()

	const input = `{"session_id":"s1","tool_name":"ExitPlanMode"}`

	tcs := map[string]struct {
		skipPlanReview bool
	}{
		// The count of ExitPlanMode calls is the first write.
		"plan review on": {skipPlanReview: false},
		// The mark for plan mode is the first write.
		"plan review off": {skipPlanReview: true},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			store, err := state.Open(t.Context(), filepath.Join(dir, "state.db"))
			require.NoError(t, err)
			require.NoError(t, store.Close())

			path := filepath.Join(dir, "events.db")
			cfg := config{skipPlanReview: tc.skipPlanReview, openEvents: eventsOpener(path)}

			var stdout bytes.Buffer

			err = run(
				t.Context(), bytes.NewReader([]byte(input)), &stdout,
				"PreToolUse", "ExitPlanMode", store, cfg, slog.New(slog.DiscardHandler),
			)
			require.NoError(t, err)

			assert.Equal(t, "deny", preToolDecision(t, &stdout)["permissionDecision"])
			assert.Equal(t, []events.Decision{{
				SessionID: "s1",
				Tool:      "ExitPlanMode",
				Rule:      "plan-store-unavailable",
				Action:    events.ActionDeny,
			}}, readDecisions(t, path))
		})
	}
}

// TestRunDecisionWithoutEvents checks that a decision does not depend
// on the event database. When the database does not take the row, the
// router writes the same bytes to stdout and logs the cause.
func TestRunDecisionWithoutEvents(t *testing.T) {
	t.Parallel()

	input := `{"session_id":"s1","tool_use_id":"toolu_1","tool_name":"Bash","tool_input":{"command":"git push"}}`

	// decide returns what the router writes to stdout and to its log.
	decide := func(t *testing.T, cfg config) (string, string) {
		t.Helper()

		cfg.commandRules = canonicalRules()

		var stdout, log bytes.Buffer

		logger := slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))

		err := run(t.Context(), bytes.NewReader([]byte(input)), &stdout, "PreToolUse", "Bash", nil, cfg, logger)
		require.NoError(t, err)

		return stdout.String(), log.String()
	}

	want, _ := decide(t, config{})
	require.Contains(t, want, `"deny"`)

	tcs := map[string]struct {
		// setup returns the path of the event database.
		setup func(t *testing.T) string
		err   string
	}{
		"locked": {
			setup: func(t *testing.T) string {
				t.Helper()

				path := filepath.Join(t.TempDir(), "events.db")
				lockEvents(t, path)

				return path
			},
			err: "database is locked",
		},
		"not openable": {
			setup: func(t *testing.T) string {
				t.Helper()

				return t.TempDir()
			},
			err: "opening event database",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := tc.setup(t)
			got, log := decide(t, config{openEvents: eventsOpener(path)})

			assert.Equal(t, want, got)

			var record map[string]any

			require.NoError(t, json.Unmarshal([]byte(log), &record), "the log holds one record")
			assert.Equal(t, "decision not recorded", record["msg"])
			assert.Equal(t, "command-deny", record["rule"])
			assert.Contains(t, record["error"], tc.err)

			if name == "locked" {
				assert.Empty(t, readDecisions(t, path))
			}
		})
	}
}

// TestMainErrRecordsDecision checks that [mainErr] records to the
// database of --events-db, and to no file when the flag is empty.
func TestMainErrRecordsDecision(t *testing.T) { //nolint:paralleltest // replaces os.Stdin and os.Stdout
	const payload = `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"git push"}}`

	stdin, stdout := os.Stdin, os.Stdout

	t.Cleanup(func() {
		os.Stdin, os.Stdout = stdin, stdout
	})

	var err error

	for _, eventsDB := range []string{"events.db", ""} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "in"), []byte(payload), 0o600))

		os.Stdin, err = os.Open(filepath.Join(dir, "in"))
		require.NoError(t, err)

		os.Stdout, err = os.Create(filepath.Join(dir, "out"))
		require.NoError(t, err)

		path := ""
		if eventsDB != "" {
			path = filepath.Join(dir, eventsDB)
		}

		flags := configFlags{commandRules: `[{"command":"git","args":["push"],"reason":"no"}]`}
		require.NoError(t, mainErr("", "PreToolUse", "Bash", "", path, flags, false, 1, 3, time.Now()))

		require.NoError(t, os.Stdin.Close())
		require.NoError(t, os.Stdout.Close())

		out, err := os.ReadFile(filepath.Join(dir, "out"))
		require.NoError(t, err)
		assert.Contains(t, string(out), `"deny"`)

		if path == "" {
			assert.NoFileExists(t, filepath.Join(dir, "events.db"))
		} else {
			assert.Len(t, readDecisions(t, path), 1)
		}
	}
}
