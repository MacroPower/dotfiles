package review

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

func TestNextPrintsFirstAgentOfLaunch(t *testing.T) {
	t.Parallel()

	const title = `A "quoted" title with <, >, and &`

	f := newGitFixture(t)
	f.task("APP-0001", stubTask{Title: title})
	f.init("--rounds", "4", "--model", "reviewer=opus", "--model", "default=fable")

	found, action := f.launches(f.cmd("next"))
	assert.Contains(t, action, "pass each field of its object to the Agent tool")
	require.Len(t, found, 1)

	l := found[0]
	wt := f.worktree("APP-0001")
	dir := filepath.Dir(wt)
	assert.Equal(t, launchInput{
		Run: f.run, Repo: f.repo, Base: "main", Rounds: 4,
		Task: launchTask{Ref: "APP-0001", Title: title, Dir: dir, Worktree: wt},
	}, l.launchInput)
	assert.Equal(t, launch.AgentInput{
		Description: "review APP-0001 r1", SubagentType: launch.AgentType, Model: "opus",
		Prompt: "Read the whole file " + dir + "/agents/1-1.md, and carry out the assignment that it holds.",
	}, l.agent)

	assignment := f.read(dir, "agents", "1-1.md")
	assert.Contains(t, assignment, "You are an adversarial reviewer of one tracked task. Task APP-0001: \""+title+"\"")
	assert.Contains(t, assignment, "`aven-ultra check "+dir+"/agents/1-1.json`")

	assert.Equal(t, "x\n", f.read(wt, "f"))
	assert.Equal(t, "context APP-0001\ndescription of APP-0001\n", f.read(dir, "before.md"))

	head := exec.CommandContext(t.Context(), gitPath, "symbolic-ref", "-q", "HEAD")
	head.Dir = wt
	head.Env = gitEnv()
	require.Error(t, head.Run(), "the worktree must have a detached HEAD")
	assert.Equal(t, 1, head.ProcessState.ExitCode())

	// A sandboxed command cannot write the worktree records of the main
	// checkout, so the worktree belongs to a clone of its own.
	assert.False(t, has(f.repo, ".git", "worktrees"))

	// The launch does not write an aven field.
	assert.Empty(t, f.ran("edit"))
	assert.Equal(t, "todo", f.shown("APP-0001").Status)
}

func TestFailedCopyOfOriginalRepeats(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.init()

	before := filepath.Join(f.run, "tasks", "APP-0001", "before.md")

	f.failNext("context")
	assert.Contains(t, f.refused("next"), "aven context")
	assert.False(t, has(before))

	f.launchOne()
	assert.Equal(t, "context APP-0001\ndescription of APP-0001\n", f.read(before))
}

func TestEachLaunchCutsWorktreeFromBase(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.start("APP-0001")

	wt := f.worktree("APP-0001")
	f.write("an agent left this file\n", wt, "left")
	f.write("y\n", f.repo, "g")
	require.NoError(t, git(f.repo, "add", "g"))
	require.NoError(t, git(f.repo, "commit", "-q", "-m", "second"))

	f.cmd("relaunch", "APP-0001")
	assert.False(t, has(wt, "left"))
	assert.True(t, has(wt, "g"))

	// git does not know a directory that an earlier removal left in part.
	require.NoError(t, git(f.clone(), "worktree", "remove", "--force", wt))
	f.write("a part\n", wt, "left")
	f.cmd("relaunch", "APP-0001")
	assert.False(t, has(wt, "left"))
	assert.True(t, has(wt, "g"))
}

// clone returns the path of the work clone.
func (f *fixture) clone() string {
	f.t.Helper()

	found, err := filepath.Glob(filepath.Join(f.tmp, "runs", skillName, "work", "*", "repo.git"))
	require.NoError(f.t, err)
	require.Len(f.t, found, 1)

	return found[0]
}

func TestLaunchOutputHoldsNoTaskText(t *testing.T) {
	t.Parallel()

	// The orchestrator reads this output, and the texts of the fixes of
	// one task can take many kilobytes.
	f := started(t, "APP-0001", "APP-0002")
	long := fix{Ref: "APP-0002", Problem: strings.Repeat("p", 5000), Fix: strings.Repeat("f", 5000)}
	f.result("APP-0001", approvedWith(long))
	f.result("APP-0002", approved())

	for _, args := range [][]string{{"next"}, {"relaunch", "APP-0002"}} {
		out := f.cmd(args...)
		assert.Less(t, len(strings.ReplaceAll(out, f.tmp, "")), 500, out)
		assert.NotContains(t, out, "title of")
		assert.Contains(t, f.action(out), "to the Agent tool as it stands")
		assert.Equal(t, long.Fix, f.one(out).Task.Resume.Fixes[0].Fix)
	}
}

func TestStatusInAnotherSessionContinuesInflightTasks(t *testing.T) {
	t.Parallel()

	// The agents of the first session ended with it, so its inflight tasks
	// never wake the second session.
	f := newFixture(t)
	f.session = "first"
	f.task("APP-0001")
	f.init()

	first := f.launchOne().agent
	assert.NotContains(t, f.cmd("status"), "Another session")

	f.session = "second"

	action := f.next()
	assert.Regexp(t, `^Another session started the inflight tasks\.`, action)
	assert.Contains(t, action, "run `aven-ultra review step <ref>` for each of them")
	assert.Contains(t, action, f.reference("resume.md"))
	assert.Equal(t, first, f.waiting("APP-0001"))
	assert.NotContains(t, f.cmd("status"), "Another session")
}

func TestAnotherSessionChecksStopBeforeItContinuesTasks(t *testing.T) {
	t.Parallel()

	// An agent fails at a recorded limit and with an expired login. So the
	// session first waits for the end of each of them.
	tests := map[string]struct {
		failures []string
		flags    []string
		paused   bool
	}{
		"limit":           {failures: []string{limitText}, flags: []string{"--usage-reset"}},
		"login":           {failures: []string{loginText}, flags: []string{"--signed-in"}},
		"limit and login": {failures: []string{limitText, loginText}, flags: []string{"--signed-in", "--usage-reset"}},
		"paused": {
			failures: []string{limitText, loginText}, flags: []string{"--signed-in", "--usage-reset"}, paused: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.session = "first"
			f.start("APP-0001", "APP-0002")

			for _, failure := range tc.failures {
				f.stopped("APP-0001", failure)
			}

			if tc.paused {
				f.cmd("pause")
			}

			f.session = "second"

			// A next command without a flag does not change the steps.
			for _, command := range []string{"status", "next", "status"} {
				action := f.action(f.cmd(command))
				assert.Contains(t, action, "Do not start an agent")
				assert.NotContains(t, action, "aven-ultra review step")
			}

			var (
				found  []launched
				action string
			)

			for _, flag := range tc.flags {
				assert.Equal(t, "first", f.state().Session)

				found, action = f.launches(f.cmd("next", flag))
			}

			// The stopped agent starts again, and the action names the other
			// task, because no notification comes for it.
			assert.Equal(t, []string{"APP-0001"}, refs(found))
			assert.Contains(t, action, "Another session started APP-0002.")
			assert.Contains(t, action, "`aven-ultra review step <ref>`")
			assert.Equal(t, "second", f.state().Session)
			f.waiting("APP-0002")
		})
	}
}

func TestNextInAnotherSessionRecordsThatSession(t *testing.T) {
	t.Parallel()

	// Without the record, status in the second session asks for a second
	// agent of each task that the session started.
	f := newFixture(t)
	f.session = "first"
	f.start("APP-0001")
	f.result("APP-0001", approved())
	f.task("APP-0002")

	f.session = "second"
	f.launchOne()
	assert.Equal(t, "second", f.state().Session)

	f.session = "third"
	_, action := f.launches(f.cmd("next"))
	assert.Regexp(t, `^Another session started APP-0002\. .* Then: End the turn\.`, action)
	assert.Equal(t, "third", f.state().Session)
	assert.NotContains(t, f.cmd("status"), "Another session started")
}

func TestRelaunch(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.stopped("APP-0001", limitText)
	assert.Contains(t, f.refused("relaunch", "APP-0001"), "a usage limit stopped")

	again := f.launchOne("--usage-reset")
	assert.Contains(t, again.agent.Prompt, "/1-1.md")
	assert.Contains(t, f.one(f.cmd("relaunch", "app-0001")).agent.Prompt, "/2-1.md")

	f.result("APP-0001", approved())
	assert.Contains(t, f.refused("relaunch", "APP-0001"), "APP-0001 is reviewed")
	assert.Contains(t, f.refused("relaunch", "APP-0002"), "the run does not hold APP-0002")
}

func TestRelaunchRefusesTaskThatMoved(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.move("APP-0001")

	err := f.refused("relaunch", "APP-0001")
	assert.Contains(t, err, "APP-0001 moved to the project other")
	assert.Contains(t, err, "set APP-0001 noted")
	f.cmd("set", "APP-0001", "noted", "--note", "the task moved")
	assert.Equal(t, stateNoted, f.states()["APP-0001"])
	assert.Contains(t, f.refused("set", "APP-0001", "noted", "--note", "x"), "APP-0001 is already noted")
}

// approval is the result of a reviewer without a finding.
func approval() review {
	return review{Verdict: "approve", Findings: []finding{}, Issues: []issue{}, Fixes: []fix{}}
}

// reported returns the result of a reviewer with findings.
func reported(findings ...finding) review {
	r := approval()
	r.Verdict = "changes"
	r.Findings = findings

	return r
}

// repaired returns the result of a reviser that fixed the first finding.
func repaired(summary string, change ...func(r *revision)) revision {
	r := revision{
		Responses: []response{{Finding: 1, Action: "fixed", Detail: "d"}},
		Summary:   summary,
		Questions: []question{},
		Issues:    []issue{},
		Fixes:     []fix{},
		Changes:   []string{},
	}
	for _, edit := range change {
		edit(&r)
	}

	return r
}

func TestStepTakesLaunchToItsResult(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.init("--model", "reviser=opus")

	out := f.ended(f.launchOne().agent, reported(majorFinding()), "")
	assert.Regexp(t, `^Start the agent of the AGENT line.* Then end the turn\.$`, f.action(out))

	agent := f.one(out).agent
	assert.Equal(t, []string{"revise APP-0001 r1", "opus"}, []string{agent.Description, agent.Model})

	edited := repaired("It holds.", func(r *revision) { r.Changes = []string{"Title: a"} })
	agent = f.one(f.ended(agent, edited, "")).agent
	assert.Equal(t, []string{"review APP-0001 r2", ""}, []string{agent.Description, agent.Model})

	out = f.ended(agent, approval(), "")
	assert.Equal(t, "RESULT APP-0001 reviewed review=1\nACTION The run has ended. Write the report.\n", out)
	assert.Equal(t, []string{"Review 1 passed.", "The review changed this task:\n\n- Title: a"}, f.notes("APP-0001"))

	var res result

	f.decode(&res, f.run, "tasks", "APP-0001", "result-1.json")
	assert.Equal(t, statusApproved, res.Status)
	assert.Equal(t, 2, res.Rounds)

	// The task has settled, so another notification changes nothing.
	err := f.refused("step", "APP-0001", f.transcript(agent.Prompt, ""))
	assert.Contains(t, err, "takes only an inflight task")
	assert.Len(t, f.notes("APP-0001"), 2)
}

func TestAgentWithoutValidResultGetsOneRetry(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		value   any
		failure string
	}{
		"no result":                   {},
		"an API error":                {failure: "API Error: Connection error."},
		"a result without its fields": {value: map[string]string{"verdict": "approve"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")

			agent := f.one(f.ended(f.waiting("APP-0001"), tc.value, tc.failure)).agent
			assert.Equal(t, "review APP-0001 r1 retry", agent.Description)

			out := f.ended(agent, tc.value, tc.failure)
			assert.Contains(t, out, "RESULT APP-0001 pending, for one relaunch\n")
			assert.Empty(t, f.notes("APP-0001"))
		})
	}
}

func TestNotificationOfEarlierLaunchChangesNothing(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	earlier := f.waiting("APP-0001")
	f.cmd("relaunch", "APP-0001")

	out := f.ended(earlier, approval(), limitText)
	assert.Contains(t, out, "does not wait for that agent, so the command changed nothing\n")
	assert.Contains(t, f.action(out), "End the turn. 1 agent runs")
	assert.NotContains(t, f.cmd("status"), "usage limit")
}

// Claude Code notifies the caller each time that an agent ends a turn, also
// when a command of the agent still runs.
func TestStepWaitsForAgentThatDidNotEnd(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	agent := f.waiting("APP-0001")
	output := f.transcript(agent.Prompt, "")
	f.write(f.read(output)+
		`{"type": "user", "message": {"content": "started"}, "toolUseResult": {"backgroundTaskId": "b1"}}`+"\n"+
		`{"type": "assistant", "message": {"stop_reason": "end_turn", "content": "waiting"}}`+"\n", output)

	out := f.cmd("step", "APP-0001", output)
	assert.Contains(t, out, "APP-0001: the agent has not ended, so the command changed nothing\n")
	assert.Contains(t, f.action(out), "run `aven-ultra review step APP-0001 "+output+" --error TEXT`")
	assert.Contains(t, f.action(out), "End the turn. 1 agent runs")
	assert.Equal(t, agent, f.waiting("APP-0001"))

	assert.Contains(t, f.cmd("step", "APP-0001", output, "--error", "was stopped"), "review APP-0001 r1 retry")
}

func TestStepRefusesMissingFileAndBrokenLaunch(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	missing := filepath.Join(f.tmp, "missing.output")
	assert.Contains(t, f.refused("step", "APP-0001", missing), missing+" does not exist. Pass the path that the"+
		" <output-file> tag")

	// A transcript that Claude Code no longer holds needs the text of the
	// notification.
	empty := f.write("", f.tmp, "empty.output")
	assert.Contains(t, f.refused("step", "APP-0001", empty), "--error")
	assert.Contains(t, f.cmd("step", "APP-0001", empty, "--error", ""), "review APP-0001 r1 retry")

	record := f.read(f.run, "tasks", "APP-0001", "launch.json")
	f.write(strings.Replace(record, `"review APP-0001 r1"`, `"plan"`, 1), f.run, "tasks", "APP-0001", "launch.json")

	err := f.refused("step", "APP-0001")
	assert.Contains(t, err, "another version of the skill started the launch")
	assert.Contains(t, err, "`aven-ultra review relaunch APP-0001`")
	assert.Equal(t, stateInflight, f.states()["APP-0001"])
}

func TestStopDoesNotCountAsError(t *testing.T) {
	t.Parallel()

	for failure, flag := range map[string]string{limitText: "--usage-reset", loginText: "--signed-in"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")
			agent := f.waiting("APP-0001")

			for range 3 {
				out := f.stopped("APP-0001", failure)
				assert.Contains(t, out, "APP-0001 remains inflight, and it waits for the agent review APP-0001 r1\n")
				assert.Contains(t, f.cmd("status"), " (waits for next) ")
				assert.Equal(t, agent, f.launchOne(flag).agent)
			}

			assert.Zero(t, f.state().Tasks["APP-0001"].Errors)
			assert.NotContains(t, f.cmd("status"), "(waits for next)")
			assert.Empty(t, f.notes("APP-0001"))
		})
	}
}

func TestStopKeepsLaunchesFromStarting(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		failure string
		flag    string
		status  string
		action  []string
		// other holds the flags that do not end the stop.
		other []string
	}{
		"usage limit": {
			failure: limitText,
			flag:    "--usage-reset",
			status:  "\nusage limit: " + limitText + " model=" + modelID + "\n",
			action:  []string{limitText, "on the model " + modelID, "`aven-ultra review next --usage-reset`"},
		},
		"expired login": {
			failure: loginText, flag: "--signed-in", status: "\nexpired login: " + loginText + "\n",
			action: []string{loginText, "ask the user to run `/login`", "`aven-ultra review next --signed-in`"},
			other:  []string{"--usage-reset"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.task("APP-0001")
			f.task("APP-0002")
			f.init("--limit", "2")
			f.launch()
			f.task("APP-0003")

			action := f.action(f.stopped("APP-0001", tc.failure))
			assert.Regexp(t, "^Do not start an agent", action)

			for _, part := range append(tc.action, f.reference("resume.md")) {
				assert.Contains(t, action, part)
			}

			// The result of another launch and a next without the flag change
			// nothing.
			assert.Equal(t, action, f.action(f.result("APP-0002", approved())))

			for _, flags := range [][]string{nil, tc.other} {
				found, got := f.launches(f.cmd(append([]string{"next"}, flags...)...))
				assert.Empty(t, found)
				assert.Equal(t, action, got)
			}

			status := f.cmd("status")
			assert.Contains(t, status, tc.status)
			assert.Equal(t, action, f.action(status))

			assert.Equal(t, []string{"APP-0001", "APP-0003"}, refs(f.launch(tc.flag)))
			assert.NotContains(t, f.cmd("status"), strings.TrimSpace(tc.status))
		})
	}
}

func TestUsageLimitOutlastsExpiredLogin(t *testing.T) {
	t.Parallel()

	// The check of the limit needs a login, so the login comes first,
	// whichever error the run recorded last.
	for name, failures := range map[string][]string{
		"limit first": {limitText, loginText}, "login first": {loginText, limitText},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002")
			f.stopped("APP-0001", failures[0])
			assert.Contains(t, f.stopped("APP-0002", failures[1]), "`aven-ultra review next --signed-in`")

			found, action := f.launches(f.cmd("next", "--signed-in"))
			assert.Empty(t, found)
			assert.Contains(t, action, "`aven-ultra review next --usage-reset`")
			assert.Len(t, f.launch("--usage-reset"), 2)
		})
	}
}

func TestUserAnswersRestOfBatchDuringUsageLimit(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	res := asking(retryQuestion())
	res.Issues = []issue{docsIssue("")}
	f.result("APP-0001", res)
	f.cmd("asks")
	assert.Contains(t, f.stopped("APP-0002", limitText), "aven-ultra review asks")
	f.cmd("answer", "A1", "Retry")
	assert.Regexp(t, "^Do not start", f.action(f.cmd("answer", "A2", "Skip")))
}

func TestChangesOfUnfinishedLaunchReachTask(t *testing.T) {
	t.Parallel()

	for name, start := range map[string]string{"set": "", "relaunch and set": "relaunch"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.task("APP-0001")
			f.init()

			agent := f.one(f.ended(f.launchOne().agent, reported(majorFinding()), "")).agent
			f.ended(agent, repaired("s", func(r *revision) { r.Changes = []string{"Title: a"} }), "")

			if start != "" {
				l := f.one(f.cmd(start, "APP-0001"))
				assert.Equal(t, []string{"Title: a"}, l.Task.Resume.Changes)
			}

			f.cmd("set", "APP-0001", "noted", "--note", "dropped")
			assert.Equal(t, []string{"The review changed this task:\n\n- Title: a", "dropped"}, f.notes("APP-0001"))
		})
	}
}

func TestUsageLimitInFinalReviewKeepsReviewOpen(t *testing.T) {
	t.Parallel()

	// A final reviewer that returned nothing ends a launch as unconverged.
	// A limit does not end the launch.
	f := newFixture(t)
	f.task("APP-0001")
	f.init("--rounds", "1")

	agent := f.one(f.ended(f.launchOne().agent, reported(majorFinding()), "")).agent
	agent = f.one(f.ended(agent, repaired("s"), "")).agent
	assert.Equal(t, "review APP-0001 final", agent.Description)

	f.ended(agent, nil, limitText)
	assert.Empty(t, f.notes("APP-0001"))
	assert.Equal(t, agent, f.launchOne("--usage-reset").agent)
}

func TestLaunchRounds(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		task task
		want int
	}{
		"first launch":                {task: task{Round: 1}, want: 3},
		"a fix before a launch":       {task: task{Round: 1, Answers: []*answer{{From: "APP-0002"}}}, want: 3},
		"answers":                     {task: task{Round: 2, Answers: []*answer{{}, {Reason: "r"}}}, want: 1},
		"a fix":                       {task: task{Round: 2, Answers: []*answer{{From: "APP-0002"}}}, want: 1},
		"an answer that changes work": {task: task{Round: 2, Answers: []*answer{{}, {Full: true}}}, want: 3},
		"a task that needs a review":  {task: task{Round: 2, Full: true, Answers: []*answer{{}}}, want: 3},
		"no answer":                   {task: task{Round: 2}, want: 3},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, (&config{Rounds: 3}).launchRounds(&tc.task))
		})
	}
}

func TestLaunchThatOnlyAppliesAnswersGetsOneRound(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", result{
		Status:    statusUnconverged,
		Rounds:    3,
		Findings:  []finding{majorFinding()},
		Questions: []question{retryQuestion()},
	})
	f.cmd("answer", "A1", "Retry")

	l := f.launchOne()
	assert.Equal(t, 1, l.Rounds)
	assert.Equal(t, 4, l.Task.Resume.Round, "the rounds of history.md continue")

	// An error keeps the count.
	f.result("APP-0001", result{Status: statusError})
	assert.Equal(t, 1, f.launchOne().Rounds)
	assert.Equal(t, 1, f.one(f.cmd("relaunch", "APP-0001")).Rounds)
}

func TestLaunchWithFullCount(t *testing.T) {
	t.Parallel()

	tests := map[string]func(f *fixture){
		"a close that the user turned down": func(f *fixture) {
			f.result("APP-0001", closing(kindInvalid, "No fault.", ""))
			f.cmd("answer", "A1", "Keep open")
		},
		"a split": func(f *fixture) {
			f.result("APP-0001", approved(splitIssue("")))
			f.cmd("answer", "A1", "Create and review")
			f.task("APP-0003", stubTask{Metadata: map[string]string{"review": "1"}})
			f.cmd("add", "APP-0003", "--issue", "A1")
			f.cmd("set", "APP-0003", "noted", "--note", "x")
		},
		"a routed issue": func(f *fixture) {
			f.result("APP-0001", asking(retryQuestion()))
			f.result("APP-0002", approved(docsIssue("")))
			f.cmd("answer", "A1", "Retry")
			f.cmd("answer", "A2", "Create and review")
			f.cmd("add", "APP-0001", "--issue", "A2")
		},
		// The run keeps the fix of a settled task, so the launch after add
		// applies it.
		"add of a settled task": func(f *fixture) {
			f.result("APP-0001", asking(retryQuestion()))
			f.result("APP-0002", approvedWith(staleTitle()))
			f.cmd("defer")
			assert.Equal(f.t, stateNoted, f.states()["APP-0001"])
			f.cmd("add", "APP-0001")
			assert.Len(f.t, f.state().Tasks["APP-0001"].Answers, 1)
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002")
			prepare(f)

			if f.states()["APP-0002"] == stateInflight {
				f.result("APP-0002", approved())
			}

			assert.Equal(t, 2, f.launchOne().Rounds)

			// An error keeps the full count.
			f.result("APP-0001", result{Status: statusError})
			assert.Equal(t, 2, f.launchOne().Rounds)

			// The launch after the next result only applies answers.
			f.result("APP-0001", asking(retryQuestion()))

			asks := f.asks()
			f.cmd("answer", asks[len(asks)-1].ID, "Retry")
			assert.Equal(t, 1, f.launchOne().Rounds)
		})
	}
}

func TestFixToApprovedTaskGetsLightLaunch(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", approved())
	f.result("APP-0002", approvedWith(staleTitle()))
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"])

	l := f.launchOne()
	assert.True(t, l.light())
	assert.Equal(t, 1, l.Rounds)
	f.result("APP-0001", result{Status: statusError})

	l = f.launchOne()
	assert.True(t, l.light())
	f.result("APP-0001", result{Status: statusApproved, Unreviewed: true, Summary: "Retitled."})
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"])
	assert.Equal(t, []string{
		"Review 1 passed.",
		"Review 1 still stands after the fixes from the reviews of other tasks.",
	}, f.notes("APP-0001"))

	// A later fix gets a light launch again.
	f.cmd("add", "APP-0002")
	f.launch()
	f.result("APP-0002", approvedWith(staleTitle()))

	l = f.launchOne()
	assert.True(t, l.light())
}

func TestFixGetsReviewer(t *testing.T) {
	t.Parallel()

	tests := map[string]func(f *fixture){
		"without an approval": func(f *fixture) {
			f.result("APP-0001", result{Status: statusUnconverged, Findings: []finding{majorFinding()}})
			f.result("APP-0002", approvedWith(staleTitle()))
		},
		"after two errors": func(f *fixture) {
			f.result("APP-0001", approved())
			f.result("APP-0002", approvedWith(staleTitle()))

			for range 2 {
				l := f.launchOne()
				assert.True(f.t, l.light())
				f.result("APP-0001", result{Status: statusError})
			}

			assert.Equal(f.t, stateNoted, f.states()["APP-0001"])
			f.cmd("add", "APP-0002")
			f.launch()
			f.result("APP-0002", approvedWith(staleTitle()))
		},
		"after add": func(f *fixture) {
			f.result("APP-0001", approved())
			f.cmd("add", "APP-0001")
			f.result("APP-0002", approvedWith(staleTitle()))
		},
		"beside another answer": func(f *fixture) {
			f.result("APP-0001", approved(splitIssue("")))
			f.result("APP-0002", approvedWith(staleTitle()))
			f.cmd("answer", "A1", "Create and review")
			f.task("APP-0003")
			f.cmd("add", "APP-0003", "--issue", "A1")
			assert.Len(f.t, f.state().Tasks["APP-0001"].Answers, 2)
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002")
			prepare(f)

			l := f.launch()[0]
			assert.Equal(t, "APP-0001", l.Task.Ref)
			assert.False(t, l.light())
		})
	}
}

func TestErrorAfterFixesBringsReviewerBack(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", approved())
	f.result("APP-0002", approvedWith(staleTitle()))
	f.launchOne()

	// The task holds the fix, so the relaunch gets only the fix that
	// another review handed to the task during the launch.
	f.cmd("add", "APP-0002")
	f.launch()

	later := staleTitle()
	later.Problem = "The title is old."
	f.result("APP-0002", approvedWith(later))
	f.result("APP-0001", result{Status: statusError, Applied: true})

	l := f.launchOne()
	assert.False(t, l.light())
	assert.Equal(t, 2, l.Rounds)
	assert.Equal(t, []routedFix{{From: "APP-0002", Problem: later.Problem, Fix: later.Fix}}, l.Task.Resume.Fixes)
}

func TestFixDuringLaunchKeepsApproval(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0002", approvedWith(staleTitle()))
	assert.Contains(t, f.result("APP-0001", changed(approved(), "Title: a")),
		"RESULT APP-0001 pending, for the new fixes\n")
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"])
	assert.Equal(t, []string{"Review 1 passed."}, f.notes("APP-0001"), "the light launch can change the list")

	l := f.launchOne()
	assert.True(t, l.light())
	assert.Equal(t, []string{"Title: a"}, l.Task.Resume.Changes)
	assert.Len(t, l.Task.Resume.Fixes, 1)
}

func TestLightLaunchStartsLastAndCollectsFixes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{Priority: "urgent"})
	f.task("APP-0002", stubTask{Priority: "high", DependsOn: []string{"APP-0001"}})
	f.task("APP-0003", stubTask{Priority: "low"})
	f.init("--limit", "2")
	assert.Equal(t, []string{"APP-0001", "APP-0003"}, refs(f.launch()))
	f.result("APP-0003", approvedWith(staleTitle()))
	f.result("APP-0001", approved())
	assert.Equal(t, statePending, f.states()["APP-0001"])

	// The dependent starts first, and the light launch waits for it
	// although a slot is free.
	assert.Equal(t, []string{"APP-0002"}, refs(f.launch()))
	assert.Contains(t, f.cmd("status"), "(waits for APP-0002)")

	f.task("APP-0004", stubTask{Priority: "low"})
	f.cmd("config", "--limit", "1")
	f.result("APP-0002", approvedWith(staleTitle()))
	assert.Equal(t, []string{"APP-0004"}, refs(f.launch()), "a task of a lower priority")
	f.result("APP-0004", approved())

	l := f.launchOne()
	assert.Equal(t, "APP-0001", l.Task.Ref)
	assert.True(t, l.light())
	assert.Equal(t, "APP-0003", l.Task.Resume.Fixes[0].From)
	assert.Equal(t, "APP-0002", l.Task.Resume.Fixes[1].From)

	// An inflight light launch holds back a dependent.
	f.cmd("config", "--limit", "5")
	f.task("APP-0005", stubTask{DependsOn: []string{"APP-0001"}})
	assert.Empty(t, f.launch())
	assert.Contains(t, f.cmd("status"), "(waits for APP-0001)")
}

func TestRunListsEachFixUntilLaunchAppliesIt(t *testing.T) {
	t.Parallel()

	const none = "# Queued fixes\n\nNo fix is queued.\n"

	f := started(t, "APP-0001", "APP-0002")
	assert.Equal(t, none, f.read(f.run, "fixes.md"))
	f.result("APP-0001", approved())
	f.result("APP-0002", approvedWith(staleTitle()))

	queued := "# Queued fixes\n\n## APP-0001\n\n- From the review of APP-0002: The title is stale.\n" +
		"  Change: Retitle it.\n"
	assert.Equal(t, queued, f.read(f.run, "fixes.md"))
	f.launch()
	assert.Equal(t, queued, f.read(f.run, "fixes.md"))
	f.result("APP-0001", result{Status: statusApproved, Unreviewed: true})
	assert.Equal(t, none, f.read(f.run, "fixes.md"))
}
