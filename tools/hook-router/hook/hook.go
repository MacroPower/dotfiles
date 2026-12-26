package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Keys and values of the hookSpecificOutput object of a PreToolUse
// decision.
const (
	hookEventNameKey            = "hookEventName"
	hookSpecificOutputKey       = "hookSpecificOutput"
	preToolUseEvent             = "PreToolUse"
	permissionDecisionKey       = "permissionDecision"
	permissionDecisionReasonKey = "permissionDecisionReason"
)

// Input is the JSON payload Claude Code sends to hooks.
//
// Cwd, HookEventName, and TranscriptPath are sent on every event.
// Source is set on SessionStart only (one of "startup", "resume",
// "clear", "compact"). AgentID and AgentType are set on SubagentStart
// and SubagentStop, on every payload that a subagent's tool call fires,
// and on the StopFailure of a subagent. A session that starts with
// --agent also sets AgentType on the payloads of its main conversation.
// So only AgentID tells a subagent from the main conversation.
// TeammateName is set on TeammateIdle, and Trigger on PreCompact and
// PostCompact (one of "manual", "auto").
// ToolUseID is the ID that the transcript gives a tool call. It is set
// on PreToolUse, PostToolUse, and PostToolUseFailure, and
// PermissionRequest does not carry it.
//
// DurationMS is the run time of a tool call in milliseconds, without
// the time in permission prompts and PreToolUse hooks. Claude Code sets
// it on PostToolUse and PostToolUseFailure, but documents it as
// optional, so it is nil when the payload has none. The field takes a
// fraction, because a number that does not fit its field fails the
// decode of the whole payload.
//
// Error and IsInterrupt are set on PostToolUseFailure, whose payload has
// no tool_response. Error holds the text that Claude Code shows the
// model as the result of the failed call. IsInterrupt is true when an
// abort ended the call, and the payload can leave it out.
//
// The form of the tool_response of a PostToolUse payload depends on the
// tool. Claude Code sends a JSON object for its own tools, such as Bash,
// and ToolResponse holds that object. For an MCP tool whose result has
// structured content, it sends a string that holds the JSON of that
// content. It also sends a string for an MCP result that it saved to a
// file, because the result exceeds its output limit. For every other
// result of an MCP tool, it sends a list of content blocks, and
// ToolContent holds that list. [ParseInput] leaves ToolResponse and
// ToolContent empty for a tool_response of any other form.
// RawToolResponse holds the JSON of the tool_response in every form.
type Input struct {
	ToolInput       map[string]any  `json:"tool_input"`
	ToolResponse    map[string]any  `json:"tool_response"`
	AgentID         string          `json:"agent_id"`
	Cwd             string          `json:"cwd"`
	HookEventName   string          `json:"hook_event_name"`
	Trigger         string          `json:"trigger"`
	TranscriptPath  string          `json:"transcript_path"`
	Prompt          string          `json:"prompt"`
	TeammateName    string          `json:"teammate_name"`
	ToolName        string          `json:"tool_name"`
	ToolUseID       string          `json:"tool_use_id"`
	PermissionMode  string          `json:"permission_mode"`
	Source          string          `json:"source"`
	SessionID       string          `json:"session_id"`
	AgentType       string          `json:"agent_type"`
	Error           string          `json:"error"`
	DurationMS      *float64        `json:"duration_ms"`
	ToolContent     []ContentBlock  `json:"-"`
	RawToolResponse json.RawMessage `json:"-"`
	StopHookActive  bool            `json:"stop_hook_active"`
	IsInterrupt     bool            `json:"is_interrupt"`
}

// ContentBlock is one block of the result of an MCP tool call. Type
// names the kind of the block, and Text holds the text of a block whose
// Type is "text".
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ParseInput decodes the JSON payload Claude Code wrote to the hook's
// stdin into an [Input].
//
// The form of tool_response never fails the decode. A payload whose
// tool_response is a string, or a list that holds something other than
// content blocks, decodes with [Input.ToolResponse] and
// [Input.ToolContent] empty.
func ParseInput(data []byte) (Input, error) {
	// The outer field takes tool_response from the field of Input with
	// the same key, because encoding/json prefers the field that is
	// less nested.
	var payload struct {
		ToolResponse json.RawMessage `json:"tool_response"`

		Input
	}

	err := json.Unmarshal(data, &payload)
	if err != nil {
		return Input{}, fmt.Errorf("parsing hook input: %w", err)
	}

	h := payload.Input
	h.RawToolResponse = payload.ToolResponse

	response := bytes.TrimSpace(payload.ToolResponse)

	switch {
	case bytes.HasPrefix(response, []byte("{")):
		err = json.Unmarshal(response, &h.ToolResponse)
		if err != nil {
			h.ToolResponse = nil
		}

	case bytes.HasPrefix(response, []byte("[")):
		err = json.Unmarshal(response, &h.ToolContent)
		if err != nil {
			h.ToolContent = nil
		}
	}

	return h, nil
}

// Deny returns a PreToolUse decision that blocks the tool call.
func Deny(reason string) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey:            preToolUseEvent,
			permissionDecisionKey:       "deny",
			permissionDecisionReasonKey: reason,
		},
	}
}

// Ask returns a PreToolUse decision that forces a permission prompt.
// Hook decisions are evaluated after settings ask rules and before
// settings allow rules, so an "ask" here prompts even when a settings
// allow rule or sandbox auto-allow would otherwise let the command run.
func Ask(reason string) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey:            preToolUseEvent,
			permissionDecisionKey:       "ask",
			permissionDecisionReasonKey: reason,
		},
	}
}

// DenyPermissionRequest returns a PermissionRequest decision that
// answers the prompt of a tool call with a deny. Claude Code takes the
// prompt down and hands message to the agent as the result of the
// call.
func DenyPermissionRequest(message string) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey: "PermissionRequest",
			"decision": map[string]any{
				"behavior": "deny",
				"message":  message,
			},
		},
	}
}

// Allow returns a PreToolUse decision that skips the analyzer's
// permission prompt. Per Claude Code's hook docs, ask and deny rules
// in settings still fire even when a hook returns "allow".
func Allow(reason string) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey:            preToolUseEvent,
			permissionDecisionKey:       "allow",
			permissionDecisionReasonKey: reason,
		},
	}
}

// AllowWithInput returns a PreToolUse decision that skips the analyzer's
// permission prompt and replaces the tool's entire tool_input with
// updated before the call runs. updatedInput is the only documented way
// to carry a rewritten input, and it is paired with an "allow" decision
// because a decision-less updatedInput is unreliable. Claude Code
// re-evaluates the modified input against settings deny and ask rules, so
// this never bypasses the user's permission rules. The replacement is
// whole-object: updated entirely supplants the prior tool_input, so it
// must carry every field that should survive (description, timeout, etc.).
func AllowWithInput(reason string, updated map[string]any) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey:            preToolUseEvent,
			permissionDecisionKey:       "allow",
			permissionDecisionReasonKey: reason,
			"updatedInput":              updated,
		},
	}
}

// Block returns a Stop decision that blocks the stop with the given
// reason.
func Block(reason string) map[string]any {
	return map[string]any{
		"decision": "block",
		"reason":   reason,
	}
}

// UpdatedOutput returns a PostToolUse decision that replaces the
// tool's surfaced output with updated. Claude Code requires updated to
// match the tool's output schema, so callers re-emit the whole
// tool_response in the form that it arrived in, and change only the
// fields that they rewrite.
func UpdatedOutput(updated any) map[string]any {
	return map[string]any{
		hookSpecificOutputKey: map[string]any{
			hookEventNameKey:    "PostToolUse",
			"updatedToolOutput": updated,
		},
	}
}

// Encode writes v to w as a single JSON document, the format Claude
// Code reads hook decisions from on stdout.
func Encode(w io.Writer, v any) error {
	err := json.NewEncoder(w).Encode(v)
	if err != nil {
		return fmt.Errorf("encoding output: %w", err)
	}

	return nil
}
