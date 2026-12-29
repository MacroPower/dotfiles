package review

import (
	"flag"
	"fmt"
)

// table returns the commands in the order of the help.
func table() []command {
	return []command{
		{
			name: "init", required: []string{"run", "project"}, setup: setupInit,
			help: "start a run",
		},
		{
			name: "config", setup: setupConfig,
			help: "change the limit, the rounds, the models, and the disk floor",
		},
		{
			name: "status", setup: noFlags((*run).status),
			help: "print the run",
		},
		{
			name: "add", args: "REF...", min: 1, setup: setupAdd,
			help: "hold the named tasks, whatever their count",
		},
		{
			name: "file", args: "ID...", min: 1, setup: setupFile,
			help:   "file accepted issue asks as tasks, and add the tasks to the run",
			detail: "A second call after an error finishes the tasks of the first one.",
		},
		{
			name: "next", setup: setupNext,
			help: "start at most one task per free slot",
		},
		{
			name: "pause", setup: noFlags((*run).pause),
			help: "keep next from starting a task until resume",
		},
		{
			name: "resume", setup: noFlags((*run).resume),
			help: "end the pause of the run",
		},
		{
			name: "relaunch", args: "REF", min: 1, max: 1, setup: noFlags((*run).relaunch),
			help: "start a new launch of one pending or inflight task",
		},
		{
			name: "step", args: "REF [OUTPUT-FILE]", min: 1, max: 2, setup: setupStep,
			help: "continue the launch of a task after its agent ended",
			detail: "The command records how the agent ended, and it prints the next agent of the launch. After the" +
				" last agent, it applies the result of the launch. An agent without a valid result gets one retry." +
				" When a usage limit or an expired login stopped the agent, the launch waits for the same agent, and" +
				" next prints it again.\n\n" +
				"OUTPUT-FILE is the path that the <output-file> tag of the notification names. Leave it out when no" +
				" notification comes, such as in a new session. The command then prints the same agent again, unless" +
				" that agent wrote its result.",
		},
		{
			name: "asks", args: "[ID...]", setup: setupAsks,
			help:   "print the open asks for AskUserQuestion",
			detail: "Without an ID, the command prints every open ask.",
		},
		{
			name: "answer", args: "ID... TEXT", min: 2, setup: setupAnswer,
			help: "apply one answer of the user to each ask that its question covered",
			detail: "The asks must have one kind. TEXT is the label of the chosen option, or the user's own" +
				" text.",
		},
		{
			name: "defer", args: "[ID...]", setup: noFlags((*run).deferAsks),
			help:   "end open asks, and accepted issue asks whose task nobody filed",
			detail: "Without an ID, the command ends every such ask.",
		},
		{
			name: "set", args: "REF " + stateNoted, required: []string{"note"}, min: 2, max: 2, setup: setupSet,
			help: "note a task by hand",
		},
	}
}

// noFlags returns the setup of a command without flags.
func noFlags(act func(r *run, args []string) error) func(*flag.FlagSet) func(*run, []string) error {
	return func(*flag.FlagSet) func(*run, []string) error { return act }
}

// setupSet adds the flags of the set command.
func setupSet(fs *flag.FlagSet) func(*run, []string) error {
	note := fs.String("note", "", "the reason in `TEXT`, which the task gets as a note")

	return func(r *run, args []string) error {
		if args[1] != stateNoted {
			return fmt.Errorf("%w: set takes only the state %s", errUsage, stateNoted)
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

	err = r.noteAnswers(ref)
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
