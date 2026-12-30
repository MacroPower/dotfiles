package launch

import (
	"cmp"
	"regexp"
	"strings"
)

const (
	// notificationKind marks a message or an attachment that holds the
	// notification of a background task.
	notificationKind = "task-notification"

	// interruptedText starts the message that Claude Code adds to the
	// transcript of an agent that someone stopped.
	interruptedText = "[Request interrupted by user"

	// launchedStatus is the status of the result of a call that started a
	// background agent or a background workflow.
	launchedStatus = "async_launched"

	// namedStatus is the status of the result of a call that started an
	// agent with a name while agent teams are on.
	namedStatus = "teammate_spawned"

	// statusTag is a part of the notification of a task that ended. The
	// notification of one event of a monitor does not have it.
	statusTag = "<status>"
)

// notificationPattern matches the notification of a background task. Its
// groups are the ID of the task and the tags after the ID.
var notificationPattern = regexp.MustCompile(
	`(?s)<task-notification>\s*<task-id>([^<]*)</task-id>(.*?)</task-notification>`,
)

// background says what still runs for an agent.
type background struct {
	// agents holds the label of each agent that runs although the agent
	// that started it ended.
	agents []string

	// active is set while the agent itself did not end. It works, or it
	// ended a turn while its own command runs.
	active bool
}

// toolResult is the part of the result of a tool call that names a
// background task. The result of each tool has other fields.
type toolResult struct {
	Persistent *bool  `json:"persistent"`
	Status     string `json:"status"`

	// BackgroundTaskID is the command of a Bash call.
	BackgroundTaskID string `json:"backgroundTaskId"`

	// These fields name the agent of an Agent call. The result with the
	// status [namedStatus] has a name and lacks the description.
	AgentID     string `json:"agentId"`
	Name        string `json:"name"`
	Description string `json:"description"`
	OutputFile  string `json:"outputFile"`

	// TaskID is the monitor of a Monitor call, or a background workflow. The
	// result of a call that updates a task of the task list has
	// this field too, but it has neither the launched status nor the
	// persistent field of a monitor.
	TaskID string `json:"taskId"`

	// StoppedID is the task that a TaskStop call stopped.
	StoppedID string `json:"task_id"`
}

// queuedCommand is the attachment that holds a notification that arrived
// during a turn.
type queuedCommand struct {
	Mode   string `json:"commandMode"`
	Prompt string `json:"prompt"`
}

// origin says who sent a message to an agent.
type origin struct {
	Kind string `json:"kind"`
}

// child is an agent that another agent started.
type child struct {
	// label is the description of the agent, or its name when the result of
	// the call lacks a description. The message about the end of the agent
	// holds the same text.
	label   string
	output  string
	started string
}

// findBackground returns what still runs for the agent of a transcript.
//
// Claude Code notifies the caller of an agent each time that the agent ends
// a turn, also when a command of the agent still runs. The end of that
// command resumes the agent, and Claude Code then notifies the caller again.
//
// An agent can also end while a command of an agent that it started still
// runs. With agent teams on, it can end while an agent that it started with
// a name still works. When that second agent ends, Claude Code notifies the
// main session, and it does not resume the first agent. So findBackground
// also reads the transcript of each agent that the agent started.
//
// started is the time at which the agent started. The transcript of a fork
// begins with the entries of its caller, and the background tasks of those
// entries belong to the caller. An empty time counts every entry.
//
// Claude Code documents none of these facts, and this function follows
// Claude Code 2.1.358.
func findBackground(entries []transcriptEntry, started string, seen map[string]bool) background {
	var (
		found    background
		last     *transcriptEntry
		children []string
	)

	own, agents := map[string]bool{}, map[string]child{}

	for i := range entries {
		entry := &entries[i]
		if entry.spoken() {
			last = entry
		}

		// Claude Code writes each time in UTC with the same number of
		// digits, so the order of the texts is the order of the times.
		if entry.Timestamp < started {
			continue
		}

		for _, id := range entry.ended() {
			delete(own, id)
		}

		result := lenient[toolResult](entry.ToolUseResult)

		switch {
		case result.BackgroundTaskID != "":
			own[result.BackgroundTaskID] = true

		// The result for an agent with a name holds another ID than the
		// agent ID. The transcript of that agent then says that it stopped.
		case result.StoppedID != "":
			delete(own, result.StoppedID)
			delete(agents, result.StoppedID)

		case result.AgentID != "" && (result.Status == launchedStatus || result.Status == namedStatus):
			children = append(children, result.AgentID)
			agents[result.AgentID] = child{
				label:   cmp.Or(result.Description, result.Name),
				output:  result.OutputFile,
				started: entry.Timestamp,
			}

		case result.TaskID != "" && (result.Status == launchedStatus || result.Persistent != nil):
			own[result.TaskID] = true
		}
	}

	// An error or a stop ends an agent together with its commands.
	if last != nil && !last.IsAPIErrorMessage && !last.interrupted() {
		found.active = last.midTurn() || len(own) > 0
	}

	for _, id := range children {
		agent, runs := agents[id]
		if !runs || seen[agent.output] {
			continue
		}

		seen[agent.output] = true

		// Without its transcript, nothing says that the agent still runs.
		nested, err := readEntries(agent.output)
		if err != nil {
			continue
		}

		below := findBackground(nested, agent.started, seen)
		if below.active {
			found.agents = append(found.agents, agent.label)
		}

		found.agents = append(found.agents, below.agents...)
	}

	return found
}

// ended returns the IDs of the background tasks that an entry reports as
// ended.
func (e *transcriptEntry) ended() []string {
	text := ""

	switch e.Type {
	case userEntry:
		if lenient[origin](e.Origin).Kind == notificationKind {
			text = e.said()
		}

	case attachmentEntry:
		if queued := lenient[queuedCommand](e.Attachment); queued.Mode == notificationKind {
			text = queued.Prompt
		}
	}

	var ids []string

	for _, match := range notificationPattern.FindAllStringSubmatch(text, -1) {
		if strings.Contains(match[2], statusTag) {
			ids = append(ids, match[1])
		}
	}

	return ids
}

// interrupted reports whether an entry says that someone stopped the agent.
func (e *transcriptEntry) interrupted() bool {
	return e.Type == userEntry && strings.HasPrefix(e.said(), interruptedText)
}

// midTurn reports whether the turn of the agent continues after an entry. The
// entry then calls a tool, returns the result of one, or is another message
// to the agent.
func (e *transcriptEntry) midTurn() bool {
	return e.Type == userEntry || lenient[transcriptMessage](e.Message).StopReason == "tool_use"
}
