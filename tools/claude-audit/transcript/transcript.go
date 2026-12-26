package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxText is the number of characters that a [Call] keeps of its input
// and a [Result] keeps of its error.
const MaxText = 500

// ErrInvalidLine reports a line that is not the JSON object of a
// transcript line.
var ErrInvalidLine = errors.New("invalid transcript line")

// Origin identifies the session that wrote a record.
type Origin struct {
	// SessionID is the ID of the session. Subagents share the ID of the
	// session that started them.
	SessionID string

	// Project is the name of the project directory that holds the
	// transcript, such as -home-user-repo.
	Project string

	// AgentID is the ID of the subagent that wrote the record. It is
	// empty for the main conversation.
	AgentID string

	// Timestamp is the time of the line in RFC 3339 format.
	Timestamp string
}

// Call is one tool call.
type Call struct {
	Origin

	ToolUseID string
	Tool      string

	// Input is the JSON of the tool input, cut to [MaxText] characters.
	Input string
}

// Result is the result of a [Call].
type Result struct {
	Origin

	ToolUseID string

	// Error is the text of a result with IsError set, cut to [MaxText]
	// characters.
	Error string

	// DenialKind names the kind of a denial, such as permission-rule or
	// user-rejected. It is empty for a call that ran.
	DenialKind string

	Permission Permission

	// Chars is the number of characters in the text of the result, before
	// any cut. An image or another block without text does not count.
	Chars   int
	IsError bool
}

// Permission says how Claude Code decided whether a call runs. Its
// fields are empty for a line that does not record the decision.
type Permission struct {
	Decision   string `json:"decision"`
	Source     string `json:"source"`
	ReasonType string `json:"reasonType"`
}

// Prompt is one prompt that the user typed.
type Prompt struct {
	Origin

	UUID string
	Text string
}

// Turn is the duration of one turn. Its timestamp is the end of the
// turn.
type Turn struct {
	Origin

	UUID       string
	DurationMS int64
}

// Hook is the duration of one hook run. Its timestamp is the time at
// which Claude Code recorded the run.
type Hook struct {
	Origin

	// UUID is the ID of the line. Index tells apart the runs that share
	// one line.
	UUID string

	// Event is the hook event, such as PreToolUse. Name is the event
	// with its matcher, such as PreToolUse:Bash.
	Event string
	Name  string

	// Command is the command of the hook, cut to [MaxText] characters.
	Command    string
	ToolUseID  string
	Index      int
	DurationMS int64
}

// Records holds the records of the lines that [*Records.Add] decoded.
type Records struct {
	Calls   []Call
	Results []Result
	Prompts []Prompt
	Turns   []Turn
	Hooks   []Hook
}

// Len returns the number of records.
func (r *Records) Len() int {
	return len(r.Calls) + len(r.Results) + len(r.Prompts) + len(r.Turns) + len(r.Hooks)
}

// Values of the type, subtype, and similar fields of a line.
const (
	typeAssistant  = "assistant"
	typeUser       = "user"
	typeSystem     = "system"
	typeAttachment = "attachment"

	subtypeTurnDuration    = "turn_duration"
	subtypeStopHookSummary = "stop_hook_summary"

	attachmentHookSuccess          = "hook_success"
	attachmentHookNonBlockingError = "hook_non_blocking_error"
	attachmentHookCancelled        = "hook_cancelled" //nolint:misspell // The spelling of Claude Code.
	attachmentQueuedCommand        = "queued_command"

	blockText       = "text"
	blockToolUse    = "tool_use"
	blockToolResult = "tool_result"

	originHuman = "human"
	sourceTyped = "typed"

	eventStop = "Stop"
)

type line struct {
	Type               string          `json:"type"`
	Subtype            string          `json:"subtype"`
	UUID               string          `json:"uuid"`
	SessionID          string          `json:"sessionId"`
	AgentID            string          `json:"agentId"`
	Timestamp          string          `json:"timestamp"`
	ToolUseID          string          `json:"toolUseID"`
	ToolDenialKind     string          `json:"toolDenialKind"`
	PromptSource       string          `json:"promptSource"`
	PermissionDecision Permission      `json:"permissionDecision"`
	Origin             lineOrigin      `json:"origin"`
	Message            json.RawMessage `json:"message"`
	Attachment         json.RawMessage `json:"attachment"`
	HookInfos          []hookInfo      `json:"hookInfos"`
	DurationMS         int64           `json:"durationMs"`
}

type lineOrigin struct {
	Kind string `json:"kind"`
}

// hookInfo is one hook run of a stop_hook_summary line. DurationMS is
// nil for a hook without a recorded duration.
type hookInfo struct {
	DurationMS *int64 `json:"durationMs"`
	Command    string `json:"command"`
}

type attachment struct {
	Type       string     `json:"type"`
	HookEvent  string     `json:"hookEvent"`
	HookName   string     `json:"hookName"`
	Command    string     `json:"command"`
	ToolUseID  string     `json:"toolUseID"`
	Origin     lineOrigin `json:"origin"`
	Prompt     content    `json:"prompt"`
	DurationMS int64      `json:"durationMs"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
	Content   content         `json:"content"`
	IsError   bool            `json:"is_error"`
}

// content is a list of blocks. Claude Code writes a content of one text
// block as a plain string.
type content []block

// UnmarshalJSON decodes a string or a list of blocks.
func (c *content) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var text string

		err := json.Unmarshal(data, &text)
		if err != nil {
			return fmt.Errorf("decoding content: %w", err)
		}

		*c = content{{Type: blockText, Text: text}}

		return nil
	}

	var blocks []block

	err := json.Unmarshal(data, &blocks)
	if err != nil {
		return fmt.Errorf("decoding content: %w", err)
	}

	*c = blocks

	return nil
}

// text returns the text blocks of c, joined by newlines.
func (c content) text() string {
	var texts []string

	for i := range c {
		if c[i].Type == blockText {
			texts = append(texts, c[i].Text)
		}
	}

	return strings.Join(texts, "\n")
}

// Add decodes one line of a transcript of project and appends its
// records. A line that it cannot decode adds no record, and its error
// wraps [ErrInvalidLine].
func (r *Records) Add(project string, data []byte) error {
	var l line

	err := json.Unmarshal(data, &l)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidLine, err)
	}

	origin := Origin{
		SessionID: l.SessionID,
		Project:   project,
		AgentID:   l.AgentID,
		Timestamp: l.Timestamp,
	}

	switch l.Type {
	case typeAssistant, typeUser:
		return r.addMessage(origin, &l)
	case typeAttachment:
		return r.addAttachment(origin, &l)
	case typeSystem:
		r.addSystem(origin, &l)
	}

	return nil
}

func (r *Records) addMessage(origin Origin, l *line) error {
	var message struct {
		Content content `json:"content"`
	}

	err := json.Unmarshal(l.Message, &message)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidLine, err)
	}

	if l.Type == typeAssistant {
		for i := range message.Content {
			b := &message.Content[i]
			if b.Type == blockToolUse {
				r.Calls = append(r.Calls, Call{
					Origin:    origin,
					ToolUseID: b.ID,
					Tool:      b.Name,
					Input:     truncate(string(b.Input)),
				})
			}
		}

		return nil
	}

	for i := range message.Content {
		b := &message.Content[i]
		if b.Type == blockToolResult {
			text := b.Content.text()
			result := Result{
				Origin:     origin,
				ToolUseID:  b.ToolUseID,
				DenialKind: l.ToolDenialKind,
				Permission: l.PermissionDecision,
				Chars:      utf8.RuneCountInString(text),
				IsError:    b.IsError,
			}
			if b.IsError {
				result.Error = truncate(text)
			}

			r.Results = append(r.Results, result)
		}
	}

	if l.Origin.Kind == originHuman || l.PromptSource == sourceTyped {
		r.Prompts = append(r.Prompts, Prompt{Origin: origin, UUID: l.UUID, Text: message.Content.text()})
	}

	return nil
}

func (r *Records) addAttachment(origin Origin, l *line) error {
	var kind struct {
		Type string `json:"type"`
	}

	err := json.Unmarshal(l.Attachment, &kind)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidLine, err)
	}

	switch kind.Type {
	case attachmentHookSuccess, attachmentHookNonBlockingError, attachmentHookCancelled, attachmentQueuedCommand:
	default:
		return nil
	}

	var a attachment

	err = json.Unmarshal(l.Attachment, &a)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidLine, err)
	}

	if a.Type != attachmentQueuedCommand {
		// The stop_hook_summary line of the turn repeats the run.
		if a.HookEvent == eventStop {
			return nil
		}

		r.Hooks = append(r.Hooks, Hook{
			Origin:     origin,
			UUID:       l.UUID,
			Event:      a.HookEvent,
			Name:       a.HookName,
			Command:    truncate(a.Command),
			ToolUseID:  a.ToolUseID,
			DurationMS: a.DurationMS,
		})

		return nil
	}

	// Claude Code writes a prompt that the user typed during a turn as
	// an attachment instead of as a user line.
	if a.Origin.Kind == originHuman {
		r.Prompts = append(r.Prompts, Prompt{Origin: origin, UUID: l.UUID, Text: a.Prompt.text()})
	}

	return nil
}

func (r *Records) addSystem(origin Origin, l *line) {
	switch l.Subtype {
	case subtypeTurnDuration:
		r.Turns = append(r.Turns, Turn{Origin: origin, UUID: l.UUID, DurationMS: l.DurationMS})

	case subtypeStopHookSummary:
		// The summary holds each Stop hook of the turn. Claude Code
		// writes an attachment for only a few of them.
		for i, info := range l.HookInfos {
			if info.DurationMS == nil {
				continue
			}

			r.Hooks = append(r.Hooks, Hook{
				Origin:     origin,
				UUID:       l.UUID,
				Index:      i,
				Event:      eventStop,
				Name:       eventStop,
				Command:    truncate(info.Command),
				ToolUseID:  l.ToolUseID,
				DurationMS: *info.DurationMS,
			})
		}
	}
}

// truncate returns the first [MaxText] characters of s.
func truncate(s string) string {
	count := 0

	for i := range s {
		if count == MaxText {
			return s[:i]
		}

		count++
	}

	return s
}
