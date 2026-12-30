package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// AgentType is the type of each agent.
	// configs/claude/agents/aven-worker.md defines it. hook-router denies
	// each call of an agent of this type that needs a permission prompt,
	// because no one watches a run that lasts for days. WorkerAgentType in
	// tools/hook-router/promptguard holds the same name, so update both
	// together.
	AgentType = "aven-worker"

	// recordFile is the file of a task directory that holds its last
	// launch.
	recordFile = "launch.json"

	// agentsDir is the directory of a task directory that holds the files
	// of its agents.
	agentsDir = "agents"

	// indent is the indent of one level of the JSON in a file.
	indent = " "
)

var (
	// Models lists the models that the Agent tool takes. The tool does not
	// take a model ID.
	Models = []string{"fable", "haiku", "opus", "sonnet"}

	// ErrPending reports a call whose agent did not end yet. A [Loop]
	// returns it as soon as its [Ask] function does.
	ErrPending = errors.New("the launch waits for the agent")

	// ErrNoLaunch reports a task directory without a launch.
	ErrNoLaunch = errors.New("no launch")

	// ErrVersion reports recorded results that the loop did not ask for.
	// Another version of the skill can start other agents, or ask them for
	// other fields.
	ErrVersion = errors.New(
		"another version of the skill started the launch, and this version cannot continue it",
	)

	// ErrEnded reports a launch that does not wait for an agent.
	ErrEnded = errors.New("the launch has ended")

	// ErrNoOutput reports a notification whose output file does not exist.
	ErrNoOutput = errors.New("no output file")

	// ErrNoTranscript reports an output file that does not say how its
	// agent ended.
	ErrNoTranscript = errors.New("no transcript")

	// errInput reports an input that is not a JSON object.
	errInput = errors.New("the input of a launch must be an object")
)

// Call is one agent that a loop starts.
type Call struct {
	// Label names the agent for the orchestrator and in the list of
	// subagents. It can say that a review is the last one, so no text that
	// an agent reads holds it.
	Label string

	// Role selects the model.
	Role string

	// Prompt is the assignment without the part about the result.
	Prompt string

	// Schema is the JSON Schema of the result, as JSON text. The assignment
	// keeps the order of its keys.
	Schema string
}

// Ask returns the result of the agent of a call. The result is nil when
// the agent returned nothing. The error is [ErrPending] when the launch
// does not have a result for the call yet.
type Ask func(call Call) (json.RawMessage, error)

// Loop calls ask for one agent after another, and it returns the result
// of the launch. It returns each error of ask at once.
//
// The launch runs a loop again for each agent, so a loop must depend only
// on its input and on the results that ask returns.
type Loop[I, R any] func(input I, ask Ask) (R, error)

// Attempt asks for a call, and it asks one more time when the agent
// returned nothing. The retry finds the unfinished work of the first
// attempt.
func Attempt(ask Ask, call Call) (json.RawMessage, error) {
	result, err := ask(call)
	if err != nil || result != nil {
		return result, err
	}

	call.Label += " retry"

	return ask(call)
}

// record is the content of the launch file.
type record struct {
	Input   json.RawMessage `json:"input"`
	Results []recorded      `json:"results"`
	Number  int             `json:"number"`
}

// recorded is the result of one finished agent.
type recorded struct {
	Label  string          `json:"label"`
	Result json.RawMessage `json:"result"`
}

// Begin starts a launch of the task in dir, in place of its last launch.
// The input must marshal to a JSON object. Begin adds the field result to
// it, which names the file that gets the result of the launch.
func Begin(dir string, input any) error {
	last, err := readRecord(dir)
	if err != nil && !errors.Is(err, ErrNoLaunch) {
		return err
	}

	number := last.Number + 1

	text, err := runs.Encode(input, "")
	if err != nil {
		return fmt.Errorf("encoding the input: %w", err)
	}

	var given map[string]json.RawMessage

	err = json.Unmarshal([]byte(text), &given)
	if err != nil {
		return fmt.Errorf("%w: %w", errInput, err)
	}

	// The input null leaves the map nil.
	if given == nil {
		return errInput
	}

	file, err := runs.Encode(filepath.Join(dir, fmt.Sprintf("result-%d.json", number)), "")
	if err != nil {
		return fmt.Errorf("encoding the path of the result: %w", err)
	}

	given["result"] = json.RawMessage(file)

	text, err = runs.Encode(given, "")
	if err != nil {
		return fmt.Errorf("encoding the input: %w", err)
	}

	return writeRecord(dir, record{Number: number, Input: json.RawMessage(text), Results: []recorded{}})
}

// Launch is the last launch of a task. Create instances with [Open].
type Launch[I, R any] struct {
	loop   Loop[I, R]
	call   *Call
	input  I
	value  R
	soFar  R
	dir    string
	result string
	record record
}

// Open returns the last launch of the task in dir. It replays loop on the
// results of the finished agents to find the agent that the launch waits
// for.
//
// The error is [ErrNoLaunch] when dir does not hold a launch, and
// [ErrVersion] when loop cannot continue the launch.
func Open[I, R any](dir string, loop Loop[I, R]) (*Launch[I, R], error) {
	rec, err := readRecord(dir)
	if err != nil {
		return nil, err
	}

	l := &Launch[I, R]{dir: dir, loop: loop, record: rec}

	err = json.Unmarshal(rec.Input, &l.input)
	if err != nil {
		return nil, fmt.Errorf("reading the input of the launch: %w", err)
	}

	var added struct {
		Result string `json:"result"`
	}

	err = json.Unmarshal(rec.Input, &added)
	if err != nil {
		return nil, fmt.Errorf("reading the result file of the launch: %w", err)
	}

	l.result = added.Result

	err = l.replay()
	if err != nil {
		return nil, err
	}

	return l, nil
}

// Input returns the input of the launch.
func (l *Launch[I, R]) Input() I {
	return l.input
}

// Call returns the call of the agent that the launch waits for. It
// reports false after the launch ended.
func (l *Launch[I, R]) Call() (Call, bool) {
	if l.call == nil {
		return Call{}, false
	}

	return *l.call, true
}

// Value returns the result of the launch. It is the zero value until the
// launch ends.
func (l *Launch[I, R]) Value() R {
	return l.value
}

// Progress returns the value that the loop returned at its last call. While
// the launch waits for an agent, a loop that returns its unfinished result
// beside [ErrPending] shows here what the finished agents returned.
func (l *Launch[I, R]) Progress() R {
	return l.soFar
}

// ResultFile returns the path of the file that holds the result of the
// launch after the launch ended.
func (l *Launch[I, R]) ResultFile() string {
	return l.result
}

// replay runs the loop on the results of the finished agents. It sets
// either the call that the launch waits for or the result of the launch.
func (l *Launch[I, R]) replay() error {
	var (
		zero    R
		waiting *Call
		refused error
		used    int
	)

	l.call, l.value, l.soFar = nil, zero, zero

	value, err := l.loop(l.input, func(call Call) (json.RawMessage, error) {
		// A loop must return the first error, so a later call cannot take
		// a result or replace the call that the launch waits for.
		if refused != nil {
			return nil, refused
		}

		if waiting != nil {
			return nil, ErrPending
		}

		if used == len(l.record.Results) {
			waiting = &call

			return nil, ErrPending
		}

		result, err := l.record.Results[used].answer(call)
		if err != nil {
			refused = err

			return nil, err
		}

		used++

		return result, nil
	})

	switch {
	case refused != nil:
		return refused
	case waiting != nil:
		l.call, l.soFar = waiting, value

		return nil

	case err != nil:
		return fmt.Errorf("replaying the launch: %w", err)
	case used < len(l.record.Results):
		return ErrVersion
	}

	l.value, l.soFar = value, value

	return nil
}

// answer returns the recorded result for a call. The error is
// [ErrVersion] when the result belongs to another call or does not match
// the schema of the call.
func (r recorded) answer(call Call) (json.RawMessage, error) {
	if r.Label != call.Label {
		return nil, ErrVersion
	}

	// JSON null decodes to the text null, not to a nil RawMessage.
	if len(r.Result) == 0 || string(r.Result) == "null" {
		return nil, nil
	}

	node, err := parseSchema(call.Schema)
	if err != nil {
		return nil, err
	}

	value, err := decode(r.Result)
	if err != nil {
		return nil, err
	}

	if len(node.faults(value, "the result")) > 0 {
		return nil, ErrVersion
	}

	return r.Result, nil
}

// file returns the path of a file of the agent that the launch waits for.
func (l *Launch[I, R]) file(ext string) string {
	name := fmt.Sprintf("%d-%d%s", l.record.Number, len(l.record.Results)+1, ext)

	return filepath.Join(l.dir, agentsDir, name)
}

// AgentInput is the input of the Agent tool.
type AgentInput struct {
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`

	// Model is one of [Models]. An empty Model follows the session model.
	Model string `json:"model,omitempty"`

	Prompt string `json:"prompt"`
}

// Agent returns the input of the Agent tool for the agent that the launch
// waits for. models maps a role to its model, and the agents of a role
// that it leaves out follow the session model.
//
// Agent writes the assignment of the agent to a file, so the prompt
// remains short. The error is [ErrEnded] after the launch ended.
func (l *Launch[I, R]) Agent(models map[string]string) (AgentInput, error) {
	if l.call == nil {
		return AgentInput{}, ErrEnded
	}

	var schema bytes.Buffer

	// Indent keeps the order of the keys and does not escape HTML
	// characters. MarshalIndent sorts the keys of a map and escapes them.
	err := json.Indent(&schema, []byte(strings.TrimSpace(l.call.Schema)), "", indent)
	if err != nil {
		return AgentInput{}, fmt.Errorf("%w: %w", ErrSchema, err)
	}

	err = write(l.file(schemaExt), schema.String())
	if err != nil {
		return AgentInput{}, err
	}

	err = write(l.file(".md"), assignment(l.call.Prompt, schema.String(), l.file(".json")))
	if err != nil {
		return AgentInput{}, err
	}

	return AgentInput{
		Description:  l.call.Label,
		SubagentType: AgentType,
		Model:        models[l.call.Role],
		Prompt:       "Read the whole file " + l.file(".md") + ", and carry out the assignment that it holds.",
	}, nil
}

// assignment returns the text that an agent reads. The agent writes a
// result that matches schema to file.
func assignment(prompt, schema, file string) string {
	return strings.TrimSpace(prompt) + "\n\n" +
		"How to return your result: the orchestrator reads your result from a file, and it does not read your" +
		" reply. Write the result as one JSON object to " + file + ". Where this assignment tells you to return" +
		" something, write it into the field of the object that takes it. The object must match this JSON Schema," +
		" and the description of a field says what the field holds:\n\n" +
		"```json\n" + schema + "\n```\n\n" +
		"Write the file after every other step, because the orchestrator can act on it at once. Then run" +
		" `aven-ultra check " + proc.Quote(file) + "`. When the command prints faults, repair the file and run the" +
		" command again, until it prints OK. Your work counts only after that. Then reply with the word done, and" +
		" with nothing else.\n"
}

// add records the result of the agent that the launch waits for. A nil
// result records that the agent returned nothing.
func (l *Launch[I, R]) add(result json.RawMessage) error {
	l.record.Results = append(l.record.Results, recorded{Label: l.call.Label, Result: result})

	err := l.replay()
	if err != nil {
		return err
	}

	if l.call == nil {
		text, err := runs.Encode(l.value, indent)
		if err != nil {
			return fmt.Errorf("encoding the result of the launch: %w", err)
		}

		err = write(l.result, text)
		if err != nil {
			return err
		}
	}

	return writeRecord(l.dir, l.record)
}

// Finish records the result of the agent when its file holds a valid one,
// and it reports whether it did. An agent can finish after the session
// that started it stopped reading notifications.
func (l *Launch[I, R]) Finish() (bool, error) {
	if l.call == nil {
		return false, nil
	}

	result, _, err := load(l.file(".json"), l.call.Schema)
	if err != nil || result == nil {
		return false, err
	}

	err = l.add(result)

	return err == nil, err
}

// Outcome says what [Launch.Take] did with a notification. The zero value
// says that the launch took the result of its agent, or recorded that the
// agent returned nothing.
type Outcome struct {
	// Stop is set when its cause ended the agent. The launch then still
	// waits for that agent.
	Stop *Stop

	// Ignored says why the notification changes nothing, such as the
	// notification of an agent whose result the launch already holds.
	Ignored string

	// Agents lists the agents that still run although the agent of the
	// launch ended. It holds the text that names each agent in the message
	// about its end, which is its description or its name. The launch still
	// waits for its own agent, because the retry must not share the worktree
	// with them.
	Agents []string

	// Active is set when the agent of the launch did not end, although a
	// notification names it. Claude Code sends one each time that the agent
	// ends a turn, also when a command of the agent still runs.
	Active bool
}

// Next returns what the caller does about a notification that came before
// the end of the agent, or an empty text for each other notification.
// command is the command that took the notification.
//
// A transcript can lack its last entries, such as after a full disk. The
// agent then looks active although it ended, and no other notification
// comes. So the text also says what to do when the notification itself
// reports the end.
func (o Outcome) Next(command string) string {
	switch {
	case o.Active:
		return "The agent notifies you again when it ends. When this notification says that the agent" +
			" finished, failed, or was stopped, run `" + command + " --error TEXT` instead, with the text of its" +
			" <summary> tag."

	case len(o.Agents) > 0:
		return "Claude Code sends the notifications of these agents to you: \"" + strings.Join(o.Agents, "\", \"") +
			"\". After each one, run `" + command + "` again."
	}

	return ""
}

// Take records how the agent of a completion notification ended. output
// is the transcript of the agent. message is the error text of the
// notification, for a transcript that does not hold it. A nil message
// says that the caller does not know whether the notification names an
// error.
//
// The launch waits on while the agent did not end, or while an agent that
// it started still runs. An error ends the agent, so the launch does not
// wait on then.
//
// The error is [ErrNoOutput] when output does not exist, and
// [ErrNoTranscript] when only a message can say how the agent ended.
func (l *Launch[I, R]) Take(output string, message *string) (Outcome, error) {
	info, err := os.Stat(output)
	if err != nil || !info.Mode().IsRegular() {
		return Outcome{}, fmt.Errorf(
			"%w: %s does not exist. Pass the path that the <output-file> tag of the notification names",
			ErrNoOutput, output,
		)
	}

	if l.call == nil {
		return Outcome{Ignored: ErrEnded.Error()}, nil
	}

	said, err := readTranscript(output)
	if err != nil {
		return Outcome{}, err
	}

	if said.task != "" && !strings.Contains(said.task, l.file(".md")) {
		return Outcome{Ignored: "the launch does not wait for that agent"}, nil
	}

	// A valid result counts, whatever ended the agent.
	finished, err := l.Finish()
	if err != nil || finished {
		return Outcome{}, err
	}

	if said.task == "" && message == nil {
		return Outcome{}, fmt.Errorf(
			"%w: %s holds no transcript, and the agent wrote no valid result. Run the command again with --error"+
				" and the error text of the <summary> tag of the notification, or with an empty text when the tag"+
				" names no error",
			ErrNoTranscript, output,
		)
	}

	if said.failure == "" && (message == nil || *message == "") {
		if said.background.active {
			return Outcome{Ignored: "the agent has not ended", Active: true}, nil
		}

		if agents := said.background.agents; len(agents) > 0 {
			return Outcome{Ignored: "an agent that the agent started still runs", Agents: agents}, nil
		}
	}

	failure := said.failure
	if failure == "" && message != nil {
		failure = *message
	}

	stop := findStop(failure, said.model)
	if stop != nil {
		return Outcome{Stop: stop}, nil
	}

	return Outcome{}, l.add(nil)
}

// readRecord returns the last launch of the task in dir.
func readRecord(dir string) (record, error) {
	data, err := os.ReadFile(filepath.Join(dir, recordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, fmt.Errorf("%w: %s holds no %s", ErrNoLaunch, dir, recordFile)
	}

	if err != nil {
		return record{}, fmt.Errorf("reading the launch: %w", err)
	}

	var rec record

	err = json.Unmarshal(data, &rec)
	if err != nil {
		return record{}, fmt.Errorf("reading %s: %w", filepath.Join(dir, recordFile), err)
	}

	return rec, nil
}

// writeRecord writes the launch of the task in dir.
func writeRecord(dir string, rec record) error {
	text, err := runs.Encode(rec, indent)
	if err != nil {
		return fmt.Errorf("encoding the launch: %w", err)
	}

	return write(filepath.Join(dir, recordFile), text)
}

// write writes a text and a final newline to a file.
func write(file, text string) error {
	err := runs.WriteFile(file, strings.TrimSuffix(text, "\n")+"\n")
	if err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(file), err)
	}

	return nil
}
