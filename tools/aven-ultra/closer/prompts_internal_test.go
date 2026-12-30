package closer

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

// loopEveryAgent returns one call of each agent of the loop by its short label.
// edit changes the input of the launches.
func loopEveryAgent(t *testing.T, edit func(input *launchInput)) map[string]launch.Call {
	t.Helper()

	open := loopReview(loopFinding("major"))

	_, calls := loopCase{rounds: 1, edit: edit, agents: loopAgents(
		"impl", loopImplementation("implemented"), "review r1", open, "fix r1", loopRepair(1), "review final", open,
		"narrow", loopNarrowing(1),
	)}.run(t)
	_, synced := loopCase{
		resume: loopResync(), edit: edit,
		agents: loopAgents("sync", loopSync("synced"), "review r2", loopReview()),
	}.run(t)

	calls["sync"] = synced["sync"]

	return calls
}

// isReviewer reports whether the agent of a label is a reviewer. Every other
// agent changes the work and commits it.
func isReviewer(label string) bool {
	return strings.HasPrefix(label, "review")
}

// mergesBase reports whether the agent of a label merges the base branch.
func mergesBase(label string) bool {
	return label == "sync" || strings.HasPrefix(label, "fix")
}

func assertPromptHas(t *testing.T, call launch.Call, parts ...string) {
	t.Helper()

	for _, part := range parts {
		assert.Contains(t, call.Prompt, part, call.Label)
	}
}

func assertPromptLacks(t *testing.T, call launch.Call, parts ...string) {
	t.Helper()

	for _, part := range parts {
		assert.NotContains(t, call.Prompt, part, call.Label)
	}
}

// assertPromptHasIf checks whether a prompt holds a part.
func assertPromptHasIf(t *testing.T, want bool, call launch.Call, part string) {
	t.Helper()

	if want {
		assertPromptHas(t, call, part)
	} else {
		assertPromptLacks(t, call, part)
	}
}

// assertPromptOrder checks that the first occurrences of the parts have the given
// order in a prompt.
func assertPromptOrder(t *testing.T, call launch.Call, parts ...string) {
	t.Helper()

	last := -1

	for _, part := range parts {
		at := strings.Index(call.Prompt, part)
		assert.Greater(t, at, last, "%s: %s", call.Label, part)

		last = at
	}
}

// loopSchema is the part of a schema that these tests read.
type loopSchema struct {
	Items       *loopSchema           `json:"items"`
	Properties  map[string]loopSchema `json:"properties"`
	Description string                `json:"description"`
	Enum        []string              `json:"enum"`
	Required    []string              `json:"required"`
}

func loopSchemaOf(t *testing.T, call launch.Call) loopSchema {
	t.Helper()

	var schema loopSchema

	require.NoError(t, json.Unmarshal([]byte(call.Schema), &schema))

	return schema
}

func TestCallsNameRoleOfTheirAgent(t *testing.T) {
	t.Parallel()

	found := map[string]string{}
	for label, call := range loopEveryAgent(t, nil) {
		found[label] = call.Role
	}

	assert.Equal(t, map[string]string{
		"impl": "implementer", "sync": "sync", "review r1": "reviewer", "review final": "reviewer", "fix r1": "fixer",
		"narrow": "narrow",
	}, found)
	assert.ElementsMatch(t, roles, slices.Compact(slices.Sorted(maps.Values(found))))
}

func TestEveryAgentLearnsGroundRules(t *testing.T) {
	t.Parallel()

	const scratch = "/run/tasks/" + ref + "/scratch"

	for _, call := range loopEveryAgent(t, nil) {
		assertPromptHas(
			t,
			call,
			// The agents of a run share the memory of one machine.
			"Run at most two build, test, or probe commands at the same time.",
			"Never create load on the machine to reproduce a failure.",
			"do not run copies of a test at the same time with `rust-parallel`, `xargs -P`, or background jobs, and do not"+
				" run a stress tool.",
			"repeat the test in sequence, or limit the test to one CPU",
			"Trust a cached result.",
			"Do not pass `-count=1` or `--force`",
			"Never repeat a command whose inputs did not change",
			// A file that a command writes into the main checkout stops the
			// next landing.
			"Your shell does not keep a `cd` from one command to the next.",
			"Each command starts in the directory where your session started, which can be the main checkout /repo.",
			"A relative path in a command, such as the script that it runs or the file that a redirect writes, then names a"+
				" file there, and so does each relative path that a script writes to.",
			"So start every shell command with a `cd` to the directory that it works in, such as `cd /repo/wt && ` or `cd "+
				scratch+" && `.",
			"Name each script that you run and each file that a command writes with an absolute path, such as `cd "+scratch+
				" && python3 "+scratch+"/probe.py > "+scratch+"/probe.out`.",
			"Put probe files and other throwaway output in "+scratch+"/, never in the worktree or in the main checkout"+
				" /repo.",
		)
	}
}

func TestNewTasksNameTypeAndSummary(t *testing.T) {
	t.Parallel()

	fields := []string{}

	for label, call := range loopEveryAgent(t, nil) {
		schema := loopSchemaOf(t, call)

		for _, field := range []string{"defects", "followups"} {
			list, ok := schema.Properties[field]
			if !ok {
				continue
			}

			fields = append(fields, label+" "+field)

			item := list.Items
			require.NotNil(t, item, label)
			assert.ElementsMatch(t, []string{"title", "type", "description"}, item.Required, label)

			// The type becomes the label of the filed task, so these are the
			// labels that the track-issue skill gives.
			assert.Equal(
				t,
				[]string{"feat", "fix", "docs", "refactor", "perf", "test", "build", "ci", "chore"},
				item.Properties["type"].Enum, label,
			)
			assert.NotContains(t, item.Properties["title"].Description, "Conventional Commits subject", label)

			// The file command takes the description as it is, so the agent
			// writes the summary that opens it.
			assert.Contains(t, item.Properties["description"].Description, "opens with a summary", label)
		}
	}

	assert.ElementsMatch(
		t, []string{"impl defects", "sync defects", "fix r1 defects", "narrow defects", "narrow followups"}, fields,
	)
}

func TestAgentsThatChangeWorkReturnAndStoreIt(t *testing.T) {
	t.Parallel()

	const (
		store = "Store the summary in /run/tasks/" + ref + "/summary.txt and the notes in /run/tasks/" + ref +
			"/notes.txt."
		commit = "Commit the work in progress."
	)

	// An agent that stops after its commit leaves files that describe the
	// commit.
	stored := regexp.MustCompile(regexp.QuoteMeta(store) + `\n\d+\. ` + regexp.QuoteMeta(commit))

	for label, call := range loopEveryAgent(t, nil) {
		schema := loopSchemaOf(t, call)
		changes := !isReviewer(label)

		for _, part := range []string{"Stored summary and notes:", store, "Defects outside the task:"} {
			assertPromptHasIf(t, changes, call, part)
		}

		_, withdraws := schema.Properties["withdrawn_defects"]
		assert.Equal(t, label == "fix r1", withdraws, label)

		if !changes {
			assert.NotContains(t, schema.Properties, "defects", label)
			assert.NotContains(t, schema.Required, "summary", label)
			assert.NotContains(t, schema.Required, "notes", label)

			continue
		}

		assert.Subset(t, schema.Required, []string{"summary", "notes", "defects"}, label)
		assert.Equal(t, withdraws, slices.Contains(schema.Required, "withdrawn_defects"), label)
		assert.Equal(t, 1, strings.Count(call.Prompt, store), label)
		assert.Equal(t, 1, strings.Count(call.Prompt, commit), label)
		assert.Regexp(t, stored, call.Prompt, label)
	}
}

func TestAgentsLearnHowChangeLands(t *testing.T) {
	t.Parallel()

	const (
		commits  = "into one commit on main later, and that commit takes the message"
		proposes = "The orchestrator opens a pull request against main later."
		message  = "/run/tasks/" + ref + "/msg.txt"
	)

	tests := map[string]struct {
		branch string
		pr     bool
	}{
		"run that commits on its base branch": {branch: "task/" + ref},
		"run that proposes pull requests":     {branch: "task/" + ref, pr: true},
		"task whose landing named its branch": {branch: "fix/retry-a-timeout", pr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, call := range loopEveryAgent(t, func(input *launchInput) {
				input.PR, input.Task.Branch = tc.pr, tc.branch
			}) {
				assertPromptHas(t, call, "on branch "+tc.branch+", which was cut from main.")
				assertPromptHasIf(t, tc.pr, call, proposes+" The first line of the message in "+message+
					" becomes its title, and the rest of the message becomes its body.")
				assertPromptHasIf(
					t,
					!tc.pr,
					call,
					"The orchestrator squashes "+tc.branch+" "+commits+" in "+message+".",
				)
				assertPromptLacks(t, call, map[bool]string{true: commits, false: proposes}[tc.pr], "other repositories")
			}
		})
	}
}

func TestAgentsThatCommitFollowSkillsOfSession(t *testing.T) {
	t.Parallel()

	const (
		message = "/run/tasks/" + ref + "/msg.txt"
		lead    = "Commits: before you first commit or write " + message + ", search the skills that your session lists" +
			" for each skill that covers"
	)

	// The rules of every run. Each rule after the search names the effect to
	// avoid, so that it holds whatever a skill says.
	held := []string{
		"Load each skill that you find, and follow it where it applies.",
		"Where your session lists no such skill for a part of this work, use your own judgment for that part, such as to" +
			" write a commit message that says what the commit changes.",
		"When a step of this prompt gives the command of a commit, such as a merge, run that command for that commit.",
		"These rules override each skill that you load:",
		"- Run each git command in the worktree, and start it with `cd /repo/wt && `.",
		"Read the state of the worktree with `cd /repo/wt && git status` and `cd /repo/wt && git diff HEAD`.",
		"- Never let a commit run the commit hooks of the project. Create each commit with git, and pass `--no-verify` to" +
			" each git command that creates one.",
		"When a skill commits through another tool that cannot skip the hooks, use that tool only to stage changes.",
		"Never create, switch, or rename a branch. Never rewrite a commit that the branch holds. Do not change the" +
			" content or the message of such a commit, and do not combine, split, reorder, or drop one. Add new commits" +
			" instead.",
		"- Never push, and never open a pull request, even where a skill says to.",
		"- Never write a task ref in a commit message, even where a skill asks for an issue or a ticket.",
		"- Where a skill disagrees with rules.md, follow rules.md.",
	}

	// committing and proposing return the rules of one kind of run.
	committing := func(branch string) []string {
		return []string{
			lead + " committing.",
			"Follow a skill that covers committing for each commit on " + branch + ", and write " + message +
				" the way that skill writes the message of one commit that holds the whole change.",
		}
	}
	proposing := func(branch string) []string {
		return []string{
			lead + " committing or writing a pull request.",
			"Follow a skill that covers committing for each commit on " + branch + ".",
			"Write " + message + " the way a skill that covers writing a pull request writes its title and its body, and" +
				" skip each other step of that skill.",
			"The orchestrator pushes the branch and opens the pull request.",
			"The push publishes each commit of " + branch + " with its message.",
		}
	}

	tests := map[string]struct {
		kept    func(branch string) []string
		dropped func(branch string) []string
		branch  string
		pr      bool
	}{
		"run that commits on its base branch": {
			branch: "task/" + ref, kept: committing, dropped: proposing,
		},
		"task whose landing named its branch": {
			branch: "fix/retry-a-timeout", pr: true, kept: proposing, dropped: committing,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for label, call := range loopEveryAgent(t, func(input *launchInput) {
				input.PR, input.Task.Branch = tc.pr, tc.branch
			}) {
				if isReviewer(label) {
					// A reviewer is read-only on the worktree.
					assertPromptLacks(t, call, lead, "git commit", "--no-verify")

					continue
				}

				require.Equal(t, 1, strings.Count(call.Prompt, lead), label)
				assertPromptHas(t, call, held...)
				assertPromptHas(t, call, "- Commit on "+tc.branch+".")
				assertPromptHas(t, call, tc.kept(tc.branch)...)
				assertPromptLacks(t, call, tc.dropped(tc.branch)...)

				_, rule, _ := strings.Cut(call.Prompt, lead)
				rule, _, ok := strings.Cut(rule, "\n\nStored summary and notes:")
				require.True(t, ok, label)
				assert.NotContains(t, rule, "wip", label)

				// The rule names only git and does not name a skill, so it
				// holds when the skills of a session change.
				commands := map[string]bool{}
				for _, command := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(rule, -1) {
					commands[command[1]] = true
				}

				assert.Equal(t, map[string]bool{
					"--no-verify": true, "cd /repo/wt && ": true, "cd /repo/wt && git status": true,
					"cd /repo/wt && git diff HEAD": true,
				}, commands, label)
			}
		})
	}
}

func TestReviewersLearnWhatRegressionIs(t *testing.T) {
	t.Parallel()

	calls := loopEveryAgent(t, nil)

	for _, label := range []string{"review r1", "review final"} {
		items := loopSchemaOf(t, calls[label]).Properties["findings"].Items
		require.NotNil(t, items, label)

		// The reviewer reads the rule in the prompt and beside the field that
		// it sets.
		for _, part := range []string{
			"A finding is a regression only when it reports a fault in behavior that the change introduced",
			"A fault that main also has is not a regression.",
			"A missing or weak test leaves the behavior as it is, and so does a doc, comment, or convention fault.",
			"None of these faults is a regression, even in code that the change added.",
			"Text that an agent acts on is behavior, so a wrong instruction in a prompt, a skill, an agent definition, a" +
				" CLAUDE.md file, or other such text is a fault in behavior.",
		} {
			assertPromptHas(t, calls[label], part)
			assert.Contains(t, items.Properties["regression"].Description, part, label)
		}
	}
}

func TestReviewersSayWhichFixesTheyTested(t *testing.T) {
	t.Parallel()

	const rule = "only when you applied the exact fix to a copy of the code and a command then showed that the fault was" +
		" gone"

	for label, call := range loopEveryAgent(t, nil) {
		assertPromptHasIf(t, isReviewer(label), call, "Set fix_tested to true "+rule+".")

		if !isReviewer(label) {
			continue
		}

		items := loopSchemaOf(t, call).Properties["findings"].Items
		require.NotNil(t, items, label)
		assert.Equal(t, "true "+rule, items.Properties["fix_tested"].Description, label)

		// The launch of an earlier version of the program continues, although
		// its reviews lack the field.
		assert.NotContains(t, items.Required, "fix_tested", label)
	}
}

// A sync also repairs a change whose review left findings open.
func TestAgentsOfSyncDoNotLearnOfAcceptance(t *testing.T) {
	t.Parallel()

	_, calls := loopCase{
		resume: loopResync(), agents: loopAgents("sync", loopSync("synced"), "review r2", loopReview()),
	}.run(t)

	assertPromptHas(t, calls["sync"], "Then repair each other fault that the reason above names")
	assertPromptHas(
		t, calls["review r2"],
		"The branch of this change did not land: "+loopSyncReason+"\n",
		"Give the most attention to the repair of each fault that the text above names, and to the merge.",
	)

	for _, call := range calls {
		assertPromptLacks(t, call, "accepted it", "passed adversarial review")
	}
}

func TestFixersMergeBaseBranchBeforeFullCheck(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		next     string
		severity string
	}{
		"full round":    {severity: "major", next: "review r2"},
		"bounded cycle": {severity: "minor", next: "review r1 bounded"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := loopCase{agents: loopAgents(
				"impl", loopImplementation("implemented"), "review r1", loopReview(loopFinding(tc.severity)),
				"fix r1", loopRepair(1), tc.next, loopReview(),
			)}.run(t)
			call := calls["fix r1"]
			assert.Contains(t, loopSchemaOf(t, call).Required, "merge")

			// The fixer merges only commits that the branch lacks. It merges
			// after the fixes, so the merge misses fewer commits, and before
			// the check, so the check covers the merge.
			assertPromptOrder(
				t,
				call,
				"Fix each finding that is right",
				"`cd /repo/wt && git log --stat HEAD..main`",
				"When you find none, skip the merge. Otherwise, commit your fixes first",
				"git merge --no-verify",
				// An attempt can stop right after a clean merge. The branch
				// then holds every commit of main, so the retry looks for the
				// merge itself.
				"So also find each merge commit that brought main into the branch and that no `## Sync` section and no"+
					" section of an earlier round in /run/tasks/"+ref+"/history.md names.",
				"Take step 4 for your merge and for each merge that you find here. When you have neither, continue with"+
					" step 5.",
				"\n4. Adapt the code, tests, and docs of this task",
				"\n5. Make the full check pass",
				"\n7. Write the report on the merge",
				"Also cover each merge of an earlier attempt that you found",
				"\n8. Append a section to",
				"add the report on the merge",
			)

			// No other sentence lets the fixer skip the adaptation.
			assert.Equal(t, 1, strings.Count(call.Prompt, "continue with step 5"))

			// The args command counts the headings to find the next round, and
			// the severity shows how the findings changed between rounds.
			assertPromptHas(
				t, call, "Head it `## Round 1`.", "its severity in brackets", "such as `1. [minor] a.py:1`",
				"\n1. ["+tc.severity+"] a.py:1\n",
			)
		})
	}
}

func TestMergingAgentsNameTheirMerge(t *testing.T) {
	t.Parallel()

	calls := loopEveryAgent(t, nil)

	// The default message of a merge names the task branch, whose name holds
	// the ref. A pull request publishes the commit.
	for label, call := range calls {
		assertPromptHasIf(t, mergesBase(label), call, "`cd /repo/wt && git merge --no-verify -m \"Merge main\" main`")
	}

	// A fixer reports each merge that the history does not name. The full
	// review after the sync covers the merge of the sync agent, so that agent
	// names the merge there.
	assertPromptOrder(
		t, calls["sync"],
		"\n4. Make the full check pass",
		"\n6. Append a section to /run/tasks/"+ref+"/history.md, creating the file if it does not exist. Head it `##"+
			" Sync`. Give the ID of each merge commit that brought main into the branch,",
		"\n8. Commit the work in progress.",
	)
}

func TestOnlyReviewAfterMergeLearnsOfIt(t *testing.T) {
	t.Parallel()

	const report = "0123abcd merged main with a conflict in a.py"

	var (
		implemented    = loopImplementation("implemented")
		changes, minor = loopReview(loopFinding("major")), loopReview(loopFinding("minor"))
		merged         = loopRepair(1, func(r *repair) { r.Merge = report })
	)

	// want maps the label of each review that covers the merge to whether
	// that review is bounded.
	tests := map[string]struct {
		loopCase

		want map[string]bool
	}{
		"full review": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", changes, "fix r1", merged, "review r2", changes, "fix r2",
				loopRepair(2), "review r3", loopReview(),
			)},
			map[string]bool{"review r2": false},
		},
		"bounded review before the cap": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", minor, "fix r1", merged, "review r1 bounded", changes, "fix r2",
				loopRepair(2), "review r3", loopReview(),
			)},
			map[string]bool{"review r1 bounded": true},
		},
		"final review": {
			loopCase{rounds: 1, agents: loopAgents(
				"impl", implemented, "review r1", changes, "fix r1", merged, "review final", loopReview(),
			)},
			map[string]bool{"review final": true},
		},
		// The full review takes the place of the bounded one, so it covers
		// the merge.
		"bounded reviewer that returns nothing": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", minor, "fix r1", merged, "review r1 bounded", nil,
				"review r1 bounded retry", nil, "review r2", loopReview(),
			)},
			map[string]bool{"review r1 bounded": true, "review r1 bounded retry": true, "review r2": false},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)
			for label, call := range calls {
				bounded, covers := tc.want[label]

				for _, part := range []string{
					"The fixer of the last round also merged main into the branch. Its report: " + report + "\n",
					"git show --remerge-diff <commit>",
				} {
					assertPromptHasIf(t, covers, call, part)
				}

				for _, part := range []string{
					"check only these findings and what their fixes and the merge changed.",
					"or when one of these fixes or the merge introduced it.",
				} {
					assertPromptHasIf(t, bounded, call, part)
				}
			}
		})
	}
}

func TestReviewersLearnHowMuchToReview(t *testing.T) {
	t.Parallel()

	const proof = "the proof that the finding is wrong"

	var (
		changes     = loopReview(loopFinding("major"))
		implemented = loopImplementation("implemented")
		rebuts      = loopRepair(1, func(r *repair) {
			r.Responses = []response{{Finding: 1, Action: "rebutted", Detail: proof}}
		})
	)

	// The notes that the prompt of a reviewer can carry.
	notes := map[string]string{
		"history": "Earlier review rounds already happened, and /run/tasks/" + ref + "/history.md records each finding" +
			" with the fixer's answer. Read it. Verify each claimed fix in the code. Do not raise a rebutted finding" +
			" again unless the rebuttal is wrong, and then say why.",
		"rebuttals": "Rebuttals so far:\n- a.py:1: p\n  Rebuttal: " + proof + "\n",
		"afresh":    "Then review the whole diff afresh, because fixes introduce new faults.",
		"sync":      "Review the whole diff against main again.",
		"bounded": "This review is narrow. A fixer applied only the exact fixes of the findings below. Do not review the" +
			" whole diff again. In the review steps, check only these findings and what their fixes changed. Report a" +
			" finding only when it is one of these findings and it is still open, or when one of these fixes introduced" +
			" it.\n1. [",
	}

	tests := map[string]struct {
		loopCase

		want map[string][]string
	}{
		"cap at the first round": {
			loopCase{rounds: 1, agents: loopAgents(
				"impl", implemented, "review r1", changes, "fix r1", loopRepair(1), "review final", loopReview(),
			)},
			map[string][]string{"review r1": nil, "review final": {"history", "bounded"}},
		},
		"cap at a later round": {
			loopCase{rounds: 2, agents: loopAgents(
				"impl", implemented, "review r1", changes, "fix r1", rebuts, "review r2", changes, "fix r2",
				loopRepair(2), "review final", loopReview(),
			)},
			map[string][]string{
				"review r1": nil, "review r2": {"history", "rebuttals", "afresh"},
				"review final": {"history", "rebuttals", "bounded"},
			},
		},
		"cap after a sync": {
			loopCase{resume: loopResync(), agents: loopAgents(
				"sync", loopSync("synced"), "review r2", changes, "fix r2", rebuts, "review r3", changes, "fix r3",
				loopRepair(3), "review final", loopReview(),
			)},
			map[string][]string{
				"review r2": {"history", "afresh", "sync"}, "review r3": {"history", "rebuttals", "afresh", "sync"},
				"review final": {"history", "rebuttals", "bounded"},
			},
		},
		"bounded reviewer that returns nothing": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", loopReview(loopFinding("minor")), "fix r1", loopRepair(1),
				"review r1 bounded", nil, "review r1 bounded retry", nil, "review r2", loopReview(),
			)},
			map[string][]string{
				"review r1": nil, "review r1 bounded": {"history", "bounded"}, "review r2": {"history", "afresh"},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)
			for label, carried := range tc.want {
				for name, note := range notes {
					assertPromptHasIf(t, slices.Contains(carried, name), calls[label], note)
				}
			}
		})
	}
}

func TestFixersOfBoundedCyclesApplyOnlyExactFixes(t *testing.T) {
	t.Parallel()

	const exact = "Keep this pass minimal"

	var (
		major, minor = loopReview(loopFinding("major")), loopReview(loopFinding("minor"))
		implemented  = loopImplementation("implemented")
		regression   = loopFinding("minor")
		minorFix     = loopAgents("impl", implemented, "review r1", minor, "fix r1", loopRepair(1))
	)

	regression.Regression = true

	// want maps the label of each fixer to whether it applies only the exact
	// fixes.
	tests := map[string]struct {
		loopCase

		want map[string]bool
	}{
		"round before the cap and round at the cap": {
			loopCase{rounds: 2, agents: loopAgents(
				"impl", implemented, "review r1", major, "fix r1", loopRepair(1), "review r2", major, "fix r2",
				loopRepair(2), "review final", loopReview(),
			)},
			map[string]bool{"fix r1": false, "fix r2": true},
		},
		"minor regression": {
			loopCase{agents: loopAgents(
				"impl", implemented, "review r1", loopReview(regression), "fix r1", loopRepair(1), "review r2",
				loopReview(),
			)},
			map[string]bool{"fix r1": false},
		},
		"bounded review with a major finding": {
			loopCase{agents: minorFix.then(
				"review r1 bounded", major, "fix r2", loopRepair(2), "review r3", loopReview(),
			)},
			map[string]bool{"fix r1": true, "fix r2": false},
		},
		"bounded review of a change that is no improvement": {
			loopCase{agents: minorFix.then(
				"review r1 bounded", review{Verdict: "changes", Findings: minor.Findings}, "fix r2", loopRepair(2),
				"review r2 bounded", loopReview(),
			)},
			map[string]bool{"fix r1": true, "fix r2": true},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)
			for label, want := range tc.want {
				assertPromptHasIf(t, want, calls[label], exact)
			}
		})
	}
}

func TestPromptsListFindings(t *testing.T) {
	t.Parallel()

	second := loopFinding("minor")
	second.Location = "b.py:2"

	_, calls := loopCase{agents: loopAgents(
		"impl", loopImplementation("implemented"), "review r1", loopReview(loopFinding("minor"), second), "fix r1",
		loopRepair(1), "review r1 bounded", loopReview(second), "narrow", loopNarrowing(1),
	)}.run(t)

	const detail = "\n   Problem: p\n   Evidence: e\n   Fix: f\n"

	for _, label := range []string{"fix r1", "review r1 bounded"} {
		assertPromptHas(t, calls[label], "\n1. [minor] a.py:1"+detail+"2. [minor] b.py:2"+detail)
	}

	assertPromptHas(t, calls["narrow"], "Open findings:\n1. [minor] b.py:2"+detail)
}

func TestAgentsReceiveLastSummaryAndNotes(t *testing.T) {
	t.Parallel()

	changes := loopReview(loopFinding("major"))
	round := []any{"review r2", changes, "fix r2", loopRepair(2), "review r3", loopReview()}

	// want maps each label to the author whose words the prompt carries.
	tests := map[string]struct {
		loopCase

		want map[string]string
	}{
		"first launch": {
			loopCase{rounds: 2, agents: loopAgents(
				"impl", loopImplementation("implemented"), "review r1", changes, "fix r1", loopRepair(1), "review r2",
				changes, "fix r2", loopRepair(2), "review final", changes, "narrow", loopNarrowing(1),
			)},
			map[string]string{
				"review r1": byImplementer, "fix r1": byImplementer, "review r2": byFixer1, "fix r2": byFixer1,
				"review final": byFixer2, "narrow": byFixer2,
			},
		},
		"relaunch": {
			loopCase{resume: loopResume(), agents: loopAgents(round...)},
			map[string]string{"review r2": byEarlier, "fix r2": byEarlier, "review r3": byFixer2},
		},
		"sync": {
			loopCase{resume: loopResync(), agents: loopAgents("sync", loopSync("synced")).then(round...)},
			map[string]string{"sync": byEarlier, "review r2": bySync, "fix r2": bySync, "review r3": byFixer2},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)
			for label, author := range tc.want {
				assertPromptHas(t, calls[label], loopSummary(author))

				if !isReviewer(label) {
					assertPromptHas(t, calls[label], loopNotes(author))
				}

				// No prompt carries the words of an earlier or a later author.
				for _, other := range []string{byEarlier, byImplementer, bySync, byFixer1, byFixer2, byNarrow} {
					if other != author {
						assertPromptLacks(t, calls[label], loopSummary(other), loopNotes(other))
					}
				}
			}
		})
	}
}

// listedDefects returns the defects of the authors as the prompt of a fixer
// or of the narrowing agent lists them.
func listedDefects(authors ...string) string {
	text := "The defects outside the task that the change reports so far:\n"
	if len(authors) == 0 {
		return text + "none\n"
	}

	for n, author := range authors {
		text += fmt.Sprintf(
			"%d. defect by %s (fix)\n   ## Observed\n   the fault that %s found\n", n+1, author, author,
		)
	}

	return text
}

func TestAgentsReceiveDefectsSoFar(t *testing.T) {
	t.Parallel()

	changes := loopReview(loopFinding("major"))

	_, calls := loopCase{rounds: 3, agents: loopAgents(
		"impl",
		loopImplementation("implemented"),
		"review r1",
		changes,
		"fix r1",
		loopRepair(1),
		"review r2",
		changes,
		"fix r2",
		loopRepair(2, loopWithdraws(1)),
		"review r3",
		changes,
		"fix r3",
		loopRepair(3),
		"review final",
		changes,
		"narrow",
		loopNarrowing(1),
	)}.run(t)

	for label, authors := range map[string][]string{
		"fix r1": {byImplementer},
		"fix r2": {byImplementer, byFixer1},
		"fix r3": {byFixer1, byFixer2},
		"narrow": {byFixer1, byFixer2, "fixer 3"},
	} {
		assertPromptHas(t, calls[label], listedDefects(authors...)+"\n")
	}
}

func TestAgentsAfterRelaunchLearnWhatExists(t *testing.T) {
	t.Parallel()

	round := []any{
		"review r2", loopReview(loopFinding("major")), "fix r2", loopRepair(2), "review r3", loopReview(),
	}
	synced := loopAgents("sync", loopSync("synced")).then(round...)

	tests := map[string]struct {
		loopCase

		agent   string
		summary string
		notes   string

		// defects is empty for an agent that receives no defects.
		defects string
	}{
		"fixer": {
			loopCase{resume: loopResume(), agents: loopAgents(round...)},
			"fix r2",
			loopSummary(byEarlier), loopNotes(byEarlier), listedDefects(),
		},
		"fixer of a task that stored nothing": {
			loopCase{resume: loopUnstored(loopResume()), agents: loopAgents(round...)},
			"fix r2",
			"none", "none", listedDefects(),
		},
		"sync agent of a task that stored nothing": {
			loopCase{resume: loopUnstored(loopResync()), agents: synced}, "sync", "none", "none", "",
		},
		"fixer after a sync": {
			loopCase{resume: loopResync(), agents: synced},
			"fix r2",
			loopSummary(bySync), loopNotes(bySync), listedDefects(bySync),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, calls := tc.run(t)
			assertPromptHas(
				t, calls[tc.agent],
				"The summary of the change so far:\n"+tc.summary+"\n",
				"The notes of the change so far:\n"+tc.notes+"\n",
				tc.defects,
			)
		})
	}
}

func TestReviewerReceivesReportOfSyncAgent(t *testing.T) {
	t.Parallel()

	// The summary of the sync agent describes the whole change, so its
	// account of the merge takes a field of its own.
	_, calls := loopCase{
		resume: loopResync(), agents: loopAgents("sync", loopSync("synced"), "review r2", loopReview()),
	}.run(t)
	assert.Contains(t, loopSchemaOf(t, calls["sync"]).Required, "report")
	assertPromptHas(
		t, calls["sync"], "Why the branch does not land:\n"+loopSyncReason+"\n",
		"Return in report what the merge required",
	)
	assertPromptHas(t, calls["review r2"], "Its report: "+loopSync("synced").Report+"\n")
}

func TestAgentsOfTaskWithOtherRepositoryLearnEachWorktree(t *testing.T) {
	t.Parallel()

	const (
		wt      = "/repos/x/.claude/worktrees/t-" + ref
		message = "/run/tasks/" + ref + "/msg-x.txt"
	)

	// The base branches of the two repositories differ.
	calls := loopEveryAgent(t, func(input *launchInput) {
		input.PR = true
		input.Task.Repos = []launchRepo{{
			Name: otherName, Repo: "/repos/x", Base: "dev", Worktree: wt, Branch: "task/" + ref, Message: message,
		}}
	})
	for label, call := range calls {
		assertPromptHas(
			t,
			call,
			wt+", on branch task/"+ref+", which was cut from dev of /repos/x.",
			// A command in the scratch directory starts with a cd there, so
			// the rule covers only the commands that act on a worktree.
			"start every shell command that acts on one of them with a `cd` to that worktree.",
			message,
			"rules.md gives the rules of each repository",
			// No remote holds the commit of the other task branch before its
			// pull request merges, so a pin cannot name it.
			"Keep each pin in /repo to a commit of another repository of the task at its old value, and name each such pin"+
				" in the notes.",
			"merges after the pull requests of the other",
		)
		assertPromptLacks(t, call, "names a commit of the branch of the task")

		// The implementer writes the diff, and the narrowing agent does not
		// read it.
		assertPromptHasIf(t, mergesBase(label) || isReviewer(label), call, "`cd "+wt+" && git diff dev...HEAD`")

		for _, part := range []string{
			"`cd " + wt + " && git merge --no-verify -m \"Merge dev\" dev`",
			"each merge commit that brought a base branch into a branch of the task",
		} {
			assertPromptHasIf(t, mergesBase(label), call, part)
		}
	}

	assertPromptHas(t, calls["fix r1"], "`cd "+wt+" && git log --stat HEAD..dev`")
}
