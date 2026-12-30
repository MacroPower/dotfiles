package launch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	stepSchema = `{
		"type": "object",
		"properties": {"note": {"type": "string", "minLength": 1}},
		"required": ["note"]
	}`

	planNote   = `{"note": "a < b"}`
	reviewNote = `{"note": "fine"}`
)

type given struct {
	Task   string `json:"task"`
	Result string `json:"result"`
}

type verdict struct {
	Status string   `json:"status"`
	Notes  []string `json:"notes"`
}

type testLaunch = launch.Launch[given, verdict]

// twoSteps is a loop of a planner and a reviewer.
func twoSteps(input given, ask launch.Ask) (verdict, error) {
	out := verdict{Status: "error", Notes: []string{}}

	for _, step := range []string{"plan", "review"} {
		result, err := launch.Attempt(ask, launch.Call{
			Label:  step + " " + input.Task,
			Role:   step + " role",
			Prompt: "Do the " + step + ".",
			Schema: stepSchema,
		})
		if err != nil {
			return out, fmt.Errorf("asking for the %s: %w", step, err)
		}

		if result == nil {
			return out, nil
		}

		var got struct {
			Note string `json:"note"`
		}

		err = json.Unmarshal(result, &got)
		if err != nil {
			return verdict{}, fmt.Errorf("reading the note: %w", err)
		}

		out.Notes = append(out.Notes, got.Note)
	}

	out.Status = "approved"

	return out, nil
}

// start begins a launch in a new task directory and opens it.
func start(t *testing.T) (string, *testLaunch) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "tasks", "T-1")
	require.NoError(t, launch.Begin(dir, given{Task: "T-1"}))

	return dir, reopen(t, dir)
}

// reopen opens the launch in dir as another process does.
func reopen(t *testing.T, dir string) *testLaunch {
	t.Helper()

	l, err := launch.Open(dir, twoSteps)
	require.NoError(t, err)

	return l
}

// waiting returns the label of the call that a launch waits for, or an
// empty label after the launch ended.
func waiting(l *testLaunch) string {
	call, _ := l.Call()

	return call.Label
}

// agentFile returns a file of an agent of the launch in dir.
func agentFile(dir, name string) string {
	return filepath.Join(dir, "agents", name)
}

// record returns the content of the launch file in dir.
func record(t *testing.T, dir string) string {
	t.Helper()

	return readFile(t, filepath.Join(dir, "launch.json"))
}

func TestLaunch(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	file := filepath.Join(dir, "result-1.json")
	input := given{Task: "T-1", Result: file}

	assert.Equal(t, input, l.Input())
	assert.Equal(t, file, l.ResultFile())
	assert.Equal(t, "plan T-1", waiting(l))
	assert.Empty(t, l.Value())

	// The agent did not write a result yet.
	finished, err := l.Finish()
	require.NoError(t, err)
	assert.False(t, finished)
	assert.Equal(t, "plan T-1", waiting(reopen(t, dir)))

	// The launch takes a valid result without a notification.
	writeFile(t, agentFile(dir, "1-1.json"), planNote)

	finished, err = l.Finish()
	require.NoError(t, err)
	assert.True(t, finished)
	assert.Equal(t, "review T-1", waiting(l))
	assert.NoFileExists(t, file)

	l = reopen(t, dir)
	assert.Equal(t, "review T-1", waiting(l))
	assert.Empty(t, l.Value())
	assert.Equal(t, verdict{Status: "error", Notes: []string{"a < b"}}, l.Progress())

	writeFile(t, agentFile(dir, "1-2.json"), reviewNote)

	finished, err = l.Finish()
	require.NoError(t, err)
	assert.True(t, finished)

	want := verdict{Status: "approved", Notes: []string{"a < b", "fine"}}

	for name, l := range map[string]*testLaunch{"same process": l, "other process": reopen(t, dir)} {
		_, ok := l.Call()
		assert.False(t, ok, name)
		assert.Equal(t, want, l.Value(), name)
		assert.Equal(t, want, l.Progress(), name)

		finished, err = l.Finish()
		require.NoError(t, err, name)
		assert.False(t, finished, name)

		_, err = l.Agent(nil)
		require.ErrorIs(t, err, launch.ErrEnded, name)
	}

	assert.JSONEq(t, `{"status": "approved", "notes": ["a < b", "fine"]}`, readFile(t, file))
	assert.Contains(t, readFile(t, file), `"a < b"`)
	assert.JSONEq(
		t,
		fmt.Sprintf(
			`{"number": 1, "input": {"task": "T-1", "result": %q}, "results": [
				{"label": "plan T-1", "result": %s}, {"label": "review T-1", "result": %s}
			]}`,
			file, planNote, reviewNote,
		),
		record(t, dir),
	)

	// A later launch takes the place of the last one.
	require.NoError(t, launch.Begin(dir, input))

	l = reopen(t, dir)
	assert.Equal(t, "plan T-1", waiting(l))
	assert.Equal(t, filepath.Join(dir, "result-2.json"), l.ResultFile())

	agent, err := l.Agent(nil)
	require.NoError(t, err)
	assert.Contains(t, agent.Prompt, agentFile(dir, "2-1.md"))
}

func TestBeginInput(t *testing.T) {
	t.Parallel()

	// A replay reads each number of the input as the caller wrote it.
	dir := t.TempDir()
	require.NoError(t, launch.Begin(dir, map[string]any{"id": json.Number("9007199254740993")}))
	assert.Contains(t, record(t, dir), `"id": 9007199254740993,`)
	assert.Contains(t, record(t, dir), `"results": []`)

	for name, input := range map[string]any{"null": nil, "a list": []int{1}} {
		dir := t.TempDir()
		require.Error(t, launch.Begin(dir, input), name)
		assert.NoFileExists(t, filepath.Join(dir, "launch.json"), name)
	}
}

func TestRetry(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// retry is the result of the second attempt, or empty.
		retry string
		// next is the call after the second attempt.
		next string
		want verdict
	}{
		"the retry returns a result": {retry: planNote, next: "review T-1"},
		"the retry returns nothing":  {want: verdict{Status: "error", Notes: []string{}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			require.Empty(t, take(t, l, agentTranscript(t, dir, "1-1", "")))
			assert.Equal(t, "plan T-1 retry", waiting(l))

			l = reopen(t, dir)
			assert.Equal(t, "plan T-1 retry", waiting(l))

			// The retry has files of its own.
			agent, err := l.Agent(nil)
			require.NoError(t, err)
			assert.Contains(t, agent.Prompt, agentFile(dir, "1-2.md"))

			if tc.retry != "" {
				writeFile(t, agentFile(dir, "1-2.json"), tc.retry)
			}

			require.Empty(t, take(t, l, agentTranscript(t, dir, "1-2", "")))
			assert.Equal(t, tc.next, waiting(l))
			assert.Equal(t, tc.want, l.Value())
			assert.Equal(t, tc.next, waiting(reopen(t, dir)))
		})
	}
}

func TestOpenRefusesResults(t *testing.T) {
	t.Parallel()

	const (
		plan    = `{"label": "plan T-1", "result": ` + planNote + `}`
		review  = `{"label": "review T-1", "result": ` + reviewNote + `}`
		nothing = `{"label": "plan T-1", "result": null}, {"label": "plan T-1 retry", "result": null}`
	)

	tests := map[string]string{
		"a surplus result":               plan + "," + review + "," + review,
		"a surplus result after a fault": nothing + "," + review,
		"another label":                  `{"label": "sync T-1", "result": ` + planNote + `}`,
		"another label without a result": `{"label": "sync T-1", "result": null}`,
		"a result without a field":       `{"label": "plan T-1", "result": {}}`,
		"a result with another type":     plan + `, {"label": "review T-1", "result": {"note": 1}}`,
	}
	for name, results := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, _ := start(t)
			text := strings.Replace(record(t, dir), `"results": []`, `"results": [`+results+`]`, 1)
			writeFile(t, filepath.Join(dir, "launch.json"), text)

			_, err := launch.Open(dir, twoSteps)
			require.ErrorIs(t, err, launch.ErrVersion)
			assert.Equal(t, text, record(t, dir))
		})
	}
}

func TestOpenErrors(t *testing.T) {
	t.Parallel()

	_, err := launch.Open(t.TempDir(), twoSteps)
	require.ErrorIs(t, err, launch.ErrNoLaunch)

	dir, _ := start(t)
	errLoop := errors.New("no such task")

	_, err = launch.Open(dir, func(given, launch.Ask) (verdict, error) { return verdict{}, errLoop })
	require.ErrorIs(t, err, errLoop)

	writeFile(t, filepath.Join(dir, "launch.json"), "{")

	_, err = launch.Open(dir, twoSteps)
	require.Error(t, err)
	require.NotErrorIs(t, err, launch.ErrNoLaunch)
	require.Error(t, launch.Begin(dir, given{}))
	assert.Equal(t, "{", record(t, dir))
}

// A loop that continues after an error cannot move the launch past the
// call that it waits for.
func TestOpenLoopThatDropsErrors(t *testing.T) {
	t.Parallel()

	careless := func(_ given, ask launch.Ask) (verdict, error) {
		for _, label := range []string{"first", "second"} {
			_, err := ask(launch.Call{Label: label, Schema: stepSchema})
			if !errors.Is(err, launch.ErrPending) && !errors.Is(err, launch.ErrVersion) {
				return verdict{}, fmt.Errorf("asking for %s: %w", label, err)
			}
		}

		return verdict{Status: "approved"}, nil
	}

	dir, _ := start(t)

	l, err := launch.Open(dir, careless)
	require.NoError(t, err)
	assert.Equal(t, "first", waiting(l))
	assert.Empty(t, l.Value())

	text := strings.Replace(record(t, dir), `[]`, `[{"label": "second", "result": null}]`, 1)
	writeFile(t, filepath.Join(dir, "launch.json"), text)

	_, err = launch.Open(dir, careless)
	require.ErrorIs(t, err, launch.ErrVersion)
}

func TestAgent(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		models map[string]string
		want   string
	}{
		"the model of the role":    {models: map[string]string{"plan role": "opus"}, want: "opus"},
		"the model of the session": {models: map[string]string{"review role": "opus"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)

			got, err := l.Agent(tc.models)
			require.NoError(t, err)

			want := launch.AgentInput{
				Description:  "plan T-1",
				SubagentType: "aven-worker",
				Model:        tc.want,
				Prompt: "Read the whole file " + agentFile(dir, "1-1.md") +
					", and carry out the assignment that it holds.",
			}
			assert.Equal(t, want, got)

			text, err := json.Marshal(got)
			require.NoError(t, err)
			assert.Equal(t, tc.want != "", strings.Contains(string(text), `"model"`))
		})
	}
}

// The launch module of the Python programs wrote the golden files for the
// call in testdata/call.json, before the port to Go. The directory of the
// task was "task", and the golden file names the check command of this
// program in place of the script.
func TestAgentWritesTheFilesOfThePythonModule(t *testing.T) {
	t.Parallel()

	var call struct {
		Label  string          `json:"label"`
		Role   string          `json:"role"`
		Prompt string          `json:"prompt"`
		Schema json.RawMessage `json:"schema"`
	}

	require.NoError(t, json.Unmarshal([]byte(readFile(t, "testdata/call.json")), &call))

	dir := t.TempDir()
	require.NoError(t, launch.Begin(dir, given{}))

	l, err := launch.Open(dir, func(_ given, ask launch.Ask) (verdict, error) {
		_, err := ask(launch.Call{
			Label:  call.Label,
			Role:   call.Role,
			Prompt: call.Prompt,
			Schema: string(call.Schema),
		})

		return verdict{}, err
	})
	require.NoError(t, err)

	_, err = l.Agent(nil)
	require.NoError(t, err)

	want := strings.ReplaceAll(readFile(t, "testdata/assignment.golden"), "task/agents/", dir+"/agents/")
	assert.Equal(t, want, readFile(t, agentFile(dir, "1-1.md")))
	assert.Equal(t, readFile(t, "testdata/schema.golden"), readFile(t, agentFile(dir, "1-1.schema.json")))
}

func TestAgentQuotesTheFileOfTheCheck(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "it's a run")
	require.NoError(t, launch.Begin(dir, given{Task: "T-1"}))

	_, err := reopen(t, dir).Agent(nil)
	require.NoError(t, err)

	quoted := strings.ReplaceAll(agentFile(dir, "1-1.json"), "'", `'"'"'`)
	assert.Contains(t, readFile(t, agentFile(dir, "1-1.md")), "run `aven-ultra check '"+quoted+"'`.")
}

func TestFinishIgnoresAnInvalidResult(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	before := record(t, dir)

	for _, result := range []string{"{", `{"note": " "}`} {
		writeFile(t, agentFile(dir, "1-1.json"), result)

		finished, err := l.Finish()
		require.NoError(t, err)
		assert.False(t, finished)
	}

	assert.Equal(t, before, record(t, dir))

	require.NoError(t, os.Remove(agentFile(dir, "1-1.json")))
	require.NoError(t, os.Mkdir(agentFile(dir, "1-1.json"), 0o755))

	_, err := l.Finish()
	require.Error(t, err)
}
