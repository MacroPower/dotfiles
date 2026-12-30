package closer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	// otherFailure is the error of an agent that no usage limit and no
	// expired login stopped.
	otherFailure = "API Error: Connection error."

	// limitStop and loginStop start the action of a run whose launches a
	// usage limit or an expired login stopped.
	limitStop = "Do not start an agent, because a usage limit stopped an agent"
	loginStop = "Do not start an agent, because an expired login stopped an agent"

	// reviewCall is the description of the first reviewer of the task ref.
	reviewCall = "review " + ref + " r1"
)

// stepImplemented returns the result of an implementer that finished.
func stepImplemented() implementation {
	return implementation{
		Status: statusImplemented, Summary: "a summary", Notes: "a note",
		Defects: []newTask{{Title: "a defect", Type: "fix", Description: "It breaks."}},
	}
}

// stepApproval returns the result of a reviewer without a finding.
func stepApproval() review {
	return review{Verdict: "approve", Findings: []finding{}, ImprovesBase: true}
}

// launchRecord returns the text of the launch.json file of the task ref.
func (f *fixture) launchRecord() string {
	f.t.Helper()

	return f.read(f.taskDir(ref), "launch.json")
}

// nextStop runs a next command that must print an empty list of agents, and
// it returns its action.
func (f *fixture) nextStop(flags ...string) string {
	f.t.Helper()

	out := f.call(append([]string{"next"}, flags...)...)
	require.JSONEq(f.t, "[]", out.stdout)

	return f.action(out.stderr)
}

// assertStop checks the parts of the action of a stop. resume.md gives the
// steps of every stop, so each action names it.
func (f *fixture) assertStop(action string, parts ...string) {
	f.t.Helper()

	for _, part := range append(parts, f.reference("resume.md")) {
		assert.Contains(f.t, action, part)
	}
}

func TestArgsResumesWithStoredText(t *testing.T) {
	t.Parallel()

	const reason = "the merge conflicts"

	both := map[string]string{summaryFile: "a summary\n", notesFile: "a note\n"}

	tests := map[string]struct {
		files map[string]string
		flags []string
		want  *resume

		// empty says that the branch of the task does not hold a commit.
		empty bool
	}{
		"both files": {
			files: both,
			want:  &resume{Round: 1, LastRound: 2, Summary: "a summary", Notes: "a note"},
		},
		"no file": {
			want: &resume{Round: 1, LastRound: 2},
		},
		"an empty notes file": {
			files: map[string]string{summaryFile: "a summary\n", notesFile: ""},
			want:  &resume{Round: 1, LastRound: 2, Summary: "a summary"},
		},
		"text of several paragraphs": {
			files: map[string]string{summaryFile: "one\n\ntwo\n", notesFile: "\nthree\nfour\n\n"},
			want:  &resume{Round: 1, LastRound: 2, Summary: "one\n\ntwo", Notes: "three\nfour"},
		},
		"--final": {
			files: both,
			flags: []string{"--final"},
			want:  &resume{Round: 1, LastRound: 1, Summary: "a summary", Notes: "a note"},
		},
		"--sync": {
			files: both,
			flags: []string{"--sync", reason},
			want:  &resume{Round: 1, LastRound: 2, Sync: reason, Summary: "a summary", Notes: "a note"},
		},
		"--sync and a branch without a commit": {
			files: both,
			flags: []string{"--sync", reason},
			empty: true,
			want:  &resume{Round: 1, LastRound: 2, Sync: reason, Summary: "a summary", Notes: "a note"},
		},
		// The task starts again at the implementer.
		"a branch without a commit": {files: both, empty: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first := f.running()

			if !tc.empty {
				f.commit(ref)
			}

			for file, text := range tc.files {
				f.write(text, f.taskDir(ref), file)
			}

			want := first.launchInput
			want.Task.Resume = tc.want

			// Each launch of a task keeps a result file of its own.
			require.Equal(t, filepath.Join(f.taskDir(ref), "result-1.json"), first.Result)

			want.Result = filepath.Join(f.taskDir(ref), "result-2.json")

			assert.Equal(t, want, f.one(f.cmd(append([]string{"args", ref}, tc.flags...)...)).launchInput)
		})
	}
}

// The text of an earlier attempt describes work that a new implementer
// replaces. An implementer can commit and stop before it stores its own
// text, and the relaunch after it must not carry the earlier text.
func TestLaunchAtImplementerRemovesStoredText(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		launch func(f *fixture)

		// commits says that the branch holds a commit before the launch.
		commits bool

		// keeps says that the launch does not start at the implementer.
		keeps bool
	}{
		"args on a branch without a commit": {
			launch: func(f *fixture) { f.cmd("args", ref) },
		},
		"next after the task returns to pending": {
			commits: true,
			launch: func(f *fixture) {
				f.set(ref, stateNoted)
				f.set(ref, statePending)
				require.Equal(f.t, []string{ref}, f.next())
			},
		},
		"args on a branch with a commit": {
			commits: true,
			launch:  func(f *fixture) { f.cmd("args", ref) },
			keeps:   true,
		},
		"--sync on a branch without a commit": {
			launch: func(f *fixture) { f.cmd("args", ref, "--sync", "the merge conflicts") },
			keeps:  true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.running()

			if tc.commits {
				f.commit(ref)
			}

			f.write("an earlier attempt\n", f.taskDir(ref), summaryFile)
			f.write("its caveat\n", f.taskDir(ref), notesFile)
			tc.launch(f)
			assert.Equal(t, tc.keeps, has(f.taskDir(ref), summaryFile))
			assert.Equal(t, tc.keeps, has(f.taskDir(ref), notesFile))
			f.commit(ref)

			want := &resume{Round: 1, LastRound: 2}
			if tc.keeps {
				want.Summary, want.Notes = "an earlier attempt", "its caveat"
			}

			assert.Equal(t, want, f.one(f.cmd("args", ref)).Task.Resume)
		})
	}
}

func TestStepRunsLaunchFromFirstAgentToResult(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running()

	out := f.ended(first.agent, stepImplemented(), "")
	assert.Equal(t, "Start the agent, and pass each field of the object to the Agent tool as it stands."+
		" Then end the turn.", f.action(out))

	reviewer := f.one(out).agent
	assert.Equal(t, reviewCall, reviewer.Description)

	out = f.ended(reviewer, stepApproval(), "")
	assert.True(t, strings.HasPrefix(f.action(out), "Land the task: run `aven-ultra close land "+ref), out)

	var printed, stored result

	require.NoError(t, json.Unmarshal([]byte(object(out)), &printed))
	assert.Equal(t, result{
		Status: statusApproved, Ref: ref, Title: "t", Summary: "a summary", Notes: "a note", File: first.Result,
		Defects: stepImplemented().Defects, Followups: []newTask{}, Findings: []finding{}, Rounds: 1,
	}, printed)

	// The file command reads the entries from the file of the result.
	f.decode(&stored, first.Result)
	assert.Equal(t, printed.Defects, stored.Defects)

	// The task waits for the action. So another call prints the same
	// result, such as in another session.
	assert.Equal(t, out, f.cmd("step", ref))
	assert.Equal(t, out, f.ended(reviewer, nil, ""))
}

func TestAgentReadsItsAssignmentFromFile(t *testing.T) {
	t.Parallel()

	// The orchestrator passes the object on, so the object holds only fields
	// of the Agent tool and no text of the assignment.
	f := newFixture(t)
	f.init()
	f.triage(row(ref))

	out := f.cmd("next")

	var printed []map[string]any

	require.NoError(t, json.Unmarshal([]byte(out), &printed))
	require.Len(t, printed, 1)
	assert.Len(t, printed[0], 3)

	agent := f.launches(out)[0].agent
	file := resultFile(t, agent)
	assert.Equal(t, launch.AgentInput{
		Description: "impl " + ref, SubagentType: launch.AgentType,
		Prompt: "Read the whole file " + strings.TrimSuffix(file, ".json") +
			".md, and carry out the assignment that it holds.",
	}, agent)

	held, err := launch.Open(f.taskDir(ref), closeTask)
	require.NoError(t, err)

	call, waits := held.Call()
	require.True(t, waits)

	text := f.read(strings.TrimSuffix(file, ".json") + ".md")
	assert.True(t, strings.HasPrefix(text, strings.TrimSpace(call.Prompt)))
	assert.Contains(t, text, "run `aven-ultra check "+file+"`")

	// An agent must not learn that a review is the last one, and the label
	// of a call can say so.
	assert.NotContains(t, text, call.Label)

	_, schema, _ := strings.Cut(text, "```json\n")
	schema, _, _ = strings.Cut(schema, "\n```")
	assert.JSONEq(t, call.Schema, schema)

	// The check command reads the schema of the implementer.
	f.write(`{"status": "done", "summary": "s", "notes": 1, "defects": []}`, file)

	faults, err := launch.Check(file)
	require.NoError(t, err)
	assert.Equal(t, []string{
		`the result.status must be one of "implemented", "abandoned", "obsolete"`,
		"the result.notes must have the type string",
	}, faults)

	f.encode(stepImplemented(), file)

	faults, err = launch.Check(file)
	require.NoError(t, err)
	assert.Empty(t, faults)
}

func TestStepGivesAgentWithoutValidResultOneRetry(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		value   any
		failure string
	}{
		"no result":    {},
		"an API error": {failure: otherFailure},
		"a result that does not match the schema": {value: map[string]string{"status": statusImplemented}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first := f.running().agent

			retry := f.one(f.ended(first, tc.value, tc.failure)).agent
			assert.Equal(t, "impl "+ref+" retry", retry.Description)
			assert.NotEqual(t, first.Prompt, retry.Prompt)

			out := f.ended(retry, tc.value, tc.failure)

			var ended result

			require.NoError(t, json.Unmarshal([]byte(object(out)), &ended))
			assert.Equal(t, statusError, ended.Status)
			assert.Contains(t, f.action(out), "run `aven-ultra close args "+ref+"`")
			assert.Equal(t, stateInflight, f.task(ref).State)
		})
	}
}

// The state counts each relaunch after an unconverged result, so the
// relaunches of a task that does not converge end.
func TestRelaunchesForTestedFixesEnd(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	started := f.running("--rounds", "1")
	f.commit(ref)

	open := review{Verdict: "changes", Findings: []finding{loopTested()}}

	// finish ends each agent of a launch, and it returns the action of the
	// unconverged result.
	finish := func(agent launch.AgentInput) string {
		for {
			var value any

			switch role, _, _ := strings.Cut(agent.Description, " "); role {
			case "impl":
				value = stepImplemented()
			case "sync":
				value = loopSync(statusSynced)
			case "fix":
				value = loopRepair(1)
			default:
				value = open
			}

			out := f.ended(agent, value, "")

			var ended result

			require.NoError(t, json.Unmarshal([]byte(object(out)), &ended))

			if ended.Status != "" {
				require.Equal(t, statusUnconverged, ended.Status)

				_, action, _ := strings.Cut(out, "\nACTION ")

				return action
			}

			agent = f.one(out).agent
		}
	}

	action := finish(started.agent)

	for n := range maxRepairs {
		assert.Equal(t, n, f.task(ref).Repairs)

		args := relaunchArgs(t, action)
		again := f.one(f.cmd(args...))
		assert.Equal(t, n+1, f.task(ref).Repairs)
		assert.Equal(t, n+1, again.Task.Repairs)
		assert.Equal(t, args[3], again.Task.Resume.Sync)

		// Only a relaunch after an unconverged result counts.
		again = f.one(f.cmd(args...))
		assert.Equal(t, n+1, again.Task.Repairs)

		action = finish(again.agent)
	}

	assert.Equal(t, loopNote, strings.TrimSpace(action))
}

// Args repairs a launch that another version of the program started, so that
// relaunch does not use up one of the relaunches for tested fixes.
func TestRelaunchOfUnreadableLaunchDoesNotCount(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running()
	f.commit(ref)
	f.write(
		`{"number": 1, "input": {}, "results": [{"label": "other", "result": null}]}`,
		f.taskDir(ref), "launch.json",
	)

	again := f.one(f.cmd("args", ref))
	assert.Zero(t, again.Task.Repairs)
	assert.Zero(t, f.task(ref).Repairs)
}

func TestStepTakesResultOfAgentThatAnErrorEnded(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	assert.Equal(t, reviewCall, f.one(f.ended(f.running().agent, stepImplemented(), limitText)).agent.Description)
	assert.Empty(t, f.status("usage limit"))
}

// Claude Code can notify the caller again about an agent that ended, and an
// agent of an earlier launch can still run.
func TestStepIgnoresNotificationOfAnotherAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent
	reviewer := f.one(f.ended(first, stepImplemented(), "")).agent
	f.commit(ref)

	relaunched := f.one(f.cmd("args", ref)).agent
	before := f.launchRecord()

	for _, agent := range []launch.AgentInput{first, reviewer} {
		out := f.ended(agent, stepApproval(), limitText)
		assert.Contains(t, out, "does not wait for that agent")
		assert.Equal(t, "End the turn, because the agent of the task wakes you when it ends.", f.action(out))
	}

	assert.Equal(t, before, f.launchRecord())
	assert.Empty(t, f.status("usage limit"))
	assert.Equal(t, relaunched, f.one(f.cmd("step", ref)).agent)
}

// Claude Code notifies the caller each time that an agent ends a turn, also
// when a command of the agent still runs.
func TestStepWaitsForAgentThatDidNotEnd(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	agent := f.running().agent
	before := f.launchRecord()

	output := f.transcript(agent, "")
	text := f.read(output) +
		`{"type": "user", "message": {"content": "started"}, "toolUseResult": {"backgroundTaskId": "b1"}}` + "\n" +
		`{"type": "assistant", "message": {"stop_reason": "end_turn", "content": "waiting"}}` + "\n"
	f.write(text, output)

	step := "`aven-ultra close step " + ref + " " + output

	out := f.cmd("step", ref, output)
	assert.Contains(t, out, ref+": the agent has not ended, so the command changed nothing\n")
	assert.Contains(t, f.action(out), "End the turn. The agent notifies you again when it ends.")
	assert.Contains(t, f.action(out), step+" --error TEXT`")
	assert.Equal(t, before, f.launchRecord())

	// The agent ended after its command, and the command of its own agent
	// still runs.
	inner := f.write(text, f.tmp, "inner.output")
	f.write(f.read(f.transcript(agent, ""))+
		`{"type": "user", "message": {"content": "started"}, "toolUseResult": {"status": "async_launched",`+
		` "agentId": "a1", "description": "build", "outputFile": "`+inner+`"}}`+"\n"+
		`{"type": "assistant", "message": {"stop_reason": "end_turn", "content": "waiting"}}`+"\n", output)

	out = f.cmd("step", ref, output)
	assert.Contains(t, f.action(out), `"build". After each one, run `+step+"` again.")
	assert.Equal(t, before, f.launchRecord())

	// The agent finished.
	f.encode(stepImplemented(), resultFile(t, agent))
	assert.Equal(t, reviewCall, f.one(f.cmd("step", ref, output)).agent.Description)
}

func TestStepContinuesInterruptedLaunch(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent

	// The agent did not finish, so a new session starts it again.
	assert.Equal(t, first, f.one(f.cmd("step", ref)).agent)

	// The agent finished before the session ended.
	f.encode(stepImplemented(), resultFile(t, first))

	reviewer := f.one(f.cmd("step", ref)).agent
	assert.Equal(t, reviewCall, reviewer.Description)
	assert.Equal(t, reviewer, f.one(f.cmd("step", ref)).agent)
}

func TestStepNeedsErrorForOutputWithoutTranscript(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running()

	file := f.write("", f.tmp, "empty.output")

	assert.Contains(t, f.refused("step", ref, file), "Run the command again with --error")
	assert.Contains(t, f.action(f.cmd("step", ref, file, "--error", "failed: "+limitText)), limitStop)
	f.cmd("next", "--usage-reset")

	retry := f.one(f.cmd("step", ref, file, "--error", "")).agent
	assert.Equal(t, "impl "+ref+" retry", retry.Description)

	// A valid result does not need an error.
	f.encode(stepImplemented(), resultFile(t, retry))
	assert.Equal(t, reviewCall, f.one(f.cmd("step", ref, file)).agent.Description)
}

func TestStepRefusalsChangeNothing(t *testing.T) {
	t.Parallel()

	const otherVersion = "another version of the skill started the launch"

	recorded := func(label string, value any) map[string]any {
		return map[string]any{"label": label, "result": value}
	}
	obsolete := stepImplemented()
	obsolete.Status = statusObsolete

	tests := map[string]struct {
		// args follow the name of the command. The default is the ref.
		args []string

		// change changes the launch.json file of the task.
		change func(record map[string]any)
		want   string
	}{
		"an output file that does not exist": {
			args: []string{ref, "/missing"},
			want: "/missing does not exist",
		},
		"a task that the run does not hold": {
			args: []string{"APP-0009"},
			want: "unknown task APP-0009",
		},
		// Another version of the skill can start other agents.
		"a result of another agent": {
			change: func(record map[string]any) { record["results"] = []any{recorded("plan", stepImplemented())} },
			want:   otherVersion,
		},
		"a result that does not match the schema": {
			change: func(record map[string]any) {
				record["results"] = []any{recorded("impl "+ref, map[string]string{"status": statusImplemented})}
			},
			want: "Relaunch the task with aven-ultra close args " + ref,
		},
		"a result after the end of the launch": {
			change: func(record map[string]any) {
				record["results"] = []any{recorded("impl "+ref, obsolete), recorded(reviewCall, stepApproval())}
			},
			want: otherVersion,
		},
		// The directory of a task moves to a new run.
		"a launch of another run": {
			change: func(record map[string]any) {
				if input, ok := record["input"].(map[string]any); ok {
					input["run"] = "/earlier"
				}
			},
			want: "it belongs to the run at /earlier",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.running()

			if tc.change != nil {
				var record map[string]any

				f.decode(&record, f.taskDir(ref), "launch.json")
				tc.change(record)
				f.encode(record, f.taskDir(ref), "launch.json")
			}

			args := tc.args
			if args == nil {
				args = []string{ref}
			}

			state, record := f.read(f.run, stateFile), f.launchRecord()

			assert.Contains(t, f.refused(append([]string{"step"}, args...)...), tc.want)
			assert.Equal(t, state, f.read(f.run, stateFile))
			assert.Equal(t, record, f.launchRecord())
		})
	}
}

func TestStepRefusesTaskWithoutLaunch(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running()
	require.NoError(t, os.Remove(filepath.Join(f.taskDir(ref), "launch.json")))
	assert.Contains(t, f.refused("step", ref), "holds no launch.json")
}

func TestStepRefusesTaskThatIsNotInflight(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	agent := f.running().agent
	f.set(ref, stateApproved)

	state, record := f.read(f.run, stateFile), f.launchRecord()

	assert.Contains(t, f.refused("step", ref, f.transcript(agent, "")), ref+" is approved")
	assert.Equal(t, state, f.read(f.run, stateFile))
	assert.Equal(t, record, f.launchRecord())
}

func TestExpiredLoginStopsLaunchesUntilSignIn(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent
	f.triage(row(otherRef))

	out := f.ended(first, nil, loginText)
	assert.Contains(t, out, ref+" remains inflight, and it waits for the agent impl")

	action := f.action(out)
	f.assertStop(action, loginStop, loginText, "ask the user to run `/login`", "`aven-ultra close next --signed-in`")

	// The reset of a usage limit does not renew the login.
	assert.Equal(t, action, f.nextStop())
	assert.Equal(t, action, f.nextStop("--usage-reset"))
	assert.Contains(t, f.refused("args", ref), loginStop)
	assert.Equal(t, []string{loginText}, f.status("expired login"))
	assert.Equal(t, action, f.action(f.cmd("status")))

	// The stopped agent starts again beside the pending task, and the stop
	// does not count as an attempt of the agent.
	started := f.launches(f.cmd("next", "--signed-in"))
	require.Len(t, started, 2)
	assert.Equal(t, first, started[0].agent)
	assert.Equal(t, otherRef, started[1].Task.Ref)
	assert.Empty(t, f.status("expired login"))
	assert.Empty(t, f.next())
}

func TestUsageLimitStopsLaunchesUntilReset(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent
	f.triage(row(otherRef))

	action := f.action(f.ended(first, nil, limitText))
	f.assertStop(action, limitStop, limitText, "on the model "+modelID, "`aven-ultra close next --usage-reset`")
	assert.Equal(t, action, f.nextStop())

	before := f.read(f.run, stateFile)

	assert.Contains(t, f.refused("args", ref), limitStop)
	assert.Equal(t, before, f.read(f.run, stateFile))
	assert.Equal(t, action, f.action(f.cmd("step", ref)))

	status := f.cmd("status")
	assert.Equal(t, []string{limitText + " model=" + modelID}, prefixed(status, "usage limit: "))
	assert.Regexp(t, `(?m)^inflight `+ref+` \S+ waits for next \|`, status)
	assert.Equal(t, action, f.action(status))

	out := f.call("next", "--usage-reset")
	started := f.launches(out.stdout)
	require.Len(t, started, 2)
	assert.Equal(t, first, started[0].agent)
	assert.Equal(t, otherRef, started[1].Task.Ref)
	assert.Contains(t, f.action(out.stderr), "Start one agent per object")

	status = f.cmd("status")
	assert.Empty(t, prefixed(status, "usage limit: "))
	assert.NotContains(t, status, "waits for next")
}

// The check of the limit needs a login, so the login comes first, whichever
// error the run recorded last.
func TestUsageLimitOutlastsExpiredLogin(t *testing.T) {
	t.Parallel()

	for name, failures := range map[string][]string{
		"the login last": {limitText, loginText},
		"the limit last": {loginText, limitText},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first := f.running().agent
			f.ended(first, nil, failures[0])
			assert.Contains(t, f.action(f.ended(first, nil, failures[1])), loginStop)
			assert.Contains(t, f.nextStop("--signed-in"), limitStop)

			started := f.launches(f.cmd("next", "--usage-reset"))
			require.Len(t, started, 1)
			assert.Equal(t, first, started[0].agent)
		})
	}
}

// A limit can cover one model only, so the agent of another task can finish
// after the run recorded the limit.
func TestLaunchThatContinuesDuringLimitWaitsWithItsNextAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent
	f.triage(row(otherRef))

	other := f.launches(f.cmd("next"))
	require.Len(t, other, 1)
	f.ended(first, nil, limitText)

	out := f.ended(other[0].agent, stepImplemented(), "")
	assert.Contains(t, out, "waits for the agent review "+otherRef+" r1")
	assert.Contains(t, f.action(out), limitStop)

	started := f.launches(f.cmd("next", "--usage-reset"))
	require.Len(t, started, 2)
	assert.Equal(t, "review "+otherRef+" r1", started[0].agent.Description)
	assert.Equal(t, first, started[1].agent)
}

func TestApprovedTaskLandsDuringUsageLimit(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running().agent
	f.triage(row(otherRef))
	f.set(otherRef, stateApproved)
	f.ended(first, nil, limitText)

	action := f.action(f.cmd("status"))
	assert.True(t, strings.HasPrefix(action, "Land each approved task"), action)
	assert.Contains(t, action, limitStop)
}

func TestNotedTaskDoesNotStartAfterReset(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.ended(f.running().agent, nil, limitText)
	f.set(ref, stateNoted)
	assert.Empty(t, f.next("--usage-reset"))
}

func TestNewRunTakesUsageLimitAndExpiredLogin(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first, second := f.earlierSkillRun([]string{ref})
	agent := first.one(first.cmd("step", ref)).agent
	first.ended(agent, nil, limitText)
	first.ended(agent, nil, loginText)

	second.init()
	assert.Contains(t, second.cmd("status"), loginStop)
	assert.Contains(t, second.nextStop("--signed-in"), limitStop)

	// The launch names the directory of the earlier run, so only the args
	// command starts the task again.
	assert.Empty(t, second.next("--usage-reset"))
	assert.Contains(t, second.refused("step", ref), "Relaunch the task with aven-ultra close args "+ref)
	assert.Equal(t, second.run, second.one(second.cmd("args", ref)).Run)
}
