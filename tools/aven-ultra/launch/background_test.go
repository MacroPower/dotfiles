package launch_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

// row is one entry of a transcript.
type row = map[string]any

// writeRows writes the entries of a transcript to a file. Entry n carries
// the time first+n, in seconds.
func writeRows(t *testing.T, file string, first int, rows ...row) {
	t.Helper()

	var text strings.Builder

	for n, entry := range rows {
		entry["timestamp"] = fmt.Sprintf("2026-12-30T16:33:%02d.000Z", first+n)
		require.NoError(t, json.NewEncoder(&text).Encode(entry))
	}

	writeFile(t, file, text.String())
}

func said(kind, stop, text string) row {
	return row{"type": kind, "message": row{"stop_reason": stop, "content": []row{{"type": "text", "text": text}}}}
}

// ended is the last message of a turn.
func ended() row { return said("assistant", "end_turn", "waiting") }

// result is the result of a tool call.
func result(fields row) row {
	entry := said("user", "", "")
	entry["toolUseResult"] = fields

	return entry
}

func startedCommand(id string) row { return result(row{"backgroundTaskId": id}) }

func startedAgent(id, description, output string) row {
	return result(row{
		"isAsync": true, "status": "async_launched", "agentId": id, "description": description, "outputFile": output,
	})
}

// startedNamed is the result of a call that started an agent with a name
// while agent teams are on.
func startedNamed(id, name, output string) row {
	return result(row{"status": "teammate_spawned", "agentId": id, "name": name, "outputFile": output})
}

// notice is the text of the notification of a background task. The status
// is empty for a task that still runs.
func notice(id, status string) string {
	if status != "" {
		status = "<status>" + status + "</status>\n"
	}

	return "[SYSTEM NOTIFICATION - NOT USER INPUT]\n\n<task-notification>\n<task-id>" + id + "</task-id>\n" + status +
		"<summary>Background command \"build\"</summary>\n</task-notification>"
}

// notified is a notification that resumes an agent.
func notified(texts ...string) row {
	entry := said("user", "", strings.Join(texts, "\n"))
	entry["origin"] = row{"kind": "task-notification"}
	entry["isMeta"] = true

	return entry
}

// queued is a notification that arrives during a turn.
func queued(text string) row {
	return row{"type": "attachment", "attachment": row{
		"type": "queued_command", "commandMode": "task-notification", "prompt": text,
	}}
}

func TestTakeWaitsForTheEndOfTheAgent(t *testing.T) {
	t.Parallel()

	const (
		plan  = "plan T-1"
		retry = "plan T-1 retry"
	)

	active := launch.Outcome{Ignored: "the agent has not ended", Active: true}
	failed := said("assistant", "stop_sequence", brokenError)
	failed["isApiErrorMessage"] = true

	tests := map[string]struct {
		message string
		next    string
		result  string
		rows    []row
		want    launch.Outcome
	}{
		"its command runs": {
			rows: []row{startedCommand("b1"), ended()},
			next: plan,
			want: active,
		},
		"its command runs, and the result is valid": {
			rows:   []row{startedCommand("b1"), ended()},
			result: planNote,
			next:   "review T-1",
		},
		"its command runs, and the notification names an error": {
			rows:    []row{startedCommand("b1"), ended()},
			message: "was stopped by the user",
			next:    retry,
		},
		"one of its commands runs": {
			rows: []row{startedCommand("b1"), startedCommand("b2"), queued(notice("b1", "completed")), ended()},
			next: plan,
			want: active,
		},
		"its commands ended": {
			rows: []row{
				startedCommand("b1"), startedCommand("b2"), startedCommand("b3"), startedCommand("b4"),
				queued(notice("b1", "completed")),
				result(row{"message": "Successfully stopped task: b2", "task_id": "b2"}),
				ended(),
				notified(notice("b3", "failed"), notice("b4", "killed")),
				ended(),
			},
			next: retry,
		},
		"its message quotes a notification": {
			rows: []row{startedCommand("b1"), said("user", "", notice("b1", "completed")), ended()},
			next: plan,
			want: active,
		},
		"its monitor reported an event": {
			rows: []row{result(row{"taskId": "m1", "persistent": false}), notified(notice("m1", "")), ended()},
			next: plan,
			want: active,
		},
		"its monitor ended": {
			rows: []row{result(row{"taskId": "m1", "persistent": false}), notified(notice("m1", "completed")), ended()},
			next: retry,
		},
		"its workflow runs": {
			rows: []row{result(row{"taskId": "w1", "status": "async_launched"}), ended()},
			next: plan,
			want: active,
		},
		"it changed a task of its task list": {
			rows: []row{result(row{"taskId": "1", "success": true}), ended()},
			next: retry,
		},
		"a notification resumed it": {
			rows: []row{startedCommand("b1"), ended(), notified(notice("b1", "completed"))},
			next: plan,
			want: active,
		},
		"it calls a tool": {
			rows: []row{said("assistant", "tool_use", "Reading.")},
			next: plan,
			want: active,
		},
		"its transcript lacks the end, and the notification says that it finished": {
			rows:    []row{said("assistant", "tool_use", "Reading."), result(row{})},
			message: `Agent "plan T-1" finished`,
			next:    retry,
		},
		"someone stopped it": {
			rows: []row{startedCommand("b1"), said("user", "", "[Request interrupted by user]")},
			next: retry,
		},
		"an error ended it": {
			rows: []row{startedCommand("b1"), failed},
			next: retry,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			if tc.result != "" {
				writeFile(t, agentFile(dir, "1-1.json"), tc.result)
			}

			before := record(t, dir)
			output := filepath.Join(t.TempDir(), "agent.output")
			writeRows(t, output, 0, append([]row{said("user", "", "Read "+agentFile(dir, "1-1.md"))}, tc.rows...)...)

			got, err := l.Take(output, &tc.message)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.next, waiting(l))
			assert.Equal(t, tc.next == plan, before == record(t, dir))
		})
	}
}

// Claude Code notifies the main session when an agent of an ended agent
// ends. It does not resume the agent of the launch.
func TestTakeWaitsForTheAgentsOfTheAgent(t *testing.T) {
	t.Parallel()

	const reason = "an agent that the agent started still runs"

	prompt := func() row { return said("user", "", "Build the module.") }
	done := func() row { return notified(notice("b1", "completed")) }
	named := func(inner string) row { return startedNamed("ahelper-1", "helper", inner) }

	tests := map[string]struct {
		// inner holds the transcript of the agent that the agent of the
		// launch started, and deepest the one of the agent below it. No
		// entries leave the file out.
		inner   func(deepest string) []row
		deepest []row

		// start is the result of the call that started the inner agent. The
		// default is an agent without a name.
		start func(inner string) row

		// own holds the entries of the agent of the launch before its end.
		own  []row
		want launch.Outcome
	}{
		"the command of the agent runs": {
			inner: func(string) []row { return []row{prompt(), startedCommand("b1"), ended()} },
			want:  launch.Outcome{Ignored: reason, Agents: []string{"inner"}},
		},
		"the agent works again": {
			inner: func(string) []row { return []row{prompt(), startedCommand("b1"), ended(), done()} },
			want:  launch.Outcome{Ignored: reason, Agents: []string{"inner"}},
		},
		"the agent ended": {
			inner: func(string) []row { return []row{prompt(), startedCommand("b1"), ended(), done(), ended()} },
		},
		"the agent of the launch stopped the agent": {
			inner: func(string) []row { return []row{prompt(), startedCommand("b1"), ended()} },
			own:   []row{result(row{"message": "Successfully stopped task", "task_id": "inner"})},
		},
		"the agent has no transcript": {
			inner: func(string) []row { return nil },
		},
		"the command of an agent of the agent runs": {
			inner: func(deepest string) []row {
				return []row{prompt(), startedAgent("deepest", "deepest", deepest), ended()}
			},
			deepest: []row{prompt(), startedCommand("b1"), ended()},
			want:    launch.Outcome{Ignored: reason, Agents: []string{"deepest"}},
		},
		"the agent with a name works": {
			start: named,
			inner: func(string) []row { return []row{prompt(), said("assistant", "tool_use", "Building.")} },
			want:  launch.Outcome{Ignored: reason, Agents: []string{"helper"}},
		},
		"the agent with a name ended": {
			start: named,
			inner: func(string) []row { return []row{prompt(), ended()} },
		},
		"the agent of the launch stopped the agent with a name": {
			start: named,
			inner: func(string) []row { return []row{prompt(), said("user", "", "[Request interrupted by user]")} },
			own:   []row{result(row{"message": "Successfully stopped task", "task_id": "t1"})},
		},
		"the command of the agent of the launch runs too": {
			inner: func(string) []row { return []row{prompt(), startedCommand("b1"), ended()} },
			own:   []row{startedCommand("b2")},
			want:  launch.Outcome{Ignored: "the agent has not ended", Active: true},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			files := t.TempDir()
			output := filepath.Join(files, "agent.output")
			inner := filepath.Join(files, "inner.output")
			deepest := filepath.Join(files, "deepest.output")

			first := startedAgent("inner", "inner", inner)
			if tc.start != nil {
				first = tc.start(inner)
			}

			rows := []row{said("user", "", "Read "+agentFile(dir, "1-1.md")), first}
			writeRows(t, output, 0, append(append(rows, tc.own...), ended())...)

			if rows := tc.inner(deepest); rows != nil {
				writeRows(t, inner, 10, rows...)
			}

			if tc.deepest != nil {
				writeRows(t, deepest, 20, tc.deepest...)
			}

			got := take(t, l, output)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want.Ignored == "", waiting(l) == "plan T-1 retry")
		})
	}
}

// The transcript of a fork begins with the entries of its caller. The
// command below started before the fork, and only the caller gets its
// notification.
func TestTakeIgnoresTheCommandsThatAForkInherits(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	files := t.TempDir()
	output, fork := filepath.Join(files, "agent.output"), filepath.Join(files, "fork.output")

	writeRows(t, output, 0,
		said("user", "", "Read "+agentFile(dir, "1-1.md")), startedCommand("b1"),
		startedAgent("fork", "file the issue", fork), notified(notice("b1", "completed")), ended(),
	)
	writeRows(t, fork, 0, said("user", "", "Read "+agentFile(dir, "1-1.md")), startedCommand("b1"), ended())

	assert.Empty(t, take(t, l, output))
	assert.Equal(t, "plan T-1 retry", waiting(l))
}

func TestOutcomeNext(t *testing.T) {
	t.Parallel()

	const command = "aven-ultra close step APP-0001 /tmp/a.output"

	tests := map[string]struct {
		outcome launch.Outcome
		want    []string
	}{
		"a finished agent": {},
		"an unknown agent": {outcome: launch.Outcome{Ignored: "the launch has ended"}},
		"an agent that runs": {
			outcome: launch.Outcome{Active: true},
			want:    []string{"finished", "`" + command + " --error TEXT`"},
		},
		"agents of the agent": {
			outcome: launch.Outcome{Agents: []string{"build", "test"}},
			want:    []string{`"build", "test"`, "run `" + command + "` again"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := tc.outcome.Next(command)
			assert.Equal(t, tc.want == nil, got == "")

			for _, want := range tc.want {
				assert.Contains(t, got, want)
			}
		})
	}
}
