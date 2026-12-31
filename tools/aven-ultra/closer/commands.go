package closer

import (
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

// refArg names the positional argument of most commands.
const refArg = "REF"

// table returns the commands in the order of the help.
func table() []cli.Command[*run] {
	return []cli.Command[*run]{
		{
			Name: "init", Required: []string{"run"}, Setup: setupInit,
			Help: "start a run, which takes the unfinished tasks of the earlier run",
		},
		{
			Name:  "config",
			Setup: setupConfig,
			Help:  "change the config of the run, and print it",
			Detail: "Each flag that the command line omits keeps its value. A change applies to the commands that start after" +
				" it.",
		},
		{
			Name:  "triage",
			Args:  "FILE",
			Min:   1,
			Max:   1,
			Setup: cli.NoFlags(onRun((*run).triage)),
			Help:  "add or update tasks from a JSON list",
			Detail: "FILE holds the list. Each row holds the ref, the title, the priority, and the files of a task, with paths" +
				" relative to the repository. The after list names the tasks that must land first, and the command adds each" +
				" open dependency that aven records. A task with last set to true runs alone after the other tasks. The repos" +
				" field maps the name of each other repository to the files that the task edits there. The command refuses the" +
				" whole list when the queue filters keep one of its tasks, or an open aven blocker of a task, from the run. It" +
				" also refuses the list when one of its tasks and other pending tasks wait for each other.",
		},
		{
			// Each argument belongs to aven list, and the flag package refuses
			// a flag that it does not know.
			Name:  "untriaged",
			Args:  "[FILTER...]",
			Raw:   true,
			Setup: cli.NoFlags(onRun((*run).untriaged)),
			Help:  "print the open aven tasks that the run does not hold",
			Detail: "The queue filters of the run let each of them in. The run config holds the queue filters, which the filter" +
				" flags of init and config set, such as --status todo --status inbox, --min-priority medium, --skip-label" +
				" self-improve, or --epic APP-7KQ9.\n\n" +
				"Each FILTER is an argument of aven list, such as --project app or --has-metadata review. The command refuses a" +
				" --status, --priority, --label, or --epic FILTER, because the queue filters cover each of those dimensions." +
				" Without --project, aven list keeps to the project that aven infers from the main checkout, and it covers" +
				" every project when aven infers none. With --limit N, the command prints at most N rows, and the tasks that" +
				" the run holds or that the filters leave out do not count toward N.",
		},
		{
			Name: "next", Setup: setupNext,
			Help: "start one task per free slot, and print the agent of each task",
		},
		{
			Name:  "args",
			Args:  refArg,
			Min:   1,
			Max:   1,
			Setup: setupArgs,
			Help:  "relaunch a task, and print its first agent",
			Detail: "The command starts a new launch of a task in any state. The task resumes at its next review round on the" +
				" work in its worktree. A task without a commit starts again at the implementer. The step command continues the" +
				" launch that a task has.",
		},
		{
			Name:  "step",
			Args:  "REF [OUTPUT-FILE]",
			Min:   1,
			Max:   2,
			Setup: setupStep,
			Help:  "continue the launch of a task after its agent ended",
			Detail: "The command records how the agent of an inflight task ended, and it prints the next agent of the launch, or" +
				" the result of a launch that ended. An agent without a valid result gets one retry. While the agent or an" +
				" agent that it started still runs, the command changes nothing. When a usage limit or an" +
				" expired login stopped the agent, the command records the cause, and the launch waits for the same agent. No" +
				" agent starts until next gets --usage-reset after a usage limit, or --signed-in after an expired login. The" +
				" command does not recognize every error text of an expired login.\n\n" +
				"OUTPUT-FILE is the path that the <output-file> tag of the notification names. Leave it out when no notification" +
				" comes, such as in a new session. The command then prints the same agent again unless that agent wrote its" +
				" result. With the flag --error and a text, the agent counts as ended.",
		},
		{
			Name:  "file",
			Args:  "REF RESULT-FILE ENTRY...",
			Min:   3,
			Setup: setupFile,
			Help:  "file defects and follow-ups of a result as aven tasks",
			Detail: "REF is the task that reported the entries, and RESULT-FILE is the path that step printed in the file field" +
				" of the result. ENTRY is D1 for the first entry of defects, or F1 for the first entry of followups. The command" +
				" creates each task in the project of REF with the type of the entry as a label, adds it to an epic, links it to" +
				" REF, and writes a line to notes.md. Each task starts as backlog, which the default filters of a run leave" +
				" out. The command does not look for duplicates. A second call after an error finishes the task that the first" +
				" call created, and it files no entry twice.",
		},
		{
			Name:  "set",
			Args:  "REF STATE",
			Min:   2,
			Max:   2,
			Setup: setupSet,
			Help:  "set the state of a task, and its aven task with it",
			Detail: "STATE is one of " + strings.Join(
				states,
				", ",
			) + ". The state noted sets the aven task to todo and keeps" +
				" the branch. The state closed sets the aven task to done and deletes the branch with a clean worktree. The state" +
				" landed sets the aven task to done and deletes the branch when the base branch holds its change. Each of the" +
				" three removes the clean worktree of the task.",
		},
		{
			Name:  "leftover",
			Args:  refArg,
			Min:   1,
			Max:   1,
			Setup: setupLeftover,
			Help:  "move the work that an earlier run left for a task out of the way",
			Detail: "The run then starts the task on a new branch. The command commits the uncommitted changes of the worktree" +
				" and removes the worktree. It deletes each branch that holds no commit that the base branch lacks. It renames" +
				" every other branch to " + keptPrefix + "REF-DATE, and it names that branch in a note on the aven task.",
		},
		{
			Name:  "land",
			Args:  refArg,
			Min:   1,
			Max:   1,
			Setup: setupLand,
			Help:  "land a task on the target of the run, one landing at a time",
			Detail: "The command takes an inflight or an approved task. Landings wait for one lock, so start the command in the" +
				" background. A WAIT line says that the landing waits for memory. The output ends with" +
				" the TIMES, SLOW, REPO, ACTION, and RESULT lines.",
		},
		{
			Name:  "opened",
			Args:  "REF URL",
			Min:   2,
			Max:   2,
			Setup: setupOpened,
			Help:  "record the push and the pull request of a proposed task",
			Detail: "URL is the address of the pull request. The status command then prints that the task waits for the merge of" +
				" the pull request. Run the command after each push, also when the push updates a pull request that the task" +
				" records.",
		},
		{
			Name:  "merged",
			Args:  refArg,
			Min:   1,
			Max:   1,
			Setup: setupMerged,
			Help:  "record that the pull request of a task merged",
			Detail: "The command deletes the branch of the pull request. When every pull request of the task merged, it sets the" +
				" aven task to done and sets the task to landed.",
		},
		{
			Name: "status", Setup: cli.NoFlags(onRun((*run).status)),
			Help: "print the config, the tasks, and the next action of the run",
		},
		{
			Name: "watch", Setup: setupWatch,
			Help: "exit when free disk space runs low or the run ends",
		},
	}
}
