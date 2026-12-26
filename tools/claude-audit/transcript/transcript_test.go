package transcript_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/transcript"
)

func TestRecordsAdd(t *testing.T) {
	t.Parallel()

	const common = `"uuid":"u1","sessionId":"s1","timestamp":"2026-12-01T10:00:00.000Z"`

	origin := transcript.Origin{
		SessionID: "s1",
		Project:   "-repo",
		Timestamp: "2026-12-01T10:00:00.000Z",
	}
	subagent := origin
	subagent.AgentID = "a1"

	long := strings.Repeat("é", transcript.MaxText+1)
	cut := strings.Repeat("é", transcript.MaxText)

	tests := map[string]struct {
		line string
		want transcript.Records
	}{
		"tool call": {
			line: `{"type":"assistant",` + common + `,"message":{"content":[
				{"type":"text","text":"hi"},
				{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`,
			want: transcript.Records{Calls: []transcript.Call{
				{Origin: origin, ToolUseID: "t1", Tool: "Bash", Input: `{"command":"ls"}`},
			}},
		},
		"tool call of a subagent": {
			line: `{"type":"assistant","agentId":"a1",` + common + `,"message":{"content":[
				{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`,
			want: transcript.Records{Calls: []transcript.Call{
				{Origin: subagent, ToolUseID: "t1", Tool: "Read", Input: `{}`},
			}},
		},
		"long input": {
			line: `{"type":"assistant",` + common + `,"message":{"content":[
				{"type":"tool_use","id":"t1","name":"Bash","input":"` + long + `"}]}}`,
			want: transcript.Records{Calls: []transcript.Call{
				{Origin: origin, ToolUseID: "t1", Tool: "Bash", Input: `"` + cut[:len(cut)-len("é")]},
			}},
		},
		"result": {
			line: `{"type":"user",` + common + `,
				"permissionDecision":{"decision":"accept","source":"config","reasonType":"mode"},
				"message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"output"}]}}`,
			want: transcript.Records{Results: []transcript.Result{{
				Origin: origin, ToolUseID: "t1", Chars: 6,
				Permission: transcript.Permission{Decision: "accept", Source: "config", ReasonType: "mode"},
			}}},
		},
		"denied result": {
			line: `{"type":"user","toolDenialKind":"permission-rule",` + common + `,
				"message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"denied"}]}}`,
			want: transcript.Records{Results: []transcript.Result{
				{
					Origin:     origin,
					ToolUseID:  "t1",
					IsError:    true,
					Error:      "denied",
					Chars:      6,
					DenialKind: "permission-rule",
				},
			}},
		},
		"error in blocks": {
			line: `{"type":"user",` + common + `,"message":{"content":[
				{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":[
					{"type":"text","text":"one"},{"type":"image"},{"type":"text","text":"two"}]}]}}`,
			want: transcript.Records{Results: []transcript.Result{{
				Origin: origin, ToolUseID: "t1", IsError: true, Error: "one\ntwo", Chars: 7,
			}}},
		},
		"long error": {
			line: `{"type":"user",` + common + `,"message":{"content":[
				{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"` + long + `"}]}}`,
			want: transcript.Records{Results: []transcript.Result{{
				Origin: origin, ToolUseID: "t1", IsError: true, Error: cut, Chars: transcript.MaxText + 1,
			}}},
		},
		"typed prompt": {
			line: `{"type":"user","origin":{"kind":"human"},"promptSource":"typed",` + common + `,
				"message":{"content":"fix it"}}`,
			want: transcript.Records{Prompts: []transcript.Prompt{{Origin: origin, UUID: "u1", Text: "fix it"}}},
		},
		"typed prompt without an origin": {
			line: `{"type":"user","promptSource":"typed",` + common + `,"message":{"content":"fix it"}}`,
			want: transcript.Records{Prompts: []transcript.Prompt{{Origin: origin, UUID: "u1", Text: "fix it"}}},
		},
		"typed prompt with an image": {
			line: `{"type":"user","origin":{"kind":"human"},` + common + `,"message":{"content":[
				{"type":"text","text":"look"},{"type":"image","source":{"type":"base64"}}]}}`,
			want: transcript.Records{Prompts: []transcript.Prompt{{Origin: origin, UUID: "u1", Text: "look"}}},
		},
		"prompt typed during a turn": {
			line: `{"type":"attachment",` + common + `,"attachment":{
				"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":"stop"}}`,
			want: transcript.Records{Prompts: []transcript.Prompt{{Origin: origin, UUID: "u1", Text: "stop"}}},
		},
		"task notification": {
			line: `{"type":"user","origin":{"kind":"task-notification"},"promptSource":"system",` + common + `,
				"message":{"content":"done"}}`,
		},
		"task notification during a turn": {
			line: `{"type":"attachment",` + common + `,"attachment":{
				"type":"queued_command","commandMode":"task-notification","prompt":"done"}}`,
		},
		"user line without an origin": {
			line: `{"type":"user",` + common + `,"message":{"content":"[Request interrupted by user]"}}`,
		},
		"turn duration": {
			line: `{"type":"system","subtype":"turn_duration","durationMs":1500,` + common + `}`,
			want: transcript.Records{Turns: []transcript.Turn{{Origin: origin, UUID: "u1", DurationMS: 1500}}},
		},
		"hook success": {
			line: hookLine("hook_success", common),
			want: transcript.Records{Hooks: []transcript.Hook{hook(origin)}},
		},
		"hook error": {
			line: hookLine("hook_non_blocking_error", common),
			want: transcript.Records{Hooks: []transcript.Hook{hook(origin)}},
		},
		"hook timeout": {
			line: hookLine("hook_cancelled", common), //nolint:misspell // The spelling of Claude Code.
			want: transcript.Records{Hooks: []transcript.Hook{hook(origin)}},
		},
		"stop hook that the summary repeats": {
			line: `{"type":"attachment",` + common + `,"attachment":{
				"type":"hook_non_blocking_error","hookEvent":"Stop","hookName":"Stop","command":"check","durationMs":42}}`,
		},
		"stop hooks": {
			line: `{"type":"system","subtype":"stop_hook_summary","toolUseID":"x1",` + common + `,"hookInfos":[
				{"command":"no duration"},{"command":"one","durationMs":0},{"command":"two","durationMs":9}]}`,
			want: transcript.Records{Hooks: []transcript.Hook{
				{Origin: origin, UUID: "u1", Index: 1, Event: "Stop", Name: "Stop", Command: "one", ToolUseID: "x1"},
				{
					Origin: origin, UUID: "u1", Index: 2, Event: "Stop", Name: "Stop", Command: "two",
					ToolUseID: "x1", DurationMS: 9,
				},
			}},
		},
		"other attachment": {
			line: `{"type":"attachment",` + common + `,"attachment":{"type":"date","prompt":7}}`,
		},
		"other line": {
			line: `{"type":"mode","mode":"plan"}`,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got transcript.Records

			err := got.Add("-repo", []byte(tc.line))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRecordsAddInvalidLine(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"not JSON":           `{"type":"user","mess`,
		"two objects":        `{"type":"mode"}{"type":"mode"}`,
		"not an object":      `[]`,
		"no message":         `{"type":"assistant"}`,
		"content of a type":  `{"type":"user","message":{"content":7}}`,
		"attachment missing": `{"type":"attachment"}`,
	}

	for name, line := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got transcript.Records

			err := got.Add("-repo", []byte(line))
			require.ErrorIs(t, err, transcript.ErrInvalidLine)
			assert.Zero(t, got.Len())
		})
	}
}

func hookLine(kind, common string) string {
	return `{"type":"attachment",` + common + `,"attachment":{"type":"` + kind + `","hookEvent":"PreToolUse",
		"hookName":"PreToolUse:Bash","command":"check","toolUseID":"t1","durationMs":42}}`
}

func hook(origin transcript.Origin) transcript.Hook {
	return transcript.Hook{
		Origin: origin, UUID: "u1", Event: "PreToolUse", Name: "PreToolUse:Bash",
		Command: "check", ToolUseID: "t1", DurationMS: 42,
	}
}
