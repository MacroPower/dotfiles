package review

import (
	"flag"
	"fmt"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

// table returns the commands in the order of the help.
func table() []cli.Command[*run] {
	return []cli.Command[*run]{
		{
			Name: "init", Required: []string{"run", "project"}, Setup: setupInit,
			Help: "start a run",
		},
		{
			Name: "config", Setup: setupConfig,
			Help: "change the limit, the rounds, the models, and the disk floor",
		},
		{
			Name: "status", Setup: cli.NoFlags((*run).status),
			Help: "print the run",
		},
		{
			Name: "add", Args: "REF...", Min: 1, Setup: setupAdd,
			Help: "hold the named tasks, whatever their count",
		},
		{
			Name: "file", Args: "ID...", Min: 1, Setup: setupFile,
			Help:   "file accepted issue asks as tasks, and add the tasks to the run",
			Detail: "A second call after an error finishes the tasks of the first one.",
		},
		{
			Name: "next", Setup: setupNext,
			Help: "start at most one task per free slot",
		},
		{
			Name: "pause", Setup: cli.NoFlags((*run).pause),
			Help: "keep next from starting a task until resume",
		},
		{
			Name: "resume", Setup: cli.NoFlags((*run).resume),
			Help: "end the pause of the run",
		},
		{
			Name: "relaunch", Args: "REF", Min: 1, Max: 1, Setup: cli.NoFlags((*run).relaunch),
			Help: "start a new launch of one pending or inflight task",
		},
		{
			Name: "step", Args: "REF [OUTPUT-FILE]", Min: 1, Max: 2, Setup: setupStep,
			Help: "continue the launch of a task after its agent ended",
			Detail: "The command records how the agent ended, and it prints the next agent of the launch. After the" +
				" last agent, it applies the result of the launch. An agent without a valid result gets one retry." +
				" While the agent or an agent that it started still runs, the command changes nothing." +
				" When a usage limit or an expired login stopped the agent, the launch waits for the same agent, and" +
				" next prints it again.\n\n" +
				"OUTPUT-FILE is the path that the <output-file> tag of the notification names. Leave it out when no" +
				" notification comes, such as in a new session. The command then prints the same agent again, unless" +
				" that agent wrote its result. With the flag --error and a text, the agent counts as ended.",
		},
		{
			Name: "asks", Args: "[ID...]", Setup: setupAsks,
			Help:   "print the open asks for AskUserQuestion",
			Detail: "Without an ID, the command prints every open ask.",
		},
		{
			Name: "answer", Args: "ID... TEXT", Min: 2, Setup: setupAnswer,
			Help: "apply one answer of the user to each ask that its question covered",
			Detail: "The asks must have one kind. TEXT is the label of the chosen option, or the user's own" +
				" text.",
		},
		{
			Name: "defer", Args: "[ID...]", Setup: cli.NoFlags((*run).deferAsks),
			Help:   "end open asks, and accepted issue asks whose task nobody filed",
			Detail: "Without an ID, the command ends every such ask.",
		},
		{
			Name: "set", Args: "REF " + stateNoted, Required: []string{"note"}, Min: 2, Max: 2, Setup: setupSet,
			Help: "note a task by hand",
		},
	}
}

// setupSet adds the flags of the set command.
func setupSet(fs *flag.FlagSet) func(*run, []string) error {
	note := fs.String("note", "", "the reason in `TEXT`, which the task gets as a note")

	return func(r *run, args []string) error {
		if args[1] != stateNoted {
			return fmt.Errorf("%w: set takes only the state %s", cli.ErrUsage, stateNoted)
		}

		return r.change(true, func() error { return r.set(args[0], *note) })
	}
}

// set ends the review of a task by hand.
func (r *run) set(named, note string) error {
	ref, err := r.st.held(named)
	if err != nil {
		return err
	}

	t := r.st.Tasks[ref]
	if t.settled() {
		return fmt.Errorf("%s is already %s", ref, t.State)
	}

	err = r.noteRest(ref)
	if err != nil {
		return err
	}

	err = r.noteOpen(ref)
	if err != nil {
		return err
	}

	// The run does not record this note, so it must be the last aven
	// write. When a write after it fails, a second call writes the note
	// again.
	err = r.note(ref, note)
	if err != nil {
		return err
	}

	lost := r.st.leave(ref, "the caller noted the task")
	t.State = stateNoted

	_, err = r.dropWorktree(ref)
	if err != nil {
		return err
	}

	r.printEnded(lost)
	r.printf("noted %s", ref)

	return r.printAction(func() (string, error) {
		then, err := r.batchAction()
		if len(lost) > 0 {
			then = r.endedAction(lost, "set command") + " Then: " + then
		}

		return then, err
	})
}
