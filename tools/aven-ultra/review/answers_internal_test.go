package review

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restOfBatch is the action of a command that runs while an ask of the
// batch is open.
const restOfBatch = "Record the answer to each other question of the dialog. After the last one, run `aven-ultra review" +
	" status`, and take its action."

// withIssues returns a result that asks a question and reports issues.
func withIssues(issues ...issue) result {
	res := asking(retryQuestion())
	res.Issues = issues

	return res
}

// numbered returns n issues.
func numbered(n int) []issue {
	var issues []issue

	for i := range n {
		issues = append(issues, docsIssue(fmt.Sprintf("issue %d", i)))
	}

	return issues
}

// batch is the data that the asks command prints.
type batch struct {
	IDs  []string         `json:"ids"`
	Asks []map[string]any `json:"asks"`
}

// batch runs the asks command and returns its data and its action.
func (f *fixture) batch(named ...string) (batch, string) {
	f.t.Helper()

	out := f.cmd(append([]string{"asks"}, named...)...)
	data, _, _ := strings.Cut(out, "\nACTION ")

	var b batch

	require.NoError(f.t, json.Unmarshal([]byte(data), &b))

	return b, f.action(out)
}

// labels returns the label of each option of an ask.
func labels(ask map[string]any) []any {
	var found []any

	options, ok := ask["options"].([]any)
	if !ok {
		return nil
	}

	for _, o := range options {
		if o, ok := o.(map[string]any); ok {
			found = append(found, o["label"])
		}
	}

	return found
}

func TestAsksPrintsData(t *testing.T) {
	t.Parallel()

	const asked = "Keep <a> && <b>?"

	f := started(t, "APP-0001", "APP-0002")
	first, second := retryQuestion(), overlapQuestion()
	first.Question = asked
	first.Header = "A header that is far too long"

	// Only a duplicate names a surviving task.
	second.Options[0].Closes = append(
		second.Options[0].Closes, taskClose{Ref: "APP-0003", Kind: kindInvalid, DuplicateOf: "APP-0002"},
	)

	res := asking(first, second)
	res.Issues = []issue{splitIssue("")}
	f.result("APP-0001", res)

	res = closing(kindDuplicate, "Same fault.", "APP-0001")
	res.Proposal = &proposal{Priority: "high", Reason: "It blocks a release."}
	f.result("APP-0002", res)

	out := f.cmd("asks")
	assert.Contains(t, out, `"question": "`+asked+`"`)

	got, action := f.batch()
	assert.Equal(t, []string{"A1", "A2", "A3", "A4", "A5"}, got.IDs)

	for _, part := range []string{
		"Follow " + f.reference("questions.md"), "Compare the other asks", "--orchestrator", "(Recommended)",
		"AskUserQuestion with at most 4 of them: a header of at most 12 characters, and 2 to 4 options each",
	} {
		assert.Contains(t, action, part)
	}

	file := f.asks()[2].Data.File
	option := func(label, description string) any {
		return map[string]any{"label": label, "description": description}
	}

	assert.Equal(t, []map[string]any{
		{
			"id": "A1", "kind": "question", "ref": "APP-0001", "title": "title of APP-0001", "question": asked,
			"header":  "A header that is far too long",
			"options": []any{option("Retry", "Retry three times."), option("Fail", "Fail at once.")},
		},
		{
			"id": "A2", "kind": "question", "ref": "APP-0001", "title": "title of APP-0001",
			"question": second.Question, "header": "Overlap",
			"options": []any{
				map[string]any{
					"label": "Close APP-0002", "description": "APP-0001 covers every part of it.", "closes": []any{
						map[string]any{"ref": "APP-0002", "kind": "duplicate", "duplicate_of": "APP-0001"},
						map[string]any{"ref": "APP-0003", "kind": "invalid", "duplicate_of": ""},
					},
				},
				option("Keep both", "APP-0001 drops the part."),
			},
		},
		{
			"id": "A3", "kind": "issue", "ref": "APP-0001", "title": "title of APP-0001",
			"issue": "Docs name a removed flag", "type": "docs", "split": true, "description": "## Observed x",
			"file": file, "options": []any{
				option("Create and review", "File the issue as a new task, and send that task through the review."),
				option("Skip", "Do not file the issue. A note on the reviewed task records it."),
			},
		},
		{
			"id": "A4", "kind": "close", "ref": "APP-0002", "title": "title of APP-0002", "close": "duplicate",
			"duplicate_of": "APP-0001", "evidence": "Same fault.", "options": []any{
				option("Close", "Set the task to canceled, and record the evidence in a note."),
				option("Keep open", "Keep the task open. The review continues, and it treats the task as valid."),
			},
		},
		{
			"id":       "A5",
			"kind":     "proposal",
			"ref":      "APP-0002",
			"title":    "title of APP-0002",
			"proposal": "priority high",
			"reason":   "It blocks a release.",
			"options": []any{
				option("Apply", "Set priority high."), option("Keep", "Leave the task as it is."),
			},
		},
	}, got.Asks)

	out = f.cmd("asks", "--short")
	lines, _, _ := strings.Cut(out, "ACTION ")
	assert.Equal(t, `A1 question APP-0001 "title of APP-0001": "Keep <a> && <b>?"
A2 question APP-0001 "title of APP-0001": "APP-0002 holds a part of APP-0001. Which task keeps it?"
A3 issue APP-0001 "title of APP-0001": "Docs name a removed flag" type=docs split
A4 close APP-0002 "title of APP-0002": close as duplicate
A5 proposal APP-0002 "title of APP-0002": priority high
`, lines)
	assert.Contains(t, f.action(out), "`aven-ultra review asks <id>...`")

	// The user is answering from here, as after the full form.
	assert.Equal(t, got.IDs, f.state().Batch)
}

func TestAsksPrintsNamedAsks(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	assert.Contains(t, f.cmd("asks"), "no ask is open\nACTION End the turn.")
	f.result("APP-0001", withIssues(numbered(3)...))

	got, action := f.batch("A3", "a1", "A3")
	assert.Equal(t, []string{"A3", "A1"}, got.IDs)
	assert.Len(t, got.Asks, 2)
	assert.Contains(t, action, "AskUserQuestion")

	// The batch still holds every open ask of the run.
	assert.Equal(t, []string{"A1", "A2", "A3", "A4"}, f.state().Batch)
	f.cmd("answer", "A2", "Skip")
	assert.Contains(t, f.refused("asks", "A2"), "the ask A2 is settled, not open")
}

func TestActionNamesShortFormForManyAsks(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", withIssues(numbered(10)...))
	assert.Equal(t, "ask: run `aven-ultra review asks --short`, and take the action that it prints.", f.next())
	f.cmd("asks", "--short")

	// A task that can start makes the action name the asks after it.
	f.task("APP-0003")
	assert.Contains(t, f.next(), "Then run `aven-ultra review asks --short` again")
	f.cmd("answer", "A11", "Skip")
	assert.Contains(t, f.next(), "Then run `aven-ultra review asks` again")
	f.cmd("next")
	assert.Equal(t, "ask: run `aven-ultra review asks`, and pass its questions to AskUserQuestion.", f.next())
}

func TestOneAnswerSettlesEachAskOfItsQuestion(t *testing.T) {
	t.Parallel()

	const asked = "APP-0001 and APP-0002 share the client. Should both retry?"

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(retryQuestion()))
	f.result("APP-0002", asking(retryQuestion()))
	f.cmd("asks")

	out := f.cmd("answer", "A1", "A2", "Retry", "--asked", asked)
	assert.Regexp(t, "^ANSWER A1 settled\nANSWER A2 settled\nACTION Run `aven-ultra review next`", out)
	assert.Empty(t, f.asks())

	for _, ref := range []string{"APP-0001", "APP-0002"} {
		assert.Equal(t, []string{
			"Review decision: the review asked: Should the client retry? The user saw the question: " + asked +
				" The user answered: Retry",
		}, f.notes(ref))
		assert.Equal(t, statePending, f.states()[ref])

		answers := f.state().Tasks[ref].Answers
		require.Len(t, answers, 1)
		assert.Contains(t, answers[0].Question, asked)
	}
}

func TestAnswerRefuses(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", withIssues(docsIssue("")))
	f.result("APP-0002", closing(kindInvalid, "No fault.", ""))

	for _, tc := range []struct {
		err  string
		args []string
	}{
		{args: []string{"A1", "A2", "Skip"}, err: "one answer takes asks of one kind, and these asks are of the kinds issue, question"},
		{args: []string{"A1", "a1", "Retry"}, err: "names the ask A1 twice"},
		{args: []string{"A1", " "}, err: "the answer is empty"},
		{args: []string{"A9", "x"}, err: "does not hold the ask A9"},
		{args: []string{"A2", "Skip", "--orchestrator", "known"}, err: "answers only questions of the agents, and an ask of the kind issue"},
		{args: []string{"A3", "Close", "--orchestrator", "known"}, err: "answers only questions of the agents, and an ask of the kind close"},
		{args: []string{"A1", "Retry", "--orchestrator", " "}, err: "--orchestrator takes the reason"},
		{args: []string{"A1", "Retry", "--orchestrator", "known", "--asked", "q"}, err: "Pass one of them"},
	} {
		assert.Contains(t, f.refused(append([]string{"answer"}, tc.args...)...), tc.err)
	}

	assert.Len(t, f.asks(), 3)
	assert.Empty(t, f.notes("APP-0001"))
	f.cmd("answer", "A1", "Retry")
	assert.Contains(t, f.refused("answer", "A1", "Retry"), "the ask A1 is settled, not open")
}

func TestOrchestratorAnswersInItsOwnName(t *testing.T) {
	t.Parallel()

	const reason = "The user chose retries for APP-0002."

	f := started(t, "APP-0001")
	f.result("APP-0001", asking(retryQuestion()))
	f.cmd("asks")

	out := f.cmd("answer", "A1", "Retry", "--orchestrator", reason)
	assert.Contains(t, out, "ANSWER A1 settled by the orchestrator\n")
	assert.Contains(t, out, "list each ask that you settled")
	assert.Contains(t, out, "aven-ultra review next")
	assert.Equal(t, []string{
		"Orchestrator answer: the review asked: Should the client retry? The orchestrator of the review answered from the" +
			" context of its session, and the user did not see the question. The answer: Retry The reason: " + reason,
	}, f.notes("APP-0001"))
	assert.Contains(t, f.cmd("status"),
		`ask A1 answered by the orchestrator APP-0001: "Should the client retry?" answer="Retry"`+"\n")

	resumed := f.launchOne().Task.Resume
	assert.Empty(t, resumed.Answers)
	assert.Equal(t, []orchestratorAnswer{
		{Question: "Should the client retry?", Answer: "Retry", Reason: reason},
	}, resumed.Orchestrated)
}

func TestUserOverturnsAnswerOfOrchestrator(t *testing.T) {
	t.Parallel()

	for name, launched := range map[string]bool{"after the launch": true, "before the launch": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")
			f.result("APP-0001", asking(retryQuestion()))
			f.cmd("answer", "A1", "Retry", "--orchestrator", "The session settled it.")

			if launched {
				f.launch()
				f.result("APP-0001", approved())
			}

			assert.Contains(t, f.cmd("answer", "A1", "fail"), "ANSWER A1 settled again by the user\n")
			assert.Equal(
				t,
				"Review decision: the review asked: Should the client retry? The orchestrator of the review had"+
					" answered: Retry The user overturned that answer, and answered: Fail",
				f.lastNote("APP-0001"),
			)
			assert.Equal(t, statePending, f.states()["APP-0001"])
			assert.NotContains(t, f.cmd("status"), "answered by the orchestrator")

			resumed := f.launchOne().Task.Resume
			assert.Equal(t, []userAnswer{{
				Question: "Should the client retry?",
				Answer:   "Fail (The user overturned the earlier answer of the orchestrator: Retry)",
			}}, resumed.Answers)
			assert.Empty(t, resumed.Orchestrated)

			// The user's answer settles the ask for good.
			assert.Contains(t, f.refused("answer", "A1", "Retry"), "is settled")
		})
	}
}

func TestAnswerNamesOptionAsAgentsWroteIt(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	other := retryQuestion()
	other.Question = "Which timeout?"
	f.result("APP-0001", asking(retryQuestion(), other))
	f.cmd("asks")

	assert.Equal(t, restOfBatch, f.action(f.cmd("answer", "A1", "retry (Recommended)")))
	assert.Equal(t, stateWaiting, f.states()["APP-0001"])

	// An answer in other words can open with a hyphen.
	assert.Contains(t, f.cmd("answer", "A2", "- thirty seconds"), "aven-ultra review next")
	assert.Equal(t, statePending, f.states()["APP-0001"])
	assert.Equal(t, []string{
		"Review decision: the review asked: Should the client retry? The user answered: Retry",
		"Review decision: the review asked: Which timeout? The user answered: - thirty seconds",
	}, f.notes("APP-0001"))

	resumed := f.launchOne().Task.Resume
	assert.Equal(t, []userAnswer{
		{
			Question: "Should the client retry?",
			Answer:   "Retry",
		},
		{Question: "Which timeout?", Answer: "- thirty seconds"},
	}, resumed.Answers)
	assert.Equal(t, []string{"Should the client retry?", "Which timeout?"}, resumed.Asked)
}

// asked returns a fixture whose run has printed 5 open asks. A1 is the
// question of APP-0001, and A2 to A5 are its issues. The other tasks
// remain inflight.
func asked(t *testing.T, inflight ...string) *fixture {
	t.Helper()

	f := started(t, append([]string{"APP-0001"}, inflight...)...)
	f.result("APP-0001", withIssues(numbered(4)...))

	got, _ := f.batch()
	require.Equal(t, []string{"A1", "A2", "A3", "A4", "A5"}, got.IDs)

	return f
}

func TestActionAfterBatchStartsTasksAndAsksAgain(t *testing.T) {
	t.Parallel()

	f := asked(t)

	// The dialog held 4 questions, so A5 waits for the next one.
	for _, args := range [][]string{{"A1", "Retry"}, {"A2", "Skip"}, {"A3", "Skip"}, {"A4", "Skip"}} {
		assert.Equal(t, restOfBatch, f.action(f.cmd("answer", args[0], args[1])))
	}

	again := "Then run `aven-ultra review asks` again in the same turn."
	assert.Regexp(t, "^Run `aven-ultra review next`.* "+again+"$", f.next())

	found, action := f.launches(f.cmd("next"))
	assert.Equal(t, []string{"APP-0001"}, refs(found))
	assert.Contains(t, action, again)
	assert.NotContains(t, action, "end the turn")

	got, _ := f.batch()
	assert.Equal(t, []string{"A5"}, got.IDs)

	action = f.action(f.cmd("answer", "A5", "Skip"))
	assert.Contains(t, action, "End the turn. 1 agent runs")
	assert.NotContains(t, action, "aven-ultra review asks")
}

func TestQuestionsContinueWhileAgentsRun(t *testing.T) {
	t.Parallel()

	f := asked(t, "APP-0002", "APP-0003")
	assert.Contains(t, f.cmd("relaunch", "APP-0002"), "aven-ultra review asks` again in the same turn")
	assert.Regexp(t, "^ask:", f.action(f.result("APP-0002", approved(docsIssue("another")))))

	// A full limit does not stop the questions.
	f.cmd("config", "--limit", "1")
	f.cmd("answer", "A1", "Retry")
	assert.Regexp(t, "^ask:", f.next())
	f.cmd("config", "--limit", "5")
	assert.Contains(t, f.next(), "aven-ultra review next")
	f.cmd("next")
	assert.Regexp(t, "^ask:", f.next(), "no task can start")
}

func TestCommandInMidBatchLeadsToRestOfBatch(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		"add":           {"add", "APP-0004"},
		"add an issue":  {"add", "APP-0004", "--issue", "A2"},
		"defer":         {"defer", "A3"},
		"set":           {"set", "APP-0002", "noted", "--note", "dropped"},
		"file an issue": {"file", "A2"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := asked(t, "APP-0002")
			f.task("APP-0004")
			f.task("APP-0100", stubTask{Title: miscEpic, IsEpic: true})
			f.cmd("answer", "A2", "Create and review")
			assert.Equal(t, restOfBatch, f.action(f.cmd(args...)))
		})
	}
}

func TestLastAskOfBatchLeadsBackToAsks(t *testing.T) {
	t.Parallel()

	f := asked(t, "APP-0002")

	// A6 arrives during the dialog, so the batch does not hold it.
	f.result("APP-0002", approved(docsIssue("another")))
	f.cmd("answer", "A1", "Retry")
	f.cmd("answer", "A2", "A3", "Skip")
	f.cmd("answer", "A4", "Create and review")

	action := f.action(f.cmd("defer", "A5"))
	assert.Contains(t, action, "aven-ultra review next")
	assert.Contains(t, action, "aven-ultra review asks` again in the same turn")

	f.task("APP-0004")

	action = f.action(f.cmd("add", "APP-0004", "--issue", "A4"))
	assert.Contains(t, action, "aven-ultra review asks` again in the same turn")
}

func TestAskAfterBatchWaitsForAgents(t *testing.T) {
	t.Parallel()

	for name, end := range map[string][]string{
		"after the last answer": {"answer", "A1", "Skip"}, "after a dismissed dialog": {"defer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002", "APP-0003")
			f.result("APP-0001", approved(docsIssue("")))
			f.cmd("asks")
			f.cmd(end...)
			assert.Contains(
				t,
				f.action(f.result("APP-0002", approved(docsIssue("another")))),
				"End the turn. 1 agent runs",
			)
		})
	}
}

func TestRunThatHasNotAskedDoesNotAskAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002")
	f.init("--limit", "1")

	for _, args := range [][]string{{"next"}, {"relaunch", "APP-0001"}} {
		assert.NotContains(t, f.cmd(args...), "aven-ultra review asks")
	}

	assert.Regexp(t, "^Run `aven-ultra review next`, and start one agent per AGENT line that it prints\\.$",
		f.action(f.result("APP-0001", approved(docsIssue("")))))
}

func TestCloseClosesTaskAndSettlesItsAsks(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	res := closing(kindFixed, "Commit abc fixed it.", "APP-0002")
	res.Proposal = &proposal{Priority: "high"}
	res.Issues = []issue{docsIssue("")}
	f.result("APP-0001", res)
	assert.Equal(t, stateWaiting, f.states()["APP-0001"])

	// The close writes a fix that no launch applied as a note.
	f.result("APP-0002", approvedWith(staleTitle()))
	f.failNext("edit")
	assert.Contains(t, f.refused("answer", "A1", "Close"), "aven edit APP-0001 --status done failed in")
	assert.Equal(t, []string{"A1", "A2", "A3"}, ids(f.asks()))

	// The proposal decides only a field of the closed task, so the close
	// ends it without a note. The issue outlives the task.
	assert.NotContains(t, f.cmd("answer", "A1", "Close"), "ENDED")
	assert.Equal(t, "done", f.shown("APP-0001").Status)
	assert.Equal(t, []string{
		"Review decision: the user closed this task as fixed. Commit abc fixed it.", staleNote,
	}, f.notes("APP-0001"))
	assert.Equal(t, stateClosed, f.states()["APP-0001"])
	assert.Equal(t, []string{askIssue}, f.kinds())
}

func TestDuplicateCloseNeedsOpenSurvivingTask(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0002", stubTask{Status: "canceled"})
	f.start("APP-0001")
	f.result("APP-0001", closing(kindDuplicate, "Same fault.", "APP-0002"))
	assert.Contains(t, f.refused("answer", "A1", "Close"), "APP-0002 is not an open task that this answer keeps")
	assert.Equal(t, "todo", f.shown("APP-0001").Status)

	f.change("APP-0002", func(t *stubTask) { t.Status = "todo" })
	f.cmd("answer", "A1", "Close")

	task := f.shown("APP-0001")
	assert.Equal(t, "canceled", task.Status)
	assert.Equal(t, []string{"APP-0002"}, task.Related)
	assert.Equal(t, []string{
		"Review decision: the user closed this task as duplicate of APP-0002. Same fault.",
	}, task.Notes)
}

func TestTwoDuplicatesOfEachOtherAreNotBothClosed(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", closing(kindDuplicate, "Same.", "APP-0002"))
	f.result("APP-0002", closing(kindDuplicate, "Same.", "APP-0001"))
	assert.Contains(
		t,
		f.refused("answer", "A1", "A2", "Close"),
		"Closing both loses the issue. Answer `Keep open` instead",
	)
	assert.Equal(t, "todo", f.shown("APP-0001").Status)
	assert.Equal(t, "todo", f.shown("APP-0002").Status)
	assert.Len(t, f.asks(), 2)
}

func TestKeepOpenSendsTaskThroughReviewAgain(t *testing.T) {
	t.Parallel()

	const proposed = "review proposed to close this task as duplicate of APP-0002. Same fault."

	for text, own := range map[string]bool{"Keep open": false, "Close it as fixed instead": true} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002")
			f.result("APP-0001", closing(kindDuplicate, "Same fault.", "APP-0002"))

			out := f.cmd("answer", "A1", text)
			assert.Equal(t, own, strings.Contains(out, "answered in their own words"))
			assert.Equal(
				t,
				[]string{"Review decision: the " + proposed + " The user answered: " + text},
				f.notes("APP-0001"),
			)
			assert.Equal(t, statePending, f.states()["APP-0001"])
			assert.Equal(
				t,
				[]userAnswer{{Question: "The " + proposed, Answer: text}},
				f.launchOne().Task.Resume.Answers,
			)
		})
	}
}

func TestOptionClosesTaskThatItNames(t *testing.T) {
	t.Parallel()

	// A run does not take an active task, so the option closes a task
	// outside the run. The agent marked the closing option as recommended.
	f := newFixture(t)
	f.task("APP-0002", stubTask{Status: "active"})
	f.start("APP-0001")

	marked := overlapQuestion()
	marked.Options[0].Label += " (Recommended)"
	marked.Options[0].Closes[0].DuplicateOf = ""
	f.result("APP-0001", asking(marked))
	assert.NotContains(t, f.states(), "APP-0002")

	got, _ := f.batch()
	assert.Equal(t, []any{"Close APP-0002", "Keep both"}, labels(got.Asks[0]))

	// Only the user picks an option that closes a task.
	assert.Contains(t, f.refused("answer", "A1", "Close APP-0002 (Recommended)", "--orchestrator", "known"),
		"the option `Close APP-0002` closes a task, and only the user closes a task")
	f.cmd("answer", "A1", "Keep both", "--orchestrator", "known")

	// The user can overturn the answer with that option.
	f.failNext("edit")
	f.refused("answer", "A1", "close app-0002 (Recommended)", "--asked", "Which one?")

	out := f.cmd("answer", "A1", "close app-0002 (Recommended)", "--asked", "Which one?")
	assert.Contains(t, out, "CLOSE APP-0002 canceled\nANSWER A1 settled again by the user\n")
	assert.NotContains(t, out, "not the label")

	// The duplicate does not name a surviving task, so the task under review
	// survives.
	closed := f.shown("APP-0002")
	assert.Equal(t, "canceled", closed.Status)
	assert.Equal(t, []string{"APP-0001"}, closed.Related)
	assert.Equal(t, []string{
		"Review decision: the user closed this task as duplicate of APP-0001. The review of APP-0001 asked: " +
			marked.Question + " The user saw the question: Which one? The user answered: Close APP-0002: APP-0001 covers" +
			" every part of it.",
	}, closed.Notes)
	assert.Equal(t, statePending, f.states()["APP-0001"])
	assert.Equal(t, "todo", f.shown("APP-0001").Status)
}

func TestOptionClosesNoTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		prepare func(f *fixture)
		text    string
		// action is a part of the action, and err is the error of a refused
		// answer.
		action string
		err    string
		status string
		warned bool
	}{
		"another option": {text: "Keep both", status: "active"},
		"other words": {
			text: "Close APP-0002, but keep its label", status: "active",
			action: "An option of the question closes APP-0002, and the answer is not the label of an option",
		},
		"a closed task": {
			prepare: func(f *fixture) { f.change("APP-0002", func(t *stubTask) { t.Status = "done" }) },
			text:    "Close APP-0002", status: "done", warned: true,
		},
		"a closed survivor": {
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Status = "done" }) },
			text:    "Close APP-0002",
			status:  "active",
			err: "APP-0001 is not an open task that this answer keeps. Closing both loses the issue. Ask the user for another" +
				" option, or run defer A1",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.task("APP-0002", stubTask{Status: "active"})
			f.start("APP-0001")
			f.result("APP-0001", asking(overlapQuestion()))

			if tc.prepare != nil {
				tc.prepare(f)
			}

			if tc.err != "" {
				assert.Contains(t, f.refused("answer", "A1", tc.text), tc.err)
				assert.Len(t, f.asks(), 1)
			} else {
				out := f.call("answer", "A1", tc.text)
				assert.Contains(t, out.stdout, "ANSWER A1 settled\n")
				assert.NotContains(t, out.stdout, "CLOSE ")
				assert.Equal(t, tc.action != "", strings.Contains(out.stdout, "not the label"))
				assert.Contains(t, out.stdout, tc.action)
				assert.Equal(t, tc.warned, strings.Contains(out.stderr, "closes APP-0002, which is not an open task"))
			}

			assert.Equal(t, tc.status, f.shown("APP-0002").Status)
			assert.Empty(t, f.notes("APP-0002"))
		})
	}
}

func TestOptionDoesNotCloseDuplicateWithItsSurvivor(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	both := overlapQuestion()
	both.Options[0].Closes = append(both.Options[0].Closes, taskClose{Ref: "APP-0001", Kind: kindInvalid})
	f.result("APP-0001", asking(both))
	assert.Contains(t, f.refused("answer", "A1", "Close APP-0002"), "Closing both loses")
	assert.Equal(t, "todo", f.shown("APP-0001").Status)
	assert.Equal(t, "todo", f.shown("APP-0002").Status)
}

func TestFailedCloseWritesDecisionIntoEachTaskOneTime(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0002", stubTask{Status: "active"})
	f.task("APP-0003", stubTask{Status: "active"})
	f.start("APP-0001")

	q := overlapQuestion()
	q.Options[0].Closes = []taskClose{
		{
			Ref:  "APP-0002",
			Kind: kindInvalid,
		},
		{Ref: "APP-0003", Kind: kindInvalid},
		{Ref: "APP-0099", Kind: kindInvalid},
	}
	f.result("APP-0001", asking(q))
	f.failNext("edit")
	f.refused("answer", "A1", "Close APP-0002")
	assert.NotContains(t, f.cmd("answer", "A1", "Close APP-0002"), "APP-0099")

	for _, ref := range []string{"APP-0002", "APP-0003"} {
		assert.Equal(t, "canceled", f.shown(ref).Status)
		assert.Len(t, f.notes(ref), 1)
	}
}

func TestOptionEndsReviewOfTaskThatItCloses(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(overlapQuestion()))

	// The review of the second task asks the same question with another
	// label, so one answer covers the asks of both.
	other := overlapQuestion()
	other.Options[0].Label = "Drop this"
	f.result("APP-0002", asking(other, retryQuestion()))

	out := f.cmd("answer", "A1", "A2", "Close APP-0002")
	assert.Equal(t, 1, strings.Count(out, "CLOSE APP-0002"))
	assert.NotContains(t, out, "not the label", "the answer closed the task of the other option")
	assert.Equal(t, map[string]string{"APP-0001": statePending, "APP-0002": stateClosed}, f.states())
	assert.Empty(t, f.asks())

	// The answer covers A2, so the close ends only A3 without an answer.
	assert.Equal(t, 1, strings.Count(out, "ENDED A"))
	assert.Contains(t, out, "ENDED A3 APP-0002 \"Should the client retry?\"\n")
	assert.Contains(t, out, "The close ended A3 without an answer. Tell the user")
	assert.Contains(t, f.notes("APP-0002"), unanswered)
}

func TestCloseEndsCloseAskWithoutReport(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(overlapQuestion()))
	f.result("APP-0002", closing(kindInvalid, "No fault.", ""))

	out := f.cmd("answer", "A1", "Close APP-0002")
	assert.Contains(t, out, "CLOSE APP-0002 canceled\n")
	assert.NotContains(t, out, "ENDED")
	assert.NotContains(t, out, "without an answer")
	assert.Len(t, f.notes("APP-0002"), 1)
	assert.Empty(t, f.asks())
}

func TestOptionClosesInflightTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(overlapQuestion()))
	assert.True(t, has(f.worktree("APP-0002")))

	out := f.cmd("answer", "A1", "Close APP-0002")
	assert.Contains(
		t,
		out,
		"The agent of APP-0002 can still run. When it ends, do not run `aven-ultra review step` for it,"+
			" because the task is closed.",
	)
	assert.False(t, has(f.worktree("APP-0002")))
	assert.Equal(t, stateClosed, f.states()["APP-0002"])
	assert.Contains(t, f.notApplied("APP-0002", approved()), "ended its review")
	assert.Empty(t, f.shown("APP-0002").Metadata)
}

// twoQuestions returns a fixture with two questions of APP-0001. An option
// of the first one closes the task.
func twoQuestions(t *testing.T) *fixture {
	t.Helper()

	first := retryQuestion()
	first.Question = "Does anyone use it?"
	first.Options[0] = option{
		Label: "Drop it", Description: "Nobody uses it.", Closes: []taskClose{{Ref: "APP-0001", Kind: kindInvalid}},
	}

	f := started(t, "APP-0001")
	f.result("APP-0001", asking(first, retryQuestion()))

	return f
}

func TestCloseReportsOtherQuestionsOfTask(t *testing.T) {
	t.Parallel()

	f := twoQuestions(t)
	f.failNext("edit")
	assert.Contains(t, f.refused("answer", "A1", "Drop it"), "aven edit")
	assert.Equal(t, []string{"A1", "A2"}, ids(f.asks()))

	out := f.cmd("answer", "A1", "Drop it")
	assert.Contains(t, out, "ENDED A2 APP-0001 \"Should the client retry?\"\n")
	assert.Contains(t, out, "The close ended A2 without an answer. Tell the user")
	assert.Contains(t, out, f.reference("questions.md")+" gives the steps. Then: The run has ended.")
	assert.Equal(t, "canceled", f.shown("APP-0001").Status)
	assert.Empty(t, f.asks())

	// The failed call wrote the first two notes.
	notes := f.notes("APP-0001")
	require.Len(t, notes, 3)
	assert.Contains(t, notes[0], "the user closed this task as invalid.")
	assert.Equal(t, unanswered, notes[1])
	assert.Contains(t, notes[2], "The user answered: Drop it")
}

func TestQuestionAnsweredBeforeCloseDoesNotEnd(t *testing.T) {
	t.Parallel()

	f := twoQuestions(t)
	f.cmd("answer", "A2", "Retry")

	out := f.cmd("answer", "A1", "Drop it")
	assert.NotContains(t, out, "ENDED")
	assert.NotContains(t, out, "without an answer")
	assert.NotContains(t, f.notes("APP-0001"), unanswered)
}

func TestFailedCloseLeavesOneNoteOfUnansweredQuestion(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"next", "defer"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			f := twoQuestions(t)
			f.failNext("edit")
			f.refused("answer", "A1", "Drop it")

			if command == "next" {
				f.change("APP-0001", func(t *stubTask) { t.Status = "canceled" })
			}

			f.cmd(command)
			assert.Empty(t, f.asks())
			assert.Equal(t, 1, strings.Count(strings.Join(f.notes("APP-0001"), "\n"), unanswered))
		})
	}
}

func TestProposal(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		text   string
		note   string
		status string
		own    bool
	}{
		"apply": {
			text:   "apply",
			status: "backlog",
			note:   "Review decision: the user set status backlog, priority low. r",
		},
		"keep": {
			text:   "Keep",
			status: "todo",
			note: "Review decision: the review proposed status backlog, priority low. r The" +
				" user kept the task as it is, with the answer: Keep",
		},
		"other words": {
			text: "ask me next week", status: "todo", own: true, note: "Review decision: the review proposed status" +
				" backlog, priority low. r The user kept the task as it is, with the answer: ask me next week",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")
			f.result("APP-0001", result{
				Status: statusApproved, Proposal: &proposal{Status: "backlog", Priority: "low", Reason: "r"},
			})

			if tc.status != "todo" {
				// A second call does not write the note again.
				f.failNext("edit")
				assert.Contains(t, f.refused("answer", "A1", tc.text), "aven edit")
			}

			out := f.cmd("answer", "A1", tc.text)
			assert.Equal(t, tc.own, strings.Contains(out, "Act on that answer yourself"))
			assert.Equal(t, tc.status, f.shown("APP-0001").Status)
			assert.Equal(t, []string{"Review 1 passed. s", tc.note}, f.notes("APP-0001"))
			assert.Equal(t, stateReviewed, f.states()["APP-0001"])
			assert.Contains(t, f.cmd("status"), "\nended:")
		})
	}
}

// moving is the proposal of a move to the project other.
func moving() *proposal {
	return &proposal{Project: "other", Reason: "r"}
}

func TestProjectMoveEndsReviewOfTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		ended string
		note  string
		res   result
	}{
		"question": {res: asking(retryQuestion()), ended: "Should the client retry?", note: unanswered},
		"close": {
			res:   closing(kindDuplicate, "e", "APP-0009"),
			ended: "Close this task as duplicate of APP-0009? e",
			note: "Review decision: the review proposed to close this task as duplicate of APP-0009, and the user has not" +
				" decided. e",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The ref changes with the project, so the fix that no launch
			// applied reaches the task before the move.
			f := started(t, "APP-0001", "APP-0002")
			tc.res.Proposal = moving()
			f.result("APP-0001", tc.res)
			f.result("APP-0002", approvedWith(staleTitle()))
			f.failNext("edit")
			assert.Contains(t, f.refused("answer", "A2", "Apply"), "aven edit")
			assert.Equal(t, []string{"A1", "A2"}, ids(f.asks()))

			out := f.cmd("answer", "A2", "Apply")
			assert.Contains(t, out, "ENDED A1 APP-0001 \""+tc.ended+"\"\n")
			assert.Contains(t, out, "APP-0001 moved to the project other, so this run stops its review.")
			assert.Contains(t, out, "The move ended A1 without an answer. Tell the user")
			assert.Contains(t, out, "with `aven note`, and do what the answer asks.")
			assert.NotContains(t, out, "can still run")
			assert.Equal(t, []string{
				"Review decision: the user set project other. r", staleNote, tc.note,
			}, f.notes("OTH-0001"))
			assert.Equal(t, stateNoted, f.states()["APP-0001"])
			assert.Empty(t, f.asks())
		})
	}
}

func TestQuestionAnsweredBeforeMoveDoesNotEnd(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	res := asking(retryQuestion())
	res.Proposal = moving()
	f.result("APP-0001", res)
	f.cmd("answer", "A1", "Retry", "--orchestrator", "The session settled it.")

	out := f.cmd("answer", "A2", "Apply")
	assert.NotContains(t, out, "ENDED")
	assert.NotContains(t, out, "without an answer")

	// An overturned answer does not send the moved task back.
	assert.Contains(t, f.cmd("answer", "A1", "Fail"), "this run does not review it again")
	assert.Equal(t, stateNoted, f.states()["APP-0001"])
	assert.Contains(t, f.lastNote("OTH-0001"), "and answered: Fail")
	assert.Empty(t, f.launch())
}

func TestProjectMoveEndsLaunchOfInflightTask(t *testing.T) {
	t.Parallel()

	// The proposal of a failed launch remains open during the relaunch.
	f := started(t, "APP-0001")
	f.result("APP-0001", result{Status: statusError, Proposal: moving()})
	f.launch()
	f.failNext("edit")
	f.refused("answer", "A1", "Apply")
	assert.True(t, has(f.worktree("APP-0001")), "a move that fails leaves the launch as it is")

	out := f.cmd("answer", "A1", "Apply")
	assert.Contains(t, out, "The agent of APP-0001 can still run.")
	assert.Contains(t, out, "do not run `aven-ultra review step` for it")
	assert.False(t, has(f.worktree("APP-0001")))
	assert.Contains(t, f.notApplied("APP-0001", approved()), "ended its review")
	assert.Empty(t, f.shown("OTH-0001").Metadata)
}

func TestIssueAnswers(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", approved(docsIssue(""), docsIssue("b"), docsIssue("c")))

	// A run that stored its issues before issues carried a type holds asks
	// without one.
	f.edit(func(st *state) { st.Asks[0].Data.Type = "" })
	assert.Contains(t, f.cmd("status"), `: "Docs name a removed flag" description=`)

	out := f.cmd("answer", "A1", "Create and review (Recommended)")
	assert.Contains(t, out, "ANSWER A1 accepted\nACTION Search the open tasks for a duplicate of \"Docs name a removed"+
		" flag\". Then file the issue with `aven-ultra review file A1`. The agents did not give a type for A1, so pass"+
		" --type with its Conventional Commits type. "+f.reference("issues.md")+" gives the steps. Then: ")

	f.cmd("answer", "A2", "Skip")
	assert.Equal(
		t,
		"Review decision: the review reported \"b\". The user chose not to file it, with the answer: Skip\n\n"+
			"## Observed\nx",
		f.lastNote("APP-0001"),
	)
	assert.Contains(t, f.cmd("answer", "A3", "ask Bob"), "the command did not file \"c\". Act on that answer yourself.")
	assert.Contains(t, f.next(), "File the task of each accepted issue ask (A1) with `aven-ultra review file <id>...`.")
}

func TestOneAnswerAcceptsSeveralIssues(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", approved(docsIssue("")))
	f.result("APP-0002", approved(docsIssue("b")))

	out := f.cmd("answer", "A1", "A2", "Create and review")
	assert.Contains(t, out, "`aven-ultra review file A1 A2`")
	assert.Contains(t, out, "`aven-ultra review file <id>... --merge`")
	assert.Equal(t, []string{"A1", "A2"}, ids(f.asks(askAccepted)))

	f.task("APP-0003")
	f.cmd("add", "APP-0003", "--issue", "A1", "--issue", "A2")
	assert.Empty(t, f.asks(unsettledAsks...))

	for _, a := range f.asks(askSettled) {
		assert.Equal(t, "APP-0003", a.Created)
	}
}

func TestDeferWritesEachAskIntoItsTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	res := withIssues(docsIssue(""), docsIssue("b"))
	res.Proposal = &proposal{Priority: "high", Reason: "r"}
	f.result("APP-0001", res)
	f.result("APP-0002", closing(kindInvalid, "No fault.", ""))
	f.cmd("answer", "A3", "Create and review")
	f.cmd("defer", "a4")
	assert.Equal(t, stateWaiting, f.states()["APP-0001"])

	out := f.cmd("defer")
	assert.Equal(t, "deferred A1\ndeferred A2\ndeferred A3\ndeferred A5\nnoted APP-0001\nnoted APP-0002\n"+
		"ACTION The run has ended. Write the report.\n", out)
	assert.Equal(t, []string{
		"Review decision: the review reported \"b\", and the user has not decided whether to file it.\n\n## Observed\nx",
		unanswered,
		"Review decision: the review proposed priority high, and the user has not decided. r",
		"Review decision: the review reported \"Docs name a removed flag\", and the user accepted the issue for a task of" +
			" its own. The run ended the question before anyone filed that task.\n\n## Observed\nx",
	}, f.notes("APP-0001"))
	assert.Equal(t, []string{
		"Review decision: the review proposed to close this task as invalid, and the user has not decided. No fault.",
	}, f.notes("APP-0002"))
}

func TestSettledTaskGetsNoteOfEachUnappliedAnswer(t *testing.T) {
	t.Parallel()

	other := retryQuestion()
	other.Question = "Which timeout?"
	unansweredOther := strings.Replace(unanswered, "Should the client retry?", "Which timeout?", 1)

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(retryQuestion(), other))
	f.result("APP-0002", approvedWith(staleTitle()))
	f.cmd("answer", "A1", "Retry")
	f.cmd("defer")
	assert.Equal(t, []string{
		"Review decision: the review asked: Should the client retry? The user answered: Retry",
		unansweredOther,
		staleNote,
	}, f.notes("APP-0001"))

	// A later launch of the task still applies each answer.
	f.cmd("add", "APP-0001")

	resumed := f.launchOne().Task.Resume
	assert.Len(t, resumed.Answers, 1)
	assert.Len(t, resumed.Fixes, 1)
}

func TestSetEndsReviewOfTask(t *testing.T) {
	t.Parallel()

	args := []string{"set", "APP-0001", "noted", "--note", "the user dropped the review"}

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", asking(retryQuestion()))
	f.result("APP-0002", approvedWith(staleTitle()))

	// The first two notes pass, and the third note fails.
	f.failNext("note 2")
	assert.Contains(t, f.refused(args...), "aven note")
	assert.Equal(t, stateWaiting, f.states()["APP-0001"])

	out := f.cmd(args...)
	assert.Regexp(
		t,
		"^ENDED A1 APP-0001 \"Should the client retry\\?\"\nnoted APP-0001\nACTION The set command ended A1"+
			" without an answer\\. Tell the user .* Then: The run has ended\\.",
		out,
	)
	assert.Equal(t, stateNoted, f.states()["APP-0001"])
	assert.Empty(t, f.asks())
	assert.Equal(t, []string{staleNote, unanswered, "the user dropped the review"}, f.notes("APP-0001"))
	assert.Contains(t, f.refused("set", "APP-0002", "closed", "--note", "x"), "set takes only the state noted")
}
