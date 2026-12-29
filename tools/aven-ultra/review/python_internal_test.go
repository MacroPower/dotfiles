package review

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "embed"
)

// pythonRun holds the files of a run that the Python script of the skill
// started, before the port to Go. @tmp@ stands for the directory of the
// test. In that run:
//
//   - A usage limit stopped the first reviser of APP-0001.
//   - The review of APP-0002 passed, and it handed a fix to APP-0004.
//   - APP-0003 waits for a free slot.
//   - The orchestrator answered the question of APP-0004.
//
//go:embed testdata/python-run.json
var pythonRun string

func TestRunOfPythonScriptContinues(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	var files map[string]json.RawMessage

	require.NoError(t, json.Unmarshal([]byte(strings.ReplaceAll(pythonRun, "@tmp@", f.tmp)), &files))
	f.write(string(files["aven.json"]), f.tmp, "aven.json")
	f.encode(map[string]string{"run": f.run, "host": "h", "repo": f.repo}, f.recordPath())
	f.write(string(files["state.json"]), f.run, "state.json")
	f.write(string(files["tasks/APP-0001/launch.json"]), f.run, "tasks", "APP-0001", "launch.json")

	f.session = "go"

	out := f.cmd("status")
	assert.Contains(t, out, "\nmodels: reviser=opus\nsession: python (another session)\nusage limit: "+limitText+
		" model="+modelID+"\ntasks: pending=2 inflight=1 waiting=0 reviewed=1 closed=0 noted=0\n")
	assert.Contains(
		t,
		out,
		"\nask A2 open proposal APP-0004: priority low\nask A3 open issue APP-0004: \"Docs name a removed"+
			" flag\" type=docs description="+f.run+"/tasks/APP-0004/issues/1.md\nask A1 answered by the orchestrator APP-0004:"+
			" \"Should the client retry?\" answer=\"Retry\"\nACTION Do not start an agent",
	)

	// The launch continues at the agent that the limit stopped.
	found := f.launch("--usage-reset")
	assert.Equal(t, []string{"APP-0001", "APP-0004", "APP-0003"}, refs(found))
	assert.Equal(t, "revise APP-0001 r1", found[0].agent.Description)
	assert.Equal(t, "opus", found[0].agent.Model)
	assert.Contains(t, found[0].agent.Prompt, "/agents/1-2.md")
	assert.Equal(t, &resume{
		Round:   2,
		Answers: []userAnswer{},
		Orchestrated: []orchestratorAnswer{
			{Question: "Should the client retry?", Answer: "Retry", Reason: "The session knows it."},
		},
		Fixes:    []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}},
		Asked:    []string{"Should the client retry?"},
		Reported: []string{"Docs name a removed flag"},
	}, found[1].Task.Resume)

	agent := f.one(f.ended(found[0].agent, repaired("s"), "")).agent
	assert.Contains(t, f.ended(agent, approval(), ""), "RESULT APP-0001 reviewed review=1\n")
}
