package review

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

// scripted is one agent of a test of the loop.
type scripted struct {
	// value is the result of the agent. A nil value stands for an agent
	// that returned nothing.
	value any

	// label is the label of the agent without the ref of the task.
	label string
}

// agents returns scripted agents from labels and values that alternate.
func agents(pairs ...any) []scripted {
	var found []scripted

	for pair := range slices.Chunk(pairs, 2) {
		found = append(found, scripted{label: fmt.Sprint(pair[0]), value: pair[1]})
	}

	return found
}

// loopCase is the input of a test of the loop. The default cap is 3
// rounds.
type loopCase struct {
	resume *resume
	agents []scripted
	rounds int
}

// run runs [reviewTask] with the scripted agents, which it must ask for in
// their order. It returns the result and each call by its short label.
func (c loopCase) run(t *testing.T) (result, map[string]launch.Call) {
	t.Helper()

	if c.rounds == 0 {
		c.rounds = 3
	}

	input := launchInput{
		Run: "/run", Repo: "/repo", Base: "main", Rounds: c.rounds, Task: launchTask{
			Ref: "APP-0001", Title: "t", Dir: "/run/tasks/APP-0001", Worktree: "/run/wt", Resume: c.resume,
		},
	}
	calls := map[string]launch.Call{}

	value, err := reviewTask(input, func(call launch.Call) (json.RawMessage, error) {
		short := strings.TrimSpace(strings.Replace(call.Label, " APP-0001", "", 1))
		require.Less(t, len(calls), len(c.agents), "unexpected agent %s", short)

		next := c.agents[len(calls)]
		require.Equal(t, next.label, short)

		calls[short] = call

		if next.value == nil {
			return nil, nil
		}

		return json.Marshal(next.value)
	})
	require.NoError(t, err)
	assert.Len(t, calls, len(c.agents))

	return value, calls
}

// proposing returns the result of a reviewer that proposes a close.
func proposing(kind, evidence, duplicateOf string, findings ...finding) review {
	r := reported(findings...)
	r.Verdict = verdictClose
	r.Close = closeProposal{Kind: kind, Evidence: evidence, DuplicateOf: duplicateOf}

	return r
}

// asks returns a change of a revision that leaves questions open.
func asks(questions ...question) func(r *revision) {
	return func(r *revision) { r.Questions = questions }
}

func TestLoop(t *testing.T) {
	t.Parallel()

	var (
		major, minor = reported(majorFinding()), reported(minorFinding())
		both         = reported(majorFinding(), minorFinding())
		fixed        = proposing(kindFixed, "Commit abc.", "")
		unproved     = proposing(kindDuplicate, "e", "")
		upheld       = challenge{Upheld: true, Evidence: "e"}
		refuted      = challenge{Evidence: "still open"}
		revised      = repaired("summary")
		gaveUp       = repaired("summary", func(r *revision) { r.GaveUp, r.Notes = true, "why" })
		questioned   = repaired("summary", asks(retryQuestion()))
		needsReview  = repaired("summary", func(r *revision) { r.NeedsReview = true })
		one, two     = []finding{majorFinding()}, []finding{minorFinding()}
	)

	routed := []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}}
	light := &resume{Round: 3, Fixes: routed, Light: true}
	full := &resume{Round: 3, Fixes: routed}

	tests := map[string]struct {
		loopCase

		want result
	}{
		"a review without findings approves": {
			loopCase{agents: agents("review r1", approval())}, result{Status: statusApproved, Rounds: 1},
		},
		"findings lead to a reviser and a new reviewer": {
			loopCase{agents: agents("review r1", major, "revise r1", revised, "review r2", approval())},
			result{Status: statusApproved, Rounds: 2, Summary: "summary"},
		},
		"an open question needs the user": {
			loopCase{agents: agents("review r1", major, "revise r1", questioned, "review r2", approval())},
			result{Status: statusNeedsUser, Rounds: 2, Summary: "summary", Questions: []question{retryQuestion()}},
		},
		"a later reviser settles a question": {
			loopCase{agents: agents(
				"review r1",
				major,
				"revise r1",
				questioned,
				"review r2",
				major,
				"revise r2",
				revised,
				"review r3",
				approval(),
			)},
			result{Status: statusApproved, Rounds: 3, Summary: "summary"},
		},
		"an upheld close ends the review": {
			loopCase{agents: agents("review r1", fixed, "challenge r1", upheld)},
			result{Status: statusClose, Rounds: 1, Close: &fixed.Close},
		},
		"a refuted close without findings gets another round": {
			loopCase{agents: agents("review r1", fixed, "challenge r1", refuted, "review r2", approval())},
			result{Status: statusApproved, Rounds: 2},
		},
		"a refuted close without findings at the cap": {
			loopCase{rounds: 1, agents: agents("review r1", fixed, "challenge r1", refuted)},
			result{
				Status: statusUnconverged,
				Rounds: 1,
				Notes: "A reviewer proposed to close the task, and the proposal did" +
					" not hold. No reviewer has then reviewed the task as one that stays open.",
			},
		},
		// The task still lacks a review as one that remains open.
		"a refuted close with minor findings gets another round": {
			loopCase{agents: agents(
				"review r1",
				proposing(kindFixed, "e", "", minorFinding()),
				"challenge r1",
				refuted,
				"revise r1",
				revised,
				"review r2",
				approval(),
			)},
			result{Status: statusApproved, Rounds: 2, Summary: "summary"},
		},
		"a close without its proof gets another round": {
			loopCase{agents: agents("review r1", unproved, "review r2", approval())},
			result{Status: statusApproved, Rounds: 2},
		},
		"a final close without its proof": {
			loopCase{rounds: 1, agents: agents("review r1", major, "revise r1", revised, "review final", unproved)},
			result{Status: statusUnconverged, Rounds: 2, Summary: "summary", Notes: unproven},
		},
		"a final close that is upheld": {
			loopCase{rounds: 1, agents: agents(
				"review r1", major, "revise r1", revised, "review final", fixed, "challenge final", upheld,
			)},
			result{Status: statusClose, Rounds: 2, Summary: "summary", Close: &fixed.Close},
		},
		"a final close that is refuted": {
			loopCase{rounds: 1, agents: agents(
				"review r1",
				major,
				"revise r1",
				revised,
				"review final",
				proposing(kindDuplicate, "Same fault.", "APP-0002"),
				"challenge final",
				refuted,
			)},
			result{
				Status:  statusUnconverged,
				Rounds:  2,
				Summary: "summary",
				Notes: "The final reviewer proposed to close the" +
					" task as duplicate of APP-0002: Same fault. A challenger refuted the proposal: still open",
			},
		},
		"the cap runs one bounded review": {
			loopCase{rounds: 2, agents: agents(
				"review r1",
				major,
				"revise r1",
				revised,
				"review r2",
				major,
				"revise r2",
				revised,
				"review final",
				approval(),
			)},
			result{Status: statusApproved, Rounds: 3, Summary: "summary"},
		},
		"open findings at the cap do not converge": {
			loopCase{rounds: 1, agents: agents("review r1", major, "revise r1", revised, "review final", major)},
			result{Status: statusUnconverged, Rounds: 2, Summary: "summary", Findings: one},
		},
		"minor findings at the final review settle the task": {
			loopCase{rounds: 1, agents: agents("review r1", major, "revise r1", revised, "review final", minor)},
			result{Status: statusApproved, Rounds: 2, Summary: "summary", Findings: two},
		},
		"a final reviewer that returns nothing": {
			loopCase{rounds: 1, agents: agents(
				"review r1", major, "revise r1", revised, "review final", nil, "review final retry", nil,
			)},
			result{
				Status: statusUnconverged, Rounds: 2, Summary: "summary", Findings: one,
				Notes: "The final reviewer returned nothing, so the findings of the last round stand unverified.",
			},
		},
		"only minor findings settle after the reviser": {
			loopCase{agents: agents("review r1", minor, "revise r1", revised)},
			result{Status: statusApproved, Rounds: 1, Summary: "summary"},
		},
		"only minor findings at the cap skip the final review": {
			loopCase{rounds: 1, agents: agents("review r1", minor, "revise r1", revised)},
			result{Status: statusApproved, Rounds: 1, Summary: "summary"},
		},
		"only minor findings with a question": {
			loopCase{agents: agents("review r1", minor, "revise r1", questioned)},
			result{Status: statusNeedsUser, Rounds: 1, Summary: "summary", Questions: []question{retryQuestion()}},
		},
		"a major finding beside a minor one buys another round": {
			loopCase{agents: agents("review r1", both, "revise r1", revised, "review r2", approval())},
			result{Status: statusApproved, Rounds: 2, Summary: "summary"},
		},
		"a reviser that gives up": {
			loopCase{agents: agents("review r1", major, "revise r1", gaveUp)},
			result{Status: statusUnconverged, Rounds: 1, Summary: "summary", Notes: "why", Findings: one},
		},
		"an agent that returns nothing gets one retry": {
			loopCase{agents: agents("review r1", nil, "review r1 retry", approval())},
			result{Status: statusApproved, Rounds: 1},
		},
		"an error keeps what the finished agents returned": {
			loopCase{
				agents: agents("review r1", major, "revise r1", questioned, "review r2", nil, "review r2 retry", nil),
			},
			result{
				Status: statusError, Rounds: 2, Summary: "summary", Questions: []question{retryQuestion()},
				Notes: "the reviewer of round 2 returned nothing",
			},
		},
		"a light launch settles without a reviewer": {
			loopCase{resume: light, agents: agents("answers", revised)},
			result{Status: statusApproved, Rounds: 2, Summary: "summary", Applied: true, Unreviewed: true},
		},
		"a light launch with a question": {
			loopCase{resume: light, agents: agents("answers", questioned)},
			result{
				Status: statusNeedsUser, Rounds: 2, Summary: "summary", Applied: true, Unreviewed: true,
				Questions: []question{retryQuestion()},
			},
		},
		"a light launch whose fix changes the work": {
			loopCase{resume: light, agents: agents("answers", needsReview, "review r3", approval())},
			result{Status: statusApproved, Rounds: 3, Summary: "summary", Applied: true},
		},
		"a light launch whose first reviser gives up": {
			loopCase{resume: light, agents: agents("answers", gaveUp)},
			result{
				Status:     statusUnconverged,
				Rounds:     2,
				Summary:    "summary",
				Notes:      "why",
				Applied:    true,
				Unreviewed: true,
			},
		},
		"a full launch whose first reviser gives up": {
			loopCase{resume: full, agents: agents("answers", gaveUp)},
			result{
				Status:     statusUnconverged,
				Rounds:     2,
				Summary:    "summary",
				Notes:      "why",
				Applied:    true,
				Unreviewed: true,
			},
		},
		"a full launch whose later reviser gives up": {
			loopCase{resume: full, agents: agents("answers", revised, "review r3", major, "revise r3", gaveUp)},
			result{
				Status: statusUnconverged, Rounds: 3, Summary: "summary", Notes: "why", Applied: true, Findings: one,
			},
		},
		"an error after the answers": {
			loopCase{resume: light, agents: agents("answers", needsReview, "review r3", nil, "review r3 retry", nil)},
			result{
				Status: statusError, Rounds: 3, Summary: "summary", Applied: true,
				Notes: "the reviewer of round 3 returned nothing",
			},
		},
		"an error before the answers": {
			loopCase{resume: light, agents: agents("answers", nil, "answers retry", nil)},
			result{
				Status: statusError, Rounds: 2,
				Notes: "the reviser that applies the answers and the fixes returned nothing",
			},
		},
		"the cap counts from the first round of the launch": {
			loopCase{rounds: 2, resume: &resume{Round: 4}, agents: agents(
				"review r4",
				major,
				"revise r4",
				revised,
				"review r5",
				major,
				"revise r5",
				revised,
				"review final",
				approval(),
			)},
			result{Status: statusApproved, Rounds: 6, Summary: "summary"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, calls := tc.run(t)

			tc.want.Ref, tc.want.Title = "APP-0001", "t"
			want, err := json.Marshal(tc.want)
			require.NoError(t, err)

			text, err := json.Marshal(got)
			require.NoError(t, err)
			assert.JSONEq(t, strings.ReplaceAll(string(want), "null", "[]"),
				strings.ReplaceAll(string(text), "null", "[]"))

			for short, call := range calls {
				role := roleReviewer
				if strings.HasPrefix(short, "revise") || strings.HasPrefix(short, "answers") {
					role = roleReviser
				}

				// The challenger runs on the model of the reviewer role.
				assert.Equal(t, role, call.Role, short)
			}
		})
	}
}

func TestRevisionOfExactFixes(t *testing.T) {
	t.Parallel()

	const minimal, simplify = "Keep this pass minimal", "whether a simpler solution or a smaller scope"

	major, minor := reported(majorFinding()), reported(minorFinding())

	tests := map[string]struct {
		loopCase

		want map[string]bool
	}{
		"cap": {
			loopCase{rounds: 2, agents: agents(
				"review r1", major, "revise r1", repaired("s"), "review r2", major, "revise r2", repaired("s"),
				"review final", approval(),
			)},
			map[string]bool{"revise r1": false, "revise r2": true},
		},
		"cap of a later launch": {
			loopCase{rounds: 1, resume: &resume{Round: 4}, agents: agents(
				"review r4", major, "revise r4", repaired("s"), "review final", approval(),
			)},
			map[string]bool{"revise r4": true},
		},
		"only minor findings": {
			loopCase{
				agents: agents("review r1", minor, "revise r1", repaired("s")),
			},
			map[string]bool{"revise r1": true},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)

			for short, exact := range tc.want {
				assert.Equal(t, exact, strings.Contains(calls[short].Prompt, minimal), short)
				assert.Equal(t, !exact, strings.Contains(calls[short].Prompt, simplify), short)
			}

			for short, call := range calls {
				assert.Equal(t, short == "review final", strings.Contains(call.Prompt, "This review is narrow"), short)
			}
		})
	}
}

func TestPromptsCarryEarlierRounds(t *testing.T) {
	t.Parallel()

	rebutted := repaired("It holds.", asks(overlapQuestion()), func(r *revision) {
		r.Responses[0].Action = actionRebutted
		r.Proposal = proposal{Priority: "high", Reason: "a <b> & c"}
		r.Issues = []issue{docsIssue("Second")}
	})
	first := reported(majorFinding(), minorFinding())
	first.Issues = []issue{docsIssue("")}

	got, calls := loopCase{rounds: 37, agents: agents(
		"review r1", first, "revise r1", rebutted, "review r2", proposing(kindDuplicate, "Same.", "APP-0002"),
		"challenge r2", challenge{Evidence: "the bug still shows"}, "review r3", approval(),
	)}.run(t)

	assert.Equal(t, &rebutted.Proposal, got.Proposal)
	assert.Equal(t, []question{overlapQuestion()}, got.Questions)

	for _, part := range []string{
		"/run/wt is a throwaway checkout of main", "Read the task with `aven context APP-0001 --full`",
		"aven text get <ref> description", "The best solution is the simplest one",
		"The description holds only what an implementer needs", "Faults in other tasks",
	} {
		assert.Contains(t, calls["review r1"].Prompt, part)
		assert.Contains(t, calls["revise r1"].Prompt, part)
	}

	for _, part := range []string{
		"1. [major] Proposed solution", "2. [minor] Proposed solution", "## Round 1", "such as `1. [minor] Title`",
		"whether a simpler solution or a smaller scope", "in the closes field of the option",
		"\n- Docs name a removed flag\n",
	} {
		assert.Contains(t, calls["revise r1"].Prompt, part)
	}

	for _, part := range []string{
		"The summary from the reviser that last changed the task: It holds.", "review the whole task afresh",
		"1. APP-0002 holds a part of APP-0001. Which task keeps it?\n" +
			"   Options: Close APP-0002 (closes APP-0002 as duplicate of APP-0001) | Keep both\n",
		"\n- Docs name a removed flag\n- Second\n", `so far: {"status":"","priority":"high","project":"","reason":"a <b> & c"}`,
		"Rebuttals so far:\n- Proposed solution: p\n  Rebuttal: d\n",
	} {
		assert.Contains(t, calls["review r2"].Prompt, part)
	}

	assert.Contains(t, calls["challenge r2"].Prompt, "wants to close the task as duplicate of APP-0002. A wrong close")
	assert.Contains(t, calls["challenge r2"].Prompt, "The proof of the reviewer:\nSame.\n")
	assert.Contains(t, calls["challenge r2"].Prompt, "a fault that reproduces does not refute the proposal")
	assert.Contains(
		t,
		calls["review r3"].Prompt,
		"- A reviewer proposed to close the task as duplicate of APP-0002: Same.\n"+
			"  Refutation: the bug still shows\n",
	)

	for short, call := range calls {
		// Agents that know the cap rush or soften their work near it.
		assert.NotContains(t, call.Prompt, "37", short)
		assert.NotContains(t, call.Prompt, "last round", short)
		assert.NotContains(t, call.Prompt, "needs_review", short)
		assert.NotContains(t, call.Prompt, "<no value>", short)

		// Without the path of the database, agents search the filesystem for
		// it or scan every saved transcript. The challenger writes into the
		// history, so it follows the rule for credit too.
		for _, part := range []string{
			"`$XDG_STATE_HOME/claude-audit/audit.db` with `sqlite3 -readonly`",
			"`~/.claude/projects/<project>/<session_id>*`",
			"Credit the user only with the notes that start with \"Review decision:\"", "Never write that the user decided",
		} {
			assert.Contains(t, call.Prompt, part, short)
		}
	}
}

func TestCloseThatIsNoDuplicateNamesNoSurvivor(t *testing.T) {
	t.Parallel()

	q := overlapQuestion()
	q.Options[0].Closes[0].Kind = kindInvalid

	_, calls := loopCase{agents: agents(
		"review r1", reported(majorFinding()), "revise r1", repaired("s", asks(q)),
		"review r2", proposing(kindFixed, "e", "APP-0002"), "challenge r2", challenge{Upheld: true},
	)}.run(t)
	assert.Contains(t, calls["review r2"].Prompt, "Close APP-0002 (closes APP-0002 as invalid) | Keep both")
	assert.Contains(t, calls["challenge r2"].Prompt, "wants to close the task as fixed. A wrong")
}

func TestPromptOfFirstReviser(t *testing.T) {
	t.Parallel()

	answered := []userAnswer{{Question: "Should the client retry?", Answer: "Twice"}}
	settled := []orchestratorAnswer{{Question: "Which port?", Answer: "80", Reason: "The user said so."}}
	routed := []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}}

	const (
		ofUser         = "The user answered these questions of an earlier launch:\n- Question: Should the client retry?\n  Answer: Twice\n"
		ofOrchestrator = "The orchestrator answered these questions of an earlier launch, and the user did not see them:\n" +
			"- Question: Which port?\n  Answer: 80\n  Reason: The user said so.\n"
		ofReviews = "- From the review of APP-0002: The title is stale.\n  Change: Retitle it.\nThese fixes are not decisions"
	)

	tests := map[string]struct {
		opening string
		lists   []string
		resume  resume
	}{
		"answers": {
			resume: resume{Answers: answered}, lists: []string{ofUser},
			opening: "You apply the answers of the user to one tracked task.",
		},
		"answers of the orchestrator": {
			resume: resume{Orchestrated: settled}, lists: []string{ofOrchestrator},
			opening: "You apply the answers of the orchestrator to one tracked task.",
		},
		"fixes": {
			resume: resume{Fixes: routed}, lists: []string{ofReviews},
			opening: "You apply the fixes that the reviews of other tasks found to one tracked task.",
		},
		"all": {
			resume: resume{Answers: answered, Orchestrated: settled, Fixes: routed},
			lists:  []string{ofUser, ofOrchestrator, ofReviews},
			opening: "You apply the answers of the user and the answers of the orchestrator and the fixes that the reviews of" +
				" other tasks found to one tracked task.",
		},
		"light": {
			resume: resume{Fixes: routed, Light: true}, lists: []string{ofReviews},
			opening: "You apply the fixes that the reviews of other tasks found to one tracked task.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.resume.Round = 4
			tc.resume.Asked = []string{"Should the client retry?"}
			tc.resume.Reported = []string{"Docs name a removed flag"}

			// An earlier launch reported the issue, so the result drops it.
			first := repaired("s", func(r *revision) {
				r.NeedsReview = true
				r.Issues = []issue{docsIssue("")}
			})
			got, calls := loopCase{resume: &tc.resume, agents: agents("answers", first, "review r4", approval())}.run(t)
			assert.Empty(t, got.Issues)

			prompt := calls["answers"].Prompt
			assert.True(t, strings.HasPrefix(prompt, tc.opening), prompt[:200])
			assert.Contains(t, prompt, "## Answers before round 4")
			assert.Contains(t, prompt, "make one change that settles all of them")

			for _, prompt := range []string{prompt, calls["review r4"].Prompt} {
				for _, list := range []string{ofUser, ofOrchestrator, ofReviews} {
					assert.Equal(t, slices.Contains(tc.lists, list), strings.Contains(prompt, list), list)
				}

				assert.Contains(t, prompt, "already asked the user:\n- Should the client retry?\n")
				assert.Contains(t, prompt, "already reported:\n- Docs name a removed flag\n")
			}

			assert.Equal(t, tc.resume.Light, strings.Contains(prompt, "A review already approved this task"))
			assert.Equal(t, tc.resume.Light, strings.Contains(calls["answers"].Schema, `"needs_review"`))
			assert.NotContains(t, calls["review r4"].Schema, "needs_review")
		})
	}
}

func TestLastReviserSetsChanges(t *testing.T) {
	t.Parallel()

	listing := func(changes ...string) revision {
		return repaired("s", func(r *revision) { r.Changes = changes })
	}

	const (
		none  = "The changelog so far:\nnone\n"
		first = "The changelog so far:\n- Title: a\n- Links: b\n"
		// The program replaces the note, so no reviser corrects it.
		exempt = `Leave out a note that starts with "The review changed this task:"`
	)

	got, calls := loopCase{agents: agents(
		"review r1", reported(majorFinding()), "revise r1", listing("Title:\n a", " ", "Links: b"),
		"review r2", reported(majorFinding()), "revise r2", listing("Title: c"), "review r3", approval(),
	)}.run(t)
	assert.Equal(t, []string{"Title: c"}, got.Changes)
	assert.Contains(t, calls["revise r1"].Prompt, none)
	assert.Contains(t, calls["revise r1"].Prompt, "Compare the task with /run/tasks/APP-0001/before.md")
	assert.Contains(t, calls["revise r2"].Prompt, first)
	assert.Contains(t, calls["revise r2"].Prompt, exempt)

	// A launch without a reviser keeps the changes of the earlier launches.
	later := &resume{Round: 2, Changes: []string{"Title: a", "Links: b"}}
	got, _ = loopCase{resume: later, agents: agents("review r2", approval())}.run(t)
	assert.Equal(t, later.Changes, got.Changes)

	later.Fixes = []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}}
	_, calls = loopCase{resume: later, agents: agents("answers", listing(), "review r2", approval())}.run(t)
	assert.Contains(t, calls["answers"].Prompt, first)
	assert.Contains(t, calls["answers"].Prompt, exempt)
}

func TestQuestionKeeps2To4Options(t *testing.T) {
	t.Parallel()

	many, one := retryQuestion(), retryQuestion()
	many.Options = slices.Repeat(many.Options[:1], 6)
	one.Options = one.Options[:1]

	got, _ := loopCase{agents: agents(
		"review r1", reported(minorFinding()), "revise r1", repaired("s", asks(many, one)),
	)}.run(t)
	require.Len(t, got.Questions, 1)
	assert.Len(t, got.Questions[0].Options, 4)
}

func TestEachIssueAndFixReachesResultOneTime(t *testing.T) {
	t.Parallel()

	handed, own := staleTitle(), staleTitle()
	handed.Ref, own.Ref = "APP-0002", "app-0001"
	first := reported(majorFinding())
	first.Issues = []issue{docsIssue("")}
	first.Fixes = []fix{handed, own}

	got, _ := loopCase{agents: agents(
		"review r1", first, "revise r1", repaired("s", func(r *revision) {
			r.Issues = []issue{splitIssue("Second"), docsIssue("DOCS NAME A REMOVED FLAG")}
			r.Fixes = []fix{handed}
		}), "review r2", approval(),
	)}.run(t)
	assert.Equal(t, []issue{docsIssue(""), splitIssue("Second")}, got.Issues)
	assert.Equal(t, []fix{handed}, got.Fixes)
}

func TestPromptReadsQueuedFixesOfOneTask(t *testing.T) {
	t.Parallel()

	queued := func(names ...string) *task {
		t := &task{State: statePending}
		for _, name := range names {
			t.Answers = append(
				t.Answers,
				&answer{From: "APP-0009", Problem: name + " is stale.", Fix: "Edit " + name + "."},
			)
		}

		return t
	}
	row := func(name string) string {
		return "- From the review of APP-0009: " + name + " is stale.\n  Change: Edit " + name + ".\n"
	}

	// APP-00010 starts with the ref of another task.
	st := &state{Tasks: map[string]*task{
		"APP-0001": queued("Title", "Scope"), "APP-0002": queued(), "APP-00010": queued("Link"),
	}}
	file := filepath.Join(t.TempDir(), "fixes.md")
	require.NoError(t, os.WriteFile(file, []byte(st.fixesText()), 0o644))

	_, calls := loopCase{
		resume: &resume{Round: 3, Fixes: []routedFix{{From: "APP-0002", Problem: "p", Fix: "f"}}},
		agents: agents("answers", repaired("s"), "review r3", reported(minorFinding()), "revise r3", repaired("s")),
	}.run(t)

	command := ""

	for short, call := range calls {
		// The command is the only text that names the file.
		assert.Equal(t, 1, strings.Count(call.Prompt, "fixes.md"), short)

		found := regexp.MustCompile("`(awk [^`]* /run/fixes\\.md)`").FindStringSubmatch(call.Prompt)
		require.NotNil(t, found, short)

		command = found[1]
	}

	for ref, want := range map[string]string{
		"APP-0001": "## APP-0001\n\n" + row("Title") + row("Scope"), "APP-0002": "",
		"APP-00010": "## APP-00010\n\n" + row("Link"),
	} {
		script := strings.NewReplacer("<ref>", ref, "/run/fixes.md", "'"+file+"'").Replace(command)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
		cmd.Env = []string{"PATH=" + systemPath}

		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		assert.Equal(t, strings.TrimSpace(want), strings.TrimSpace(string(out)), ref)
	}
}

func TestSchemaOfReviserRefusesQuestionThatUserCannotAnswer(t *testing.T) {
	t.Parallel()

	_, calls := loopCase{agents: agents("review r1", reported(minorFinding()), "revise r1", repaired("s"))}.run(t)
	schema := calls["revise r1"].Schema

	// The result of an agent holds each field of the schema.
	valid := func() map[string]any {
		return map[string]any{
			"header": "Retry", "question": "Should the client retry?", "options": []any{
				map[string]any{"label": "Retry", "description": "d", "closes": []any{
					map[string]any{"ref": "APP-0002", "kind": "fixed", "duplicate_of": ""},
				}},
			},
		}
	}

	tests := map[string]struct {
		old, change string
		want        []string
	}{
		"valid": {},
		"no text": {
			old:  "Should the client retry?",
			want: []string{"the result.questions[0].question must not be empty"},
		},
		"a blank label": {
			old:    `"label":"Retry"`,
			change: `"label":" "`,
			want:   []string{"the result.questions[0].options[0].label must not be empty"},
		},
		"no ref": {
			old:  "APP-0002",
			want: []string{"the result.questions[0].options[0].closes[0].ref must not be empty"},
		},
		"an unknown kind": {
			old:    "fixed\",\"ref",
			change: "gone\",\"ref",
			want: []string{
				`the result.questions[0].options[0].closes[0].kind must be one of "fixed", "duplicate", "invalid", "wontfix"`,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			question, err := json.Marshal(valid())
			require.NoError(t, err)

			result, err := json.Marshal(repaired("s"))
			require.NoError(t, err)

			text := strings.Replace(string(result), `"questions":[]`, `"questions":[`+string(question)+`]`, 1)

			if tc.old != "" {
				require.Contains(t, text, tc.old)

				text = strings.Replace(text, tc.old, tc.change, 1)
			}

			file := filepath.Join(t.TempDir(), "1-1.json")
			require.NoError(t, os.WriteFile(file, []byte(text), 0o644))
			require.NoError(
				t,
				os.WriteFile(filepath.Join(filepath.Dir(file), "1-1.schema.json"), []byte(schema), 0o644),
			)

			got, err := launch.Check(file)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestEachSchemaRequiresItsProperties(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"review.tmpl", "challenge.tmpl", "revise.tmpl", "answers.tmpl"} {
		text, err := renderSchema(name, true)
		require.NoError(t, err)

		var schema any

		require.NoError(t, json.Unmarshal([]byte(text), &schema))
		checkRequired(t, name, schema)
	}
}

// checkRequired checks that each object of a schema requires each of its
// properties.
func checkRequired(t *testing.T, where string, schema any) {
	t.Helper()

	node, ok := schema.(map[string]any)
	if !ok {
		return
	}

	if properties, ok := node["properties"].(map[string]any); ok {
		var names []any

		for name, property := range properties {
			names = append(names, name)

			checkRequired(t, where+"."+name, property)
		}

		assert.ElementsMatch(t, names, node["required"], where)
	}

	checkRequired(t, where+"[]", node["items"])
}
