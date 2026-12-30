package closer

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

// The authors of the summaries, the notes, and the defects of a test of the
// loop. byEarlier stands for the agents of an earlier launch.
const (
	byEarlier     = "the earlier launch"
	byImplementer = "the implementer"
	bySync        = "the sync agent"
	byFixer1      = "fixer 1"
	byFixer2      = "fixer 2"
	byNarrow      = "the narrowing agent"
)

const (
	loopSyncReason   = "the merge conflicts"
	loopRejectReason = "the approach cannot work"
)

// The actions of the results of a test of the loop.
const (
	loopLand = "Land the task: run `aven-ultra close land " + ref + " --next` in a background Bash call."

	// loopFile files one follow-up.
	loopFile = "File each entry of followups as an aven task: run `aven-ultra close file " + ref + " /run/tasks/" + ref +
		"/result-1.json F1`. When the command fails, repair the cause that its error names, and run it again. Then land" +
		" the task: run `aven-ultra close land " + ref + " --next` in a background Bash call."

	loopBounded = " The last review covered only the final fixes and any merge of the base branch that came with them," +
		" so record the task in notes.md."

	// loopClose lacks its first letter, because a pull request before it
	// changes the case of that letter.
	loopClose = "lose the task: run `aven-ultra close set " + ref + " closed --note '<the evidence>'` with the evidence" +
		" that the notes give. The command adds the note to the aven task and sets the aven task to done."

	loopNoteCommand = "`aven-ultra close set " + ref + " noted --note '<the reason and the open findings>'`"

	loopNote = "Note the task: run " + loopNoteCommand + ". The command adds the note to the aven task, with each branch" +
		" of the task and the work clone that holds it, sets the aven task to todo, and keeps the branch. Describe the" +
		" findings in the note, and do not count the review rounds or the relaunches there. Do not force the task through."
)

// loopRelaunch returns the action of an error. flags are the flags of the
// relaunch, after a space.
func loopRelaunch(flags string) string {
	return "Relaunch the task one time: run `aven-ultra close args " + ref + flags + "`, and start the agent that it" +
		" prints. If that relaunch ends in error as well, note the task with " + loopNoteCommand + "."
}

// scriptedAgent is one agent of a test of the loop.
type scriptedAgent struct {
	// value is the result of the agent. A nil value stands for an agent
	// that returned nothing.
	value any

	// label is the label of the agent without the ref of the task.
	label string
}

type loopScript []scriptedAgent

// loopAgents returns scripted agents from labels and values that alternate.
func loopAgents(pairs ...any) loopScript {
	return loopScript{}.then(pairs...)
}

// then returns the script with more agents.
func (s loopScript) then(pairs ...any) loopScript {
	s = slices.Clone(s)
	for pair := range slices.Chunk(pairs, 2) {
		s = append(s, scriptedAgent{label: fmt.Sprint(pair[0]), value: pair[1]})
	}

	return s
}

// loopCase is the input of a test of the loop. The default cap is 6 rounds.
type loopCase struct {
	resume *resume

	// edit changes the input of the launch.
	edit   func(input *launchInput)
	agents loopScript
	rounds int
}

// run runs [closeTask] with the scripted agents, which it must ask for in
// their order. It returns the result and each call by its short label.
func (c loopCase) run(t *testing.T) (result, map[string]launch.Call) {
	t.Helper()

	if c.rounds == 0 {
		c.rounds = 6
	}

	input := launchInput{
		Run: "/run", Repo: "/repo", Base: "main", Rounds: c.rounds, Result: "/run/tasks/" + ref + "/result-1.json",
		Task: launchTask{
			Ref:      ref,
			Title:    "t",
			Worktree: "/repo/wt",
			Branch:   "task/" + ref,
			Dir:      "/run/tasks/" + ref,
			Resume:   c.resume,
		},
	}
	if c.edit != nil {
		c.edit(&input)
	}

	calls := map[string]launch.Call{}
	value, err := closeTask(input, func(call launch.Call) (json.RawMessage, error) {
		short := strings.Replace(call.Label, " "+ref, "", 1)
		require.Less(t, len(calls), len(c.agents), "unexpected agent %s", short)

		next := c.agents[len(calls)]
		require.Equal(t, next.label, short)

		calls[short] = call

		if next.value == nil {
			return nil, nil
		}

		return loopChecked(t, call, next.value), nil
	})
	require.NoError(t, err)
	assert.Len(t, calls, len(c.agents))

	return value, calls
}

// loopChecked encodes the result of an agent, which must match the schema
// of its call.
func loopChecked(t *testing.T, call launch.Call, value any) json.RawMessage {
	t.Helper()

	data, err := json.Marshal(value)
	require.NoError(t, err)

	f := &fixture{t: t}
	dir := t.TempDir()
	f.write(call.Schema, dir, "agent.schema.json")

	faults, err := launch.Check(f.write(string(data), dir, "agent.json"))
	require.NoError(t, err)
	require.Empty(t, faults, call.Label)

	return data
}

func loopSummary(author string) string { return "summary by " + author }
func loopNotes(author string) string   { return "notes by " + author }

// loopDefects returns the one defect that each author reports.
func loopDefects(authors ...string) []newTask {
	defects := []newTask{}
	for _, author := range authors {
		defects = append(defects, newTask{
			Title: "defect by " + author, Type: "fix", Description: "## Observed\nthe fault that " + author + " found",
		})
	}

	return defects
}

func loopFinding(severity string) finding {
	return finding{Severity: severity, Location: "a.py:1", Problem: "p", Evidence: "e", Fix: "f"}
}

// loopReview returns a review of a change that improves the base branch. It
// approves a change without findings.
func loopReview(findings ...finding) review {
	if len(findings) == 0 {
		return review{Verdict: "approve", ImprovesBase: true, Findings: []finding{}}
	}

	return review{Verdict: "changes", ImprovesBase: true, Findings: findings}
}

// loopTested returns a major finding whose fix the reviewer tested.
func loopTested() finding {
	f := loopFinding("major")
	f.FixTested = true

	return f
}

func loopRejection(findings ...finding) review {
	return review{Verdict: "reject", RejectReason: loopRejectReason, Findings: findings}
}

func loopImplementation(status string) implementation {
	return implementation{
		Status: status, Summary: loopSummary(byImplementer), Notes: loopNotes(byImplementer),
		Defects: loopDefects(byImplementer),
	}
}

func loopSync(status string) syncReport {
	return syncReport{Report: "report by the sync agent", implementation: implementation{
		Status: status, Summary: loopSummary(bySync), Notes: loopNotes(bySync), Defects: loopDefects(bySync),
	}}
}

// loopRepair returns the result of the fixer with a number, which fixed the
// only finding.
func loopRepair(number int, edits ...func(r *repair)) repair {
	author := fmt.Sprintf("fixer %d", number)

	r := repair{
		Summary: loopSummary(author), Notes: loopNotes(author), Defects: loopDefects(author),
		Responses: []response{{Finding: 1, Action: "fixed", Detail: "d"}}, Withdrawn: []int{},
	}
	for _, edit := range edits {
		edit(&r)
	}

	return r
}

func loopWithdraws(numbers ...int) func(r *repair) {
	return func(r *repair) { r.Withdrawn = numbers }
}

func loopNarrowing(followups int) narrowed {
	return narrowed{
		Summary: loopSummary(byNarrow), Notes: loopNotes(byNarrow), Defects: loopDefects(byNarrow),
		Followups: slices.Repeat([]newTask{{Title: "t", Type: "fix", Description: "d"}}, followups),
	}
}

// loopResume returns what a relaunch learns after one finished round.
func loopResume() *resume {
	return &resume{Round: 2, LastRound: 6, Summary: loopSummary(byEarlier), Notes: loopNotes(byEarlier)}
}

// loopResync returns what a launch with a sync agent learns.
func loopResync() *resume {
	r := loopResume()
	r.LastRound, r.Sync = 3, loopSyncReason

	return r
}

// loopUnstored drops the summary and the notes of a relaunch, as for a task
// whose agents stored nothing.
func loopUnstored(r *resume) *resume {
	r.Summary, r.Notes = "", ""

	return r
}

func TestLoopResults(t *testing.T) {
	t.Parallel()

	const finalSilent = "the final reviewer returned nothing, so the findings of the last round stand unverified"

	var (
		major, minor = loopFinding("major"), loopFinding("minor")
		regression   = finding{Severity: "minor", Location: "a.py:1", Problem: "p", Regression: true}
		one, minors  = []finding{major}, []finding{minor}

		approve, changes, reject = loopReview(), loopReview(major), loopRejection(major)
		onlyMinor                = loopReview(minor)
		noImprovement            = review{Verdict: "changes", Findings: minors}
		rejectedMinor            = review{
			Verdict: "reject", RejectReason: loopRejectReason, Findings: minors, ImprovesBase: true,
		}

		implemented    = loopImplementation("implemented")
		noDefect       = implementation{Status: "implemented", Defects: []newTask{}}
		synced         = loopSync("synced")
		fixed, refixed = loopRepair(1), loopRepair(2)
		gaveUp         = loopRepair(1, func(r *repair) { r.GaveUp = true })
		narrowing      = loopNarrowing(1)

		reviewed  = loopAgents("impl", implemented, "review r1", changes)
		firstFix  = reviewed.then("fix r1", fixed)
		secondFix = firstFix.then("review r2", changes, "fix r2", refixed)
		minorFix  = loopAgents("impl", implemented, "review r1", onlyMinor, "fix r1", fixed)
		narrows   = firstFix.then("review final", changes)
	)

	// author names the agent whose summary and notes the result holds, and
	// defects names the agents whose defects it lists. The notes of want
	// take the place of the notes of the author.
	tests := map[string]struct {
		loopCase

		want    result
		author  string
		defects []string
	}{
		"the first review approves": {
			loopCase{agents: loopAgents("impl", implemented, "review r1", approve)},
			result{Status: "approved", Rounds: 1, Action: loopLand},
			byImplementer,
			[]string{byImplementer},
		},
		"the implementer reports no defect": {
			loopCase{agents: loopAgents("impl", noDefect, "review r1", approve)},
			result{Status: "approved", Rounds: 1, Action: loopLand},
			"", nil,
		},
		"the implementer finds the task obsolete": {
			loopCase{agents: loopAgents("impl", loopImplementation("obsolete"))},
			result{Status: "obsolete", Action: "C" + loopClose},
			byImplementer,
			[]string{byImplementer},
		},
		"the implementer abandons the task": {
			loopCase{agents: loopAgents("impl", loopImplementation("abandoned"))},
			result{Status: "abandoned", Action: loopNote},
			byImplementer,
			[]string{byImplementer},
		},
		"the implementer returns nothing": {
			loopCase{agents: loopAgents("impl", nil, "impl retry", nil)},
			result{Status: "error", Action: loopRelaunch(""), Notes: "the implementer returned nothing"},
			"", nil,
		},
		"a review rejects": {
			loopCase{agents: loopAgents("impl", implemented, "review r1", reject)},
			result{Status: "rejected", Rounds: 1, Action: loopNote, Findings: one, Notes: loopRejectReason},
			byImplementer,
			[]string{byImplementer},
		},
		"a reviewer returns nothing": {
			loopCase{agents: loopAgents("impl", implemented, "review r1", nil, "review r1 retry", nil)},
			result{
				Status: "error", Rounds: 1, Action: loopRelaunch(""), Notes: "the reviewer of round 1 returned nothing",
			},
			byImplementer,
			[]string{byImplementer},
		},

		"a fix round": {
			loopCase{agents: firstFix.then("review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"two fix rounds": {
			loopCase{agents: secondFix.then("review r3", approve)},
			result{Status: "approved", Rounds: 3, Action: loopLand},
			byFixer2,
			[]string{byImplementer, byFixer1, byFixer2},
		},
		"a fixer withdraws the defect of the implementer": {
			loopCase{agents: reviewed.then("fix r1", loopRepair(1, loopWithdraws(1)), "review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byFixer1},
		},
		"a fixer withdraws the defect of an earlier fixer": {
			loopCase{agents: firstFix.then(
				"review r2", changes, "fix r2", loopRepair(2, loopWithdraws(2)), "review r3", approve,
			)},
			result{Status: "approved", Rounds: 3, Action: loopLand},
			byFixer2,
			[]string{byImplementer, byFixer2},
		},
		// The list holds one defect, so number 2 names none so far. The defect
		// that the fixer adds takes that number only in the next round.
		"a fixer withdraws a number that the list lacks": {
			loopCase{agents: reviewed.then("fix r1", loopRepair(1, loopWithdraws(0, 2)), "review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a fixer gives up": {
			loopCase{agents: reviewed.then("fix r1", gaveUp)},
			result{Status: "abandoned", Rounds: 1, Action: loopNote, Findings: one},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a fixer returns nothing": {
			loopCase{agents: reviewed.then("fix r1", nil, "fix r1 retry", nil)},
			result{
				Status: "error", Rounds: 1, Action: loopRelaunch(""), Findings: one,
				Notes: "the fixer of round 1 returned nothing",
			},
			byImplementer,
			[]string{byImplementer},
		},
		"a review rejects after a fix round": {
			loopCase{agents: firstFix.then("review r2", reject)},
			result{Status: "rejected", Rounds: 2, Action: loopNote, Findings: one, Notes: loopRejectReason},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a reviewer returns nothing after a fix round": {
			loopCase{agents: firstFix.then("review r2", nil, "review r2 retry", nil)},
			result{
				Status: "error", Rounds: 2, Action: loopRelaunch(""), Notes: "the reviewer of round 2 returned nothing",
			},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},

		"the final cycle approves": {
			loopCase{rounds: 1, agents: firstFix.then("review final", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand + loopBounded, BoundedReview: true},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"the change lands with open findings": {
			loopCase{rounds: 1, agents: narrows.then("narrow", narrowing)},
			result{
				Status: "landable", Rounds: 2, Action: loopFile + loopBounded, BoundedReview: true, Findings: one,
				Followups: narrowing.Followups,
			},
			byNarrow,
			[]string{byImplementer, byFixer1, byNarrow},
		},
		"the change lands with two follow-ups": {
			loopCase{rounds: 1, agents: narrows.then("narrow", loopNarrowing(2))},
			result{
				Status:        "landable",
				Rounds:        2,
				BoundedReview: true,
				Findings:      one,
				Followups:     loopNarrowing(2).Followups,
				Action:        strings.Replace(loopFile, " F1`", " F1 F2`", 1) + loopBounded,
			},
			byNarrow,
			[]string{byImplementer, byFixer1, byNarrow},
		},
		"the change lands without a follow-up": {
			loopCase{rounds: 1, agents: narrows.then("narrow", loopNarrowing(0))},
			result{
				Status: "landable", Rounds: 2, Action: loopLand + loopBounded, BoundedReview: true, Findings: one,
			},
			byNarrow,
			[]string{byImplementer, byFixer1, byNarrow},
		},
		"the narrowing agent returns nothing": {
			loopCase{rounds: 1, agents: narrows.then("narrow", nil, "narrow retry", nil)},
			result{
				Status: "unconverged", Rounds: 2, Action: loopNote, BoundedReview: true, Findings: one,
				Notes: "the change is a strict improvement, but the narrowing agent returned nothing",
			},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"the final review rejects": {
			loopCase{rounds: 1, agents: firstFix.then("review final", reject)},
			result{
				Status: "unconverged", Rounds: 2, Action: loopNote, BoundedReview: true, Findings: one,
				Notes: loopRejectReason,
			},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"the final reviewer returns nothing": {
			loopCase{rounds: 1, agents: firstFix.then("review final", nil, "review final retry", nil)},
			result{
				Status:        "unconverged",
				Rounds:        2,
				Action:        loopNote,
				BoundedReview: true,
				Findings:      one,
				Notes:         finalSilent,
			},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},

		"a relaunch that the first review approves": {
			loopCase{resume: loopResume(), agents: loopAgents("review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byEarlier, nil,
		},
		"a relaunch of a task that stored nothing": {
			loopCase{resume: loopUnstored(loopResume()), agents: loopAgents("review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			"", nil,
		},
		"a relaunch that the first review rejects": {
			loopCase{resume: loopResume(), agents: loopAgents("review r2", reject)},
			result{Status: "rejected", Rounds: 2, Action: loopNote, Findings: one, Notes: loopRejectReason},
			byEarlier, nil,
		},
		"a relaunch with a fix round": {
			loopCase{
				resume: loopResume(), agents: loopAgents("review r2", changes, "fix r2", refixed, "review r3", approve),
			},
			result{Status: "approved", Rounds: 3, Action: loopLand},
			byFixer2,
			[]string{byFixer2},
		},

		"a sync agent abandons the task": {
			loopCase{resume: loopResync(), agents: loopAgents("sync", loopSync("abandoned"))},
			result{Status: "abandoned", Action: loopNote},
			bySync,
			[]string{bySync},
		},
		"a sync agent returns nothing": {
			loopCase{resume: loopResync(), agents: loopAgents("sync", nil, "sync retry", nil)},
			result{
				Status: "error", Action: loopRelaunch(" --sync '" + loopSyncReason + "'"),
				Notes: "the sync agent returned nothing",
			},
			byEarlier, nil,
		},
		"a sync that the review approves": {
			loopCase{resume: loopResync(), agents: loopAgents("sync", synced, "review r2", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			bySync,
			[]string{bySync},
		},
		"a sync with a fix round": {
			loopCase{resume: loopResync(), agents: loopAgents(
				"sync", synced, "review r2", changes, "fix r2", refixed, "review r3", approve,
			)},
			result{Status: "approved", Rounds: 3, Action: loopLand},
			byFixer2,
			[]string{bySync, byFixer2},
		},
		// A sync relaunch runs the review rounds of every other launch, so it
		// can reach the cap.
		"a sync that lands with open findings": {
			loopCase{resume: loopResync(), agents: loopAgents(
				"sync", synced, "review r2", changes, "fix r2", refixed, "review r3", changes, "fix r3", loopRepair(3),
				"review final", changes, "narrow", narrowing,
			)},
			result{
				Status: "landable", Rounds: 4, Action: loopFile + loopBounded, BoundedReview: true, Findings: one,
				Followups: narrowing.Followups,
			},
			byNarrow,
			[]string{bySync, byFixer2, "fixer 3", byNarrow},
		},

		// A round whose findings are all minor and none a regression starts
		// the bounded cycle before the cap.
		"a minor round that the bounded review approves": {
			loopCase{agents: minorFix.then("review r1 bounded", approve)},
			result{Status: "approved", Rounds: 2, Action: loopLand + loopBounded, BoundedReview: true},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a bounded review with minor findings": {
			loopCase{agents: minorFix.then("review r1 bounded", onlyMinor, "narrow", narrowing)},
			result{
				Status: "landable", Rounds: 2, Action: loopFile + loopBounded, BoundedReview: true, Findings: minors,
				Followups: narrowing.Followups,
			},
			byNarrow,
			[]string{byImplementer, byFixer1, byNarrow},
		},
		"a minor regression takes a full round": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", loopReview(regression), "fix r1", fixed, "review r2", approve,
			)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a major finding beside a minor one takes a full round": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", loopReview(minor, major), "fix r1", fixed, "review r2", approve,
			)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a bounded review with a major finding": {
			loopCase{agents: minorFix.then("review r1 bounded", changes, "fix r2", refixed, "review r3", approve)},
			result{Status: "approved", Rounds: 3, Action: loopLand},
			byFixer2,
			[]string{byImplementer, byFixer1, byFixer2},
		},
		"a bounded review of a change that is no improvement": {
			loopCase{agents: minorFix.then(
				"review r1 bounded", noImprovement, "fix r2", refixed, "review r2 bounded", approve,
			)},
			result{Status: "approved", Rounds: 3, Action: loopLand + loopBounded, BoundedReview: true},
			byFixer2,
			[]string{byImplementer, byFixer1, byFixer2},
		},
		"a bounded review that rejects": {
			loopCase{agents: minorFix.then("review r1 bounded", reject)},
			result{Status: "rejected", Rounds: 2, Action: loopNote, Findings: one, Notes: loopRejectReason},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		// Only the verdict keeps this change from the narrowing agent.
		"a bounded review that rejects an improvement with minor findings": {
			loopCase{agents: minorFix.then("review r1 bounded", rejectedMinor)},
			result{Status: "rejected", Rounds: 2, Action: loopNote, Findings: minors, Notes: loopRejectReason},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a bounded review that approves a change that is no improvement": {
			loopCase{agents: minorFix.then("review r1 bounded", review{Verdict: "approve", Findings: []finding{}})},
			result{Status: "approved", Rounds: 2, Action: loopLand + loopBounded, BoundedReview: true},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		"a bounded reviewer returns nothing": {
			loopCase{agents: minorFix.then(
				"review r1 bounded", nil, "review r1 bounded retry", nil, "review r2", approve,
			)},
			result{Status: "approved", Rounds: 2, Action: loopLand},
			byFixer1,
			[]string{byImplementer, byFixer1},
		},
		// The bounded review at the cap has the label of the final review,
		// and an open major finding lands there.
		"a minor round at the cap": {
			loopCase{rounds: 2, agents: firstFix.then(
				"review r2", onlyMinor, "fix r2", refixed, "review final", changes, "narrow", narrowing,
			)},
			result{
				Status: "landable", Rounds: 3, Action: loopFile + loopBounded, BoundedReview: true, Findings: one,
				Followups: narrowing.Followups,
			},
			byNarrow,
			[]string{byImplementer, byFixer1, byFixer2, byNarrow},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, _ := tc.run(t)

			want := tc.want
			want.Ref, want.Title, want.Defects = ref, "t", loopDefects(tc.defects...)

			if tc.author != "" {
				want.Summary = loopSummary(tc.author)
			}

			if tc.author != "" && want.Notes == "" {
				want.Notes = loopNotes(tc.author)
			}

			// The output holds an empty list, not null.
			want.Findings = append([]finding{}, want.Findings...)
			want.Followups = append([]newTask{}, want.Followups...)

			assert.Equal(t, want, got)
		})
	}
}

func TestFinalReviewWithRegressionDoesNotLand(t *testing.T) {
	t.Parallel()

	regression := loopFinding("minor")
	regression.Regression = true

	for _, final := range []review{
		loopReview(regression),
		{Verdict: "changes", Findings: []finding{loopFinding("minor")}},
	} {
		got, _ := loopCase{rounds: 1, agents: loopAgents(
			"impl", loopImplementation("implemented"), "review r1", loopReview(loopFinding("major")),
			"fix r1", loopRepair(1), "review final", final,
		)}.run(t)

		assert.Equal(t, statusUnconverged, got.Status)
		assert.Equal(t, final.Findings, got.Findings)
	}
}

func TestUnconvergedTaskWithTestedFixGetsRelaunch(t *testing.T) {
	t.Parallel()

	const reason = "A review left these findings open:\n" +
		"1. [minor] a.py:1\n   Problem: p\n   Evidence: e\n   Fix: f\n" +
		"2. [major] b's.py:2\n   Problem: p\n   Evidence: e\n   Fix: f\n   The reviewer tested this fix."

	tested := loopTested()
	tested.Location, tested.Regression = "b's.py:2", true

	open := []finding{loopFinding("minor"), tested}
	script := func(before review, pairs ...any) loopScript {
		return loopAgents(
			"impl", loopImplementation("implemented"), "review r1", before, "fix r1", loopRepair(1),
		).then(pairs...)
	}
	changes := loopReview(loopFinding("major"))
	improves := loopReview(loopFinding("minor"), loopTested())

	tests := map[string]struct {
		loopCase

		// want is the reason of the relaunch. It is empty when the action
		// notes the task.
		want string
	}{
		"a tested fix": {
			loopCase{agents: script(changes, "review final", loopReview(open...))}, reason,
		},
		"a tested fix of a change that is no improvement": {
			loopCase{agents: script(changes, "review final", review{Verdict: "changes", Findings: open})}, reason,
		},
		"a narrowing agent that returns nothing": {
			loopCase{agents: script(changes, "review final", improves, "narrow", nil, "narrow retry", nil)},
			strings.Replace(reason, "b's.py:2", "a.py:1", 1),
		},
		"the last relaunch": {
			loopCase{
				edit:   func(input *launchInput) { input.Task.Repairs = maxRepairs - 1 },
				agents: script(changes, "review final", loopReview(open...)),
			},
			reason,
		},
		"a task without a relaunch left": {
			loopCase{
				edit:   func(input *launchInput) { input.Task.Repairs = maxRepairs },
				agents: script(changes, "review final", loopReview(open...)),
			},
			"",
		},
		"a fix that no reviewer tested": {
			loopCase{agents: script(changes, "review final", review{
				Verdict: "changes", Findings: []finding{loopFinding("major")},
			})},
			"",
		},
		"a rejection": {
			loopCase{agents: script(changes, "review final", loopRejection(open...))}, "",
		},
		// The fixer applied the tested fix, and no review followed.
		"a final reviewer that returns nothing": {
			loopCase{agents: script(
				loopReview(loopTested()), "review final", nil, "review final retry", nil,
			)},
			"",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.rounds = 1
			got, _ := tc.run(t)
			require.Equal(t, statusUnconverged, got.Status)

			if tc.want == "" {
				assert.Equal(t, loopNote, got.Action)

				return
			}

			assert.True(t, strings.HasPrefix(
				got.Action, "Relaunch the task, because its last reviewer tested a fix: run `",
			), got.Action)
			assert.Equal(t, []string{"args", ref, "--sync", tc.want}, relaunchArgs(t, got.Action))
		})
	}
}

// A launch with --final has one round. The relaunch for a tested fix gets a
// full review of its repairs and a round after it.
func TestRelaunchForTestedFixDropsFinalFlag(t *testing.T) {
	t.Parallel()

	last := loopResume()
	last.LastRound = last.Round

	got, _ := loopCase{resume: last, agents: loopAgents(
		"review r2", loopReview(loopFinding("major")), "fix r2", loopRepair(2), "review final",
		review{Verdict: "changes", Findings: []finding{loopTested()}},
	)}.run(t)

	assert.Equal(t, []string{"args", ref, "--sync"}, relaunchArgs(t, got.Action)[:3])
}

func TestActionNamesPullRequestsOfTask(t *testing.T) {
	t.Parallel()

	const theirURL = "https://github.com/example/x/pull/3"

	first := func(input *launchInput) { input.Task.PR = pullURL }
	both := func(input *launchInput) {
		input.Task.PR = pullURL
		input.Task.Repos = []launchRepo{{Name: otherName, PR: theirURL}}
	}
	obsolete := loopAgents("impl", loopImplementation("obsolete"))

	tests := map[string]struct {
		loopCase

		want string
	}{
		"rejected": {
			loopCase{
				resume: loopResume(), edit: first, agents: loopAgents("review r2", loopRejection(loopFinding("major"))),
			},
			loopNote + " Leave the pull request " + pullURL + " open for the user, and record it in notes.md.",
		},
		"approved": {
			loopCase{resume: loopResume(), edit: first, agents: loopAgents("review r2", loopReview())},
			loopLand,
		},
		"obsolete": {
			loopCase{edit: first, agents: obsolete},
			"Close the pull request " + pullURL + " with mcp__github__update_pull_request when it is open, and record" +
				" it in notes.md. Then c" + loopClose,
		},
		"obsolete in two repositories": {
			loopCase{edit: both, agents: obsolete},
			"Close the pull requests " + pullURL + " and " + theirURL + " with mcp__github__update_pull_request when" +
				" each is open, and record them in notes.md. Then c" + loopClose,
		},
		"abandoned in two repositories": {
			loopCase{edit: both, agents: loopAgents("impl", loopImplementation("abandoned"))},
			loopNote + " Leave the pull requests " + pullURL + " and " + theirURL + " open for the user, and record" +
				" them in notes.md.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, _ := tc.run(t)
			assert.Equal(t, tc.want, got.Action)
		})
	}
}

// relaunchArgs returns the arguments of the program in the command that an
// action names for a relaunch, as a shell reads them.
func relaunchArgs(t *testing.T, action string) []string {
	t.Helper()

	_, command, ok := strings.Cut(action, "run `aven-ultra close ")
	require.True(t, ok, action)

	command, _, ok = strings.Cut(command, "`, and start")
	require.True(t, ok, action)

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf '%s\0' `+command)
	cmd.Env = []string{"HOME=/home/other"}

	out, err := cmd.Output()
	require.NoError(t, err)

	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func TestActionOfErrorStartsSameLaunchAgain(t *testing.T) {
	t.Parallel()

	const quoted = "main's merge conflicts in app.py:\nsay \"hi\" $HOME 'twice'"

	silent := loopAgents("review r3", nil, "review r3 retry", nil)
	silentSync := loopAgents("sync", nil, "sync retry", nil)

	tests := map[string]struct {
		flags     []string
		agents    loopScript
		sync      string
		lastRound int
	}{
		"reviewer": {agents: silent, lastRound: 5},
		// A plain relaunch of a launch with --final gives the task each round
		// up to the cap of the run.
		"reviewer of a final launch": {flags: []string{"--final"}, agents: silent, lastRound: 3},
		"fixer of a final launch": {
			flags: []string{"--final"}, lastRound: 3, agents: loopAgents(
				"review r3", loopReview(loopFinding("major")), "fix r3", nil, "fix r3 retry", nil,
			),
		},
		"sync agent": {flags: []string{"--sync", quoted}, agents: silentSync, sync: quoted, lastRound: 4},
		"sync agent of a final launch": {
			flags: []string{
				"--final",
				"--sync",
				loopSyncReason,
			},
			agents:    silentSync,
			sync:      loopSyncReason,
			lastRound: 3,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first := f.running("--rounds", "5")
			f.commit(ref)

			// The section of a sync agent is not a round.
			f.write("## Round 1\n\n## Sync\n\n## Round 2\n", first.Task.Dir, historyFile)

			started := f.one(f.cmd(append([]string{"args", ref}, tc.flags...)...))
			got, _ := loopCase{
				edit: func(input *launchInput) { *input = started.launchInput }, agents: tc.agents,
			}.run(t)

			args := relaunchArgs(t, got.Action)
			assert.Equal(t, append([]string{"args", ref}, tc.flags...), args)

			resumed := f.one(f.cmd(args...)).Task.Resume
			require.NotNil(t, resumed)
			assert.Equal(t, resume{Round: 3, LastRound: tc.lastRound, Sync: tc.sync}, *resumed)
		})
	}
}

func TestRelaunchReturnsWhatAgentsStored(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first := f.running()
	f.commit(ref)

	_, calls := loopCase{
		edit:   func(input *launchInput) { *input = first.launchInput },
		agents: loopAgents("impl", loopImplementation("implemented"), "review r1", loopReview()),
	}.run(t)

	summary, notes := filepath.Join(f.taskDir(ref), "summary.txt"), filepath.Join(f.taskDir(ref), "notes.txt")
	assert.Contains(t, calls["impl"].Prompt, "Store the summary in "+summary+" and the notes in "+notes+".")

	// Only the files hold both texts, because the launch did not return a
	// result.
	f.write(loopSummary(byImplementer)+"\n", summary)
	f.write(loopNotes(byImplementer)+"\n", notes)

	again := f.one(f.cmd("args", ref))
	got, _ := loopCase{
		edit: func(input *launchInput) { *input = again.launchInput }, agents: loopAgents("review r1", loopReview()),
	}.run(t)
	assert.Equal(t, statusApproved, got.Status)
	assert.Equal(t, loopSummary(byImplementer), got.Summary)
	assert.Equal(t, loopNotes(byImplementer), got.Notes)
}
