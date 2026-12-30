package review

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reviewedOnce returns a fixture whose run holds APP-0001 as inflight, with
// the marker of one review. The run is the second pass.
func reviewedOnce(t *testing.T, git bool) *fixture {
	t.Helper()

	f := newFixture
	if git {
		f = newGitFixture
	}

	c := f(t)
	c.task("APP-0001", stubTask{Metadata: map[string]string{"review": "1"}})
	c.init("--pass", "2")
	c.launch()

	return c
}

func TestApprovalSetsMarkerAndNote(t *testing.T) {
	t.Parallel()

	f := reviewedOnce(t, true)
	assert.True(t, has(f.worktree("APP-0001")))

	out := f.result("APP-0001", result{
		Status: statusApproved, Summary: "The fix holds.", Findings: []finding{minorFinding()},
	})
	assert.Contains(t, out, "RESULT APP-0001 reviewed review=2\n")

	task := f.shown("APP-0001")
	assert.Equal(t, map[string]string{"review": "2"}, task.Metadata)
	assert.Equal(t, "todo", task.Status)
	assert.Equal(t, []string{
		"Review 2 passed.\n\nThe final review left these minor findings open:\n\n" +
			"1. [minor] Proposed solution: p\n   Evidence: e\n   Fix: f",
	}, task.Notes)
	assert.False(t, has(f.worktree("APP-0001")))
	assert.Contains(t, f.cmd("status"), "\nended:")
}

func TestSecondApprovalInRunKeepsCount(t *testing.T) {
	t.Parallel()

	f := reviewedOnce(t, false)
	f.result("APP-0001", approved(docsIssue("")))
	f.cmd("answer", "A1", "Create and review")
	f.cmd("add", "APP-0001", "--issue", "A1")
	f.launch()
	assert.Contains(t, f.result("APP-0001", approved()), "RESULT APP-0001 reviewed review=2\n")
	assert.Equal(t, "2", f.shown("APP-0001").Metadata["review"])
	assert.Equal(t, "Review 2 passed.", f.lastNote("APP-0001"))
}

func TestResultWithoutApprovalRemovesMarker(t *testing.T) {
	t.Parallel()

	f := reviewedOnce(t, false)
	out := f.result("APP-0001", asking(retryQuestion()))
	assert.Contains(t, out, "RESULT APP-0001 waiting for the user\nACTION ask:")
	assert.Empty(t, f.shown("APP-0001").Metadata)
	assert.NotContains(t, f.cmd("status"), "ended:")
	assert.Equal(t, []string{askQuestion}, f.kinds())

	// The count of an approval continues from the first launch.
	f.cmd("answer", "A1", "Retry")
	f.launch()
	assert.Contains(t, f.result("APP-0001", approved()), "RESULT APP-0001 reviewed review=2\n")

	// The run removes the marker that it set itself, too.
	f.cmd("add", "APP-0001")
	f.launch()

	out = f.result("APP-0001", result{Status: statusUnconverged, Findings: []finding{majorFinding()}, Notes: "why"})
	assert.Contains(t, out, "RESULT APP-0001 noted, with its open findings\nACTION The run has ended.")
	assert.Empty(t, f.shown("APP-0001").Metadata)
	assert.Equal(t, "The review did not converge, so the task has open findings. why\n\n"+
		"1. [major] Proposed solution: p\n   Evidence: e\n   Fix: f", f.lastNote("APP-0001"))
}

func TestTaskWithoutMarkerNeedsNoRemoval(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", asking(retryQuestion()))
	assert.Empty(t, f.ran("edit"))
}

func TestSecondStepAfterFailedWriteRepeatsNoWrite(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.failNext("note")
	assert.Contains(t, f.notApplied("APP-0001", approved()), "aven note APP-0001 --stdin failed in "+f.repo+":\n")
	assert.Equal(t, stateInflight, f.states()["APP-0001"])
	f.result("APP-0001", approved())
	assert.Len(t, f.ran("edit"), 1)
	assert.Len(t, f.notes("APP-0001"), 1)
	assert.Equal(t, stateReviewed, f.states()["APP-0001"])
}

func TestUnconvergedTaskAsksItsQuestions(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0002", approvedWith(staleTitle()))

	out := f.result("APP-0001", result{
		Status: statusUnconverged, Findings: []finding{majorFinding()}, Questions: []question{retryQuestion()},
	})
	assert.Contains(t, out, "RESULT APP-0001 waiting for the user\nACTION ask:")

	notes := f.notes("APP-0001")
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0], "1. [major] Proposed solution: p")
	assert.NotContains(t, notes[0], "Should the client retry?")

	// The next launch also gets the fix that no launch has applied.
	f.cmd("answer", "A1", "Retry")
	assert.Equal(t, &resume{
		Round:        2,
		Answers:      []userAnswer{{Question: "Should the client retry?", Answer: "Retry"}},
		Orchestrated: []orchestratorAnswer{},
		Fixes:        []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}},
		Asked:        []string{"Should the client retry?"},
		Reported:     []string{},
	}, f.launchOne().Task.Resume)
}

func TestOneErrorRelaunchesAndTwoErrorsNoteTask(t *testing.T) {
	t.Parallel()

	failed := result{Status: statusError, Notes: "the reviewer returned nothing"}

	f := started(t, "APP-0001", "APP-0002")
	assert.Contains(t, f.result("APP-0001", failed), "RESULT APP-0001 pending, for one relaunch\n")
	assert.Empty(t, f.notes("APP-0001"))

	// No launch applies this fix, so the task gets it as a note.
	f.result("APP-0002", approvedWith(staleTitle()))
	f.launch()
	assert.Contains(t, f.result("APP-0001", failed), "RESULT APP-0001 noted\n")
	assert.Equal(t, stateNoted, f.states()["APP-0001"])
	assert.Equal(t, []string{
		"The review stopped, because two launches in a row ended without a result. the reviewer returned nothing",
		staleNote,
	}, f.notes("APP-0001"))
}

func TestErrorAfterResultCountsFromZero(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", result{Status: statusError})
	f.launch()
	f.result("APP-0001", asking(retryQuestion()))
	f.cmd("answer", "A1", "Retry")
	f.launch()
	f.result("APP-0001", result{Status: statusError})
	assert.Equal(t, statePending, f.states()["APP-0001"])
	assert.Len(t, f.launchOne().Task.Resume.Answers, 1, "the relaunch gets the answer again")

	// A second error with a question waits for the user.
	f.result("APP-0001", result{Status: statusError, Questions: []question{retryQuestion()}})
	assert.Equal(t, stateWaiting, f.states()["APP-0001"])
	f.cmd("answer", "A2", "Retry")
	f.launch()
	f.result("APP-0001", result{Status: statusError})
	assert.Equal(t, stateNoted, f.states()["APP-0001"])
}

func TestErrorStoresWhatFinishedAgentsReturned(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")

	handed := staleTitle()
	handed.Ref = "APP-0002"

	out := f.result("APP-0001", result{
		Status: statusError, Rounds: 2, Questions: []question{retryQuestion()}, Issues: []issue{docsIssue("")},
		Fixes: []fix{handed}, Proposal: &proposal{Priority: "high", Reason: "r"},
	})
	assert.Contains(t, out, "FIX APP-0002 gets the fix from APP-0001 in its next launch\n")
	assert.Contains(t, out, "RESULT APP-0001 waiting for the user\n")
	assert.Equal(t, []string{askQuestion, askProposal, askIssue}, f.kinds())
	assert.Empty(t, f.notes("APP-0001"))

	f.cmd("answer", "A1", "Retry")

	l := f.launchOne()
	assert.Equal(t, 2, l.Rounds)
	assert.Equal(t, 2, l.Task.Resume.Round)
	assert.Len(t, l.Task.Resume.Answers, 1)
	assert.Equal(t, []string{docsIssue("").Title}, l.Task.Resume.Reported)
}

func TestProposalOfErrorOutlivesRelaunch(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", result{Status: statusError, Rounds: 2, Proposal: &proposal{Priority: "high", Reason: "r"}})
	f.launch()

	out := f.result("APP-0001", result{Status: statusApproved, Rounds: 2})
	assert.Equal(t, []string{"A1"}, ids(f.asks()))
	assert.Contains(t, f.action(out), "aven-ultra review asks")

	// A later proposal replaces it. A finished review made that proposal,
	// so a later review without a proposal settles it.
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", result{Status: statusApproved, Proposal: &proposal{Priority: "low", Reason: "r"}})
	assert.Equal(t, []string{"A2"}, ids(f.asks()))
	assert.Equal(t, "a later launch replaced the ask", f.asks(askSettled)[0].Outcome)
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", approved())
	assert.Empty(t, f.asks())
}

func TestUnfinishedReviewKeepsOpenProposal(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		first result
		last  result
		state string
	}{
		"an error": {
			first: approved(), last: result{Status: statusError}, state: statePending,
		},
		"a light launch": {
			first: approved(), last: result{Status: statusApproved, Unreviewed: true}, state: stateReviewed,
		},
		"a light launch that gives up": {
			first: approved(), last: result{Status: statusUnconverged, Unreviewed: true}, state: stateNoted,
		},
		"a full launch that gives up": {
			first: result{Status: statusUnconverged, Findings: []finding{majorFinding()}},
			last:  result{Status: statusUnconverged, Unreviewed: true}, state: stateNoted,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001", "APP-0002")
			tc.first.Proposal = &proposal{Priority: "high", Reason: "r"}
			f.result("APP-0001", tc.first)
			f.result("APP-0002", approvedWith(staleTitle()))

			l := f.launchOne()
			assert.Equal(t, tc.first.Status == statusApproved, l.light())
			f.result("APP-0001", tc.last)
			assert.Equal(t, tc.state, f.states()["APP-0001"])
			assert.Equal(t, []string{"A1"}, ids(f.asks()))
		})
	}
}

func TestUnreviewedResultReplacesProposalWithItsOwn(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", result{Status: statusApproved, Proposal: &proposal{Priority: "high"}})
	f.result("APP-0002", approvedWith(staleTitle()))
	f.launch()
	f.result("APP-0001", result{Status: statusApproved, Unreviewed: true, Proposal: &proposal{Priority: "low"}})

	asks := f.asks()
	require.Len(t, asks, 1)
	assert.Equal(t, "low", asks[0].Data.Priority)
}

func TestErrorOfUnknownTaskDoesNotEditAven(t *testing.T) {
	t.Parallel()

	f := reviewedOnce(t, false)
	f.forget("APP-0001")
	assert.Contains(t, f.notApplied("APP-0001", approved()), "aven does not know the task APP-0001")

	out := f.result("APP-0001", result{
		Status: statusError, Rounds: 2, Issues: []issue{docsIssue("")}, Proposal: &proposal{Priority: "high"},
	})
	assert.Contains(t, out, "RESULT APP-0001 pending")
	assert.Equal(t, []string{askIssue}, f.kinds())
	assert.Empty(t, f.ran("edit"))
	assert.Empty(t, f.ran("note"))
}

func TestErrorAfterChangeRemovesMarker(t *testing.T) {
	t.Parallel()

	f := reviewedOnce(t, false)
	f.result("APP-0001", result{Status: statusError, Rounds: 1})
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"], "no agent changed the task")
	f.launch()
	f.result("APP-0001", result{Status: statusError, Rounds: 2, Questions: []question{retryQuestion()}})
	assert.Empty(t, f.shown("APP-0001").Metadata)
	f.cmd("answer", "A1", "Retry")
	f.launch()
	f.result("APP-0001", result{Status: statusApproved, Rounds: 2})
	assert.Equal(t, "2", f.shown("APP-0001").Metadata["review"])
}

// changed returns a result with the given changes of the review.
func changed(res result, changes ...string) result {
	res.Changes = changes

	return res
}

func TestSeveralLaunchesLeaveOneChangelog(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.change("APP-0001", func(t *stubTask) { t.Description = "rewritten" })
	f.result("APP-0001", changed(asking(retryQuestion()), "Title: a"))
	assert.Empty(t, f.notes("APP-0001"), "the review of the task has not ended")

	f.cmd("answer", "A1", "Retry")
	assert.Equal(t, []string{"Title: a"}, f.launchOne().Task.Resume.Changes)
	f.result("APP-0001", changed(approved(), "Title: a", "Links: b"))

	const answer = "Review decision: the review asked: Should the client retry? The user answered: Retry"

	assert.Equal(t, []string{
		answer, "Review 1 passed.", "The review changed this task:\n\n- Title: a\n- Links: b",
	}, f.notes("APP-0001"))

	// A light launch after the approval replaces the changelog.
	f.result("APP-0002", approvedWith(staleTitle()))
	assert.Equal(t, []string{"Title: a", "Links: b"}, f.launchOne().Task.Resume.Changes)

	last := changed(approved(), "Title: c", "Links: b")
	last.Unreviewed = true
	f.result("APP-0001", last)
	assert.Equal(t, []string{
		answer, "Review 1 passed.", "Review 1 still stands after the fixes from the reviews of other tasks.",
		"The review changed this task:\n\n- Title: c\n- Links: b",
	}, f.notes("APP-0001"))

	// A launch that changes nothing else keeps the note.
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", changed(approved(), "Title: c", "Links: b"))
	assert.Len(t, f.ran("note-delete"), 1)

	// The changelog does not outlive a launch that undoes each change.
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", approved())
	assert.NotContains(t, strings.Join(f.notes("APP-0001"), "\n"), "The review changed this task")

	// A launch that makes the same changes again writes the note again.
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", changed(approved(), "Title: c", "Links: b"))
	assert.Equal(t, "The review changed this task:\n\n- Title: c\n- Links: b", f.lastNote("APP-0001"))
}

func TestFailedChangelogRepeats(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")

	// The note of the verdict passes, and the changelog fails.
	f.failNext("note 1")
	f.notApplied("APP-0001", changed(approved(), "Title: a"))
	assert.Equal(t, []string{"Review 1 passed."}, f.notes("APP-0001"))
	f.result("APP-0001", changed(approved(), "Title: a"))

	want := []string{"Review 1 passed.", "The review changed this task:\n\n- Title: a"}
	assert.Equal(t, want, f.notes("APP-0001"))
}

func TestEachEndOfReviewWritesChangelog(t *testing.T) {
	t.Parallel()

	question := asking(retryQuestion())
	set := []string{"set", "APP-0001", "noted", "--note", "dropped"}

	tests := map[string]struct {
		res result
		end func(f *fixture)
	}{
		"open findings": {
			res: result{Status: statusUnconverged, Findings: []finding{majorFinding()}},
		},
		"two errors": {
			res: result{Status: statusError},
			end: func(f *fixture) {
				f.launch()
				f.result("APP-0001", changed(result{Status: statusError}, "Title: a"))
			},
		},
		"defer": {res: question, end: func(f *fixture) { f.cmd("defer") }},
		"set":   {res: question, end: func(f *fixture) { f.cmd(set...) }},
		"set during a launch": {
			res: question,
			end: func(f *fixture) {
				f.cmd("answer", "A1", "Retry")
				f.launch()
				f.cmd(set...)
			},
		},
		"close": {
			res: closing(kindFixed, "e", ""), end: func(f *fixture) { f.cmd("answer", "A1", "Close") },
		},
		"close outside the run": {
			res: question,
			end: func(f *fixture) {
				f.change("APP-0001", func(t *stubTask) { t.Status = "done" })
				f.cmd("next")
			},
		},
		"move": {
			res: result{
				Status: statusNeedsUser, Questions: question.Questions, Proposal: &proposal{Project: "other"},
			},
			end: func(f *fixture) { f.cmd("answer", "A2", "Apply") },
		},
		"move outside the run": {
			res: question,
			end: func(f *fixture) {
				f.move("APP-0001")
				f.cmd("next")
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")
			f.result("APP-0001", changed(tc.res, "Title: a"))

			if tc.end != nil {
				tc.end(f)
			}

			ref := "APP-0001"
			if strings.HasPrefix(name, "move") {
				ref = "OTH-0001"
			}

			logs := slices.DeleteFunc(f.notes(ref), func(note string) bool {
				return !strings.HasPrefix(note, "The review changed this task:")
			})
			assert.Equal(t, []string{"The review changed this task:\n\n- Title: a"}, logs)
		})
	}
}

func TestResultStoresProposalAndIssues(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")

	// The task already has the status todo, so the proposal leaves it out.
	// The second issue repeats the title of the first one.
	f.result("APP-0001", result{
		Status: statusApproved, Proposal: &proposal{Status: "todo", Priority: "high", Reason: "r"},
		Issues: []issue{docsIssue(""), docsIssue("docs name a removed flag")},
	})

	asks := f.asks()
	require.Len(t, asks, 2)
	assert.Equal(t, askData{Priority: "high", Reason: "r"}, asks[0].Data)
	assert.Equal(t, "## Observed\nx\n", f.read(asks[1].Data.File))
	assert.Equal(t, "none", f.shown("APP-0001").Priority)
	assert.NotContains(t, f.cmd("status"), "ended:")

	// A later launch replaces the proposal and does not repeat the issue.
	f.cmd("add", "APP-0001")
	f.launch()
	f.result("APP-0001", result{
		Status: statusApproved, Proposal: &proposal{Priority: "low"}, Issues: []issue{docsIssue("")},
	})
	assert.Equal(t, []string{"A2", "A3"}, ids(f.asks()))
}

func TestEachIssueGetsItsOwnFile(t *testing.T) {
	t.Parallel()

	// A bracket has a meaning of its own in a glob pattern.
	for _, name := range []string{"run", "run[1]", "run["} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.run = filepath.Join(f.tmp, name)
			f.start("APP-0001")

			one, two := docsIssue("One"), docsIssue("Two")
			one.Description, two.Description = "first", "second"
			f.result("APP-0001", approved(one, two))

			asks := f.asks()
			require.Len(t, asks, 2)
			assert.Equal(t, "first\n", f.read(asks[0].Data.File))
			assert.Equal(t, "second\n", f.read(asks[1].Data.File))
		})
	}
}

func TestIssueTakesItsType(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ title, kind, wantTitle, wantKind string }{
		"the prefix of the title": {
			title: "fix(scan): a header is accepted", wantTitle: "A header is accepted", wantKind: "fix",
		},
		"a breaking prefix":   {title: "feat!: add a flag", wantTitle: "Add a flag", wantKind: "feat"},
		"a type with a scope": {title: "A", kind: "docs(claude)", wantTitle: "A", wantKind: "docs"},
		"a type and a prefix": {title: "fix: x is wrong", kind: "docs", wantTitle: "X is wrong", wantKind: "docs"},
		"no type":             {title: "A", wantTitle: "A"},
		"an unknown type":     {title: "note: x", kind: "style", wantTitle: "note: x"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			i := issue{Title: tc.title, Type: tc.kind}
			i.normalize()
			assert.Equal(t, issue{Title: tc.wantTitle, Type: tc.wantKind}, i)
		})
	}
}

// addScratch fills the scratch directory of APP-0001. It returns the small
// files and the large files of the directory. A link in the directory
// names a large file outside it, which counts as a small file.
func (f *fixture) addScratch() ([]string, []string) {
	f.t.Helper()

	const limit = 100 * 1024

	dir := filepath.Join(f.run, "tasks", "APP-0001")
	scratch := filepath.Join(dir, "scratch")
	small := []string{filepath.Join(scratch, "patches", "fix.patch"), filepath.Join(scratch, "limit.bin")}
	outside := filepath.Join(f.tmp, "outside.bin")

	for _, file := range small {
		f.write(string(make([]byte, limit)), file)
	}

	// Go makes the directories of its module cache read-only.
	large := []string{
		filepath.Join(scratch, "large.bin"), filepath.Join(scratch, "555", "large.bin"),
		filepath.Join(scratch, "000", "large.bin"),
	}
	for _, file := range append(large, outside) {
		f.write(string(make([]byte, limit+1)), file)
	}

	link := filepath.Join(scratch, "link.bin")
	require.NoError(f.t, os.Symlink(outside, link))

	for name, mode := range map[string]os.FileMode{"555": 0o555, "000": 0} {
		closed := filepath.Join(scratch, name)
		require.NoError(f.t, os.Chmod(closed, mode))
		f.t.Cleanup(func() { assert.NoError(f.t, os.Chmod(closed, 0o755)) })
	}

	return append(small, outside, link, filepath.Join(dir, "before.md")), large
}

func TestOnlyApprovalDeletesLargeScratchFiles(t *testing.T) {
	t.Parallel()

	for state, res := range map[string]result{
		stateReviewed: approved(),
		stateNoted:    {Status: statusUnconverged, Findings: []finding{majorFinding()}},
		stateWaiting:  asking(retryQuestion()),
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			f := started(t, "APP-0001")
			small, large := f.addScratch()
			f.result("APP-0001", res)
			assert.Equal(t, state, f.states()["APP-0001"])

			// The test cannot look into the directory without a mode.
			require.NoError(t, os.Chmod(filepath.Dir(large[2]), 0o755))

			for _, file := range small {
				assert.True(t, has(file), file)
			}

			for _, file := range large {
				assert.Equal(t, state != stateReviewed, has(file), file)
			}
		})
	}
}

func TestFailedDeletionOfScratchFilesDoesNotFailResult(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	find := f.write("#!/bin/sh\necho 'find: a: busy' >&2\necho b >&2\nexit 1\n", f.bin, "find")
	require.NoError(t, os.Chmod(find, 0o755))

	out := f.apply("APP-0001", approved())
	assert.False(t, out.failed)
	assert.Equal(t, "aven-ultra: warning: cannot delete the large files of the directory "+
		filepath.Join(f.run, "tasks", "APP-0001", "scratch")+": find: a: busy\n", out.stderr)
	assert.Equal(t, stateReviewed, f.states()["APP-0001"])
}

func TestFailedWorktreeRemovalDoesNotFailResult(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}

	f := newGitFixture(t)
	f.start("APP-0001")

	// A read-only directory in the worktree holds a file, so neither git
	// nor the command can remove the worktree.
	stuck := filepath.Join(f.worktree("APP-0001"), "stuck")
	f.write("x\n", stuck, "f")
	require.NoError(t, os.Chmod(stuck, 0o555))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(stuck, 0o755)) })

	out := f.apply("APP-0001", approved())
	assert.False(t, out.failed, out.stderr)
	assert.Contains(t, out.stderr, "cannot remove the worktree "+f.worktree("APP-0001")+": ")
	assert.Equal(t, stateReviewed, f.states()["APP-0001"])
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"])

	f.cmd("add", "APP-0001")
	assert.Contains(t, f.refused("next"), "cannot remove the earlier worktree")
}

func TestFixReachesItsTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.task("APP-0009", stubTask{Status: "done"})
	f.result("APP-0001", approved())

	other, unknown, named := staleTitle(), staleTitle(), staleTitle()
	other.Ref, unknown.Ref, named.Ref = "APP-0009", "APP-0099", "app-0001"

	out := f.apply("APP-0002", approvedWith(named, other, unknown))
	assert.Contains(t, out.stdout, "FIX APP-0001 gets the fix from APP-0002 in its next launch\n"+
		"FIX APP-0009 got the fix from APP-0002 as a note\n")
	assert.Contains(
		t,
		out.stderr,
		"the review of APP-0002 names APP-0099, which aven does not know: The title is stale.",
	)
	assert.Equal(t, []string{staleNote}, f.notes("APP-0009"))
	assert.NotContains(t, f.states(), "APP-0009")
	assert.Empty(t, f.asks())

	// The launch passes the fix apart from the answers of the user, so its
	// agents do not credit the user with it.
	resumed := f.launchOne().Task.Resume
	assert.Empty(t, resumed.Answers)
	assert.Equal(t, []routedFix{{From: "APP-0002", Problem: "The title is stale.", Fix: "Retitle it."}}, resumed.Fixes)
}

func TestFixToTaskThatMovedBecomesNote(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0001", result{Status: statusApproved, Proposal: &proposal{Project: "other"}})
	f.cmd("answer", "A1", "Apply")
	assert.Contains(t, f.result("APP-0002", approvedWith(staleTitle())), "got the fix from APP-0002 as a note\n")
	assert.Equal(t, stateReviewed, f.states()["APP-0001"])
	assert.Equal(t, staleNote, f.lastNote("OTH-0001"))
	assert.Contains(t, f.read(f.run, "fixes.md"), "No fix is queued")
	assert.Empty(t, f.launch())
}

func TestAnswerDuringLaunchGetsLaunchOfItsOwn(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", approved(splitIssue("")))
	f.cmd("add", "APP-0001")
	f.launch()
	f.cmd("answer", "A1", "Create and review")
	f.task("APP-0002")
	f.cmd("add", "APP-0002", "--issue", "A1")
	assert.Contains(t, f.result("APP-0001", approved()), "RESULT APP-0001 pending, for the new answers\n")
	assert.Empty(t, f.shown("APP-0001").Metadata)
}
