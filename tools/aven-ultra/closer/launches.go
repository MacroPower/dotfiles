package closer

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// startAgent and endTurn are the action for the agents that a command
	// printed.
	startAgent = "Start the agent, and pass each field of the object to the Agent tool as it stands. " + endTurn
	endTurn    = "Then end the turn."

	// resumeSteps is the reference file on a stop of the launches.
	resumeSteps = "resume.md"
)

// roundHeading matches the heading of each review round in history.md.
var roundHeading = regexp.MustCompile(`(?m)^## Round \d+`)

// taskLaunch is the launch of a task.
type taskLaunch = launch.Launch[launchInput, result]

// launchInput returns the input of a launch of a task.
//
// The input does not hold the models of the run. [run.launchAgent] reads
// them for each agent, so a config change applies to the next agent of a
// launch that runs.
func (r *run) launchInput(ref string, resumed *resume) (launchInput, error) {
	cfg, t := &r.st.Config, r.st.Tasks[ref]

	places, err := r.places(t, ref)
	if err != nil {
		return launchInput{}, err
	}

	own := places[0]
	input := launchInput{
		Run: r.dir, Repo: r.repo, Base: cfg.Base, PR: cfg.proposes(), Rounds: cfg.Rounds,
		Task: launchTask{
			Ref: ref, Title: t.Title, Worktree: own.worktree, Branch: own.branch, Dir: r.taskDir(ref), PR: t.PR,
			Resume: resumed, Repairs: t.Repairs,
		},
	}

	for _, p := range places[1:] {
		input.Task.Repos = append(input.Task.Repos, launchRepo{
			Name: p.name, Repo: p.main, Base: p.base, Worktree: p.worktree, Branch: p.branch, Message: p.message,
			PR: p.record.PR,
		})
	}

	return input, nil
}

// heldLaunch returns the launch of an inflight task, which must be able to
// continue.
func (r *run) heldLaunch(ref string) (*taskLaunch, error) {
	held, err := launch.Open(r.taskDir(ref), closeTask)
	if err == nil && held.Input().Run != r.dir {
		err = fmt.Errorf("it belongs to the run at %s", held.Input().Run)
	}

	if err != nil {
		return nil, fmt.Errorf(
			"the launch of %s cannot continue: %w. Relaunch the task with %s args %s. The command changed nothing",
			ref, err, program, ref,
		)
	}

	return held, nil
}

// launchAgent returns the input of the Agent tool for the agent that a
// launch waits for.
func (r *run) launchAgent(held *taskLaunch) (launch.AgentInput, error) {
	agent, err := held.Agent(launch.RoleModels(r.st.Config.Models, roles))
	if err != nil {
		return agent, fmt.Errorf("writing the assignment of the agent: %w", err)
	}

	return agent, nil
}

// beginLaunch begins a launch of a task and returns its first agent. A
// launch without a resume starts at the implementer. It then starts without
// a stored summary and without stored notes, because the text of an earlier
// attempt describes work that the new implementer replaces.
func (r *run) beginLaunch(ref string, resumed *resume) (launch.AgentInput, error) {
	if resumed == nil {
		for _, name := range []string{summaryFile, notesFile} {
			err := os.Remove(filepath.Join(r.taskDir(ref), name))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return launch.AgentInput{}, fmt.Errorf("removing the text of the earlier attempt: %w", err)
			}
		}
	}

	input, err := r.launchInput(ref, resumed)
	if err != nil {
		return launch.AgentInput{}, err
	}

	err = launch.Begin(r.taskDir(ref), input)
	if err != nil {
		return launch.AgentInput{}, fmt.Errorf("beginning the launch of %s: %w", ref, err)
	}

	held, err := r.heldLaunch(ref)
	if err != nil {
		return launch.AgentInput{}, err
	}

	return r.launchAgent(held)
}

// stored returns the text of a file that the agents of a task stored. It is
// empty when no agent wrote the file.
func (r *run) stored(ref, name string) string {
	data, err := os.ReadFile(filepath.Join(r.taskDir(ref), name))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
}

// start gives a task its worktrees, its task file, and the active status.
//
// The caller first refuses a task that has the work of an earlier run. So a
// branch or a worktree that exists here is the work of this run, and the
// task resumes it.
func (r *run) start(ref string) error {
	t := r.st.Tasks[ref]

	// The directory of the task records that this run started the task, and
	// owns reads that record. So the directory comes before the branch and
	// the worktree.
	err := os.MkdirAll(filepath.Join(r.taskDir(ref), scratchDir), 0o755)
	if err != nil {
		return fmt.Errorf("creating the directory of the task: %w", err)
	}

	places, err := r.places(t, ref)
	if err != nil {
		return err
	}

	for _, p := range places {
		err = p.addWorktree()
		if err != nil {
			return err
		}
	}

	text, err := r.aven("context", ref)
	if err != nil {
		return err
	}

	err = runs.WriteFile(filepath.Join(r.taskDir(ref), taskFile), text+"\n")
	if err != nil {
		return fmt.Errorf("writing the task file: %w", err)
	}

	err = r.setStatus(ref, statusActive)
	if err != nil {
		return err
	}

	t.State = stateInflight
	t.StartedAt = now()

	// The commit that an earlier landing recorded belongs to an earlier
	// attempt. A landing of this attempt that reads it reports the task as
	// landed, although the base branch lacks the new commits.
	t.Commit = ""

	// The mark of a stopped agent belongs to the launch that waits for it.
	t.Stopped = false

	return nil
}

// addWorktree creates the worktree of the task when it does not exist. The
// branch exists for the relaunch of a task that a landing proposed, because
// that landing removed the worktree and kept the branch.
func (p *place) addWorktree() error {
	if exists(p.worktree) {
		return nil
	}

	has, err := branchExists(p.clone, p.branch)
	if err != nil {
		return err
	}

	args := []string{worktreeArg, addArg, "-q", p.worktree, p.branch}
	if !has {
		args = []string{worktreeArg, addArg, "-q", p.worktree, "-b", p.branch, p.base}
	}

	_, err = git(p.clone, args...)

	return err
}

// stopAction returns the action while a usage limit or an expired login
// stops the launches of the run, or an empty text.
func (r *run) stopAction() string {
	return r.st.Action(program, r.skill.Reference(resumeSteps))
}

// stoppedTasks returns the inflight tasks whose agent waits for the end of
// a stop.
func (st *state) stoppedTasks() []string {
	return slices.DeleteFunc(st.refs(stateInflight), func(ref string) bool { return !st.Tasks[ref].Stopped })
}

// fillSlots starts one task per free slot, and it prints the list of the
// agents to start. The list also holds the agent of each launch that a stop
// held, because the stop has ended when the run does not record it.
//
// A landing with --next commits on the base branch before it calls this
// function. So the function syncs each work clone again, and each task
// starts from the base branch with that commit.
//
// While the run records a stop, the function starts no task. It then prints
// the action for the stop to stderr, because the caller of a landing
// otherwise reads the empty list as a run without a task that can start.
// The function returns the count of the agents.
func (r *run) fillSlots() (int, error) {
	r.synced = map[cloneKey]bool{}

	agents := []launch.AgentInput{}
	stop := ""

	err := r.change(func() error {
		// A pending task that waits for another task starts in a later call.
		// The command reports its leftover work in the first call, together
		// with that of every other pending task. A landing that runs next has
		// landed its task, so the retry is next for both callers.
		err := r.refuseLeftovers(r.st.refs(statePending), "next")
		if err != nil {
			return err
		}

		stop = r.stopAction()
		if stop != "" {
			return nil
		}

		agents, err = r.startAgents()

		return err
	})
	if err != nil {
		return 0, err
	}

	err = r.printJSON(agents)
	if err == nil && stop != "" {
		err = r.warnAction(stop)
	}

	return len(agents), err
}

// startAgents returns the agent of each launch that a stop held and the
// first agent of each task that can start.
func (r *run) startAgents() ([]launch.AgentInput, error) {
	agents := []launch.AgentInput{}

	for _, ref := range r.st.stoppedTasks() {
		held, err := r.heldLaunch(ref)
		if err != nil {
			return nil, err
		}

		agent, err := r.launchAgent(held)
		if err != nil {
			return nil, err
		}

		agents = append(agents, agent)
		r.st.Tasks[ref].Stopped = false
	}

	for _, ref := range r.st.pick() {
		err := r.start(ref)
		if err != nil {
			return nil, err
		}

		agent, err := r.beginLaunch(ref, nil)
		if err != nil {
			return nil, err
		}

		agents = append(agents, agent)
	}

	return agents, nil
}

// setupNext adds the flags of the next command.
func setupNext(flags *flag.FlagSet) func(*run, []string) error {
	usageReset := flags.Bool(
		"usage-reset",
		false,
		"start tasks again after a usage limit stopped a launch. Pass it only"+
			" after an agent on the model of the limit replied",
	)
	signedIn := flags.Bool(
		"signed-in",
		false,
		"start tasks again after an expired login stopped a launch. Pass it only"+
			" after the user signed in with /login",
	)

	return onRun(func(r *run, _ []string) error { return r.next(*usageReset, *signedIn) })
}

// next starts one task per free slot. Its stdout holds only the JSON list,
// so it prints the action to stderr.
func (r *run) next(usageReset, signedIn bool) error {
	if usageReset || signedIn {
		// Each record ends before a task starts. So a run of the command that
		// refuses leftover work does not need the flags again.
		err := r.change(func() error {
			if usageReset {
				r.st.UsageLimit = nil
			}

			if signedIn {
				r.st.ExpiredLogin = nil
			}

			return nil
		})
		if err != nil {
			return err
		}
	}

	started, err := r.fillSlots()
	if err != nil || r.stopAction() != "" {
		// fillSlots printed the action of a stop.
		return err
	}

	if started > 0 {
		return r.warnAction(
			"Start one agent per object, and pass each field of the object to the Agent tool as it stands. " +
				endTurn,
		)
	}

	then, err := r.runAction()
	if err != nil {
		return err
	}

	return r.warnAction(fmt.Sprintf(
		"No task started. Triage each task that %s untriaged --project <key> lists, as %s says, and run next again when the"+
			" triage adds one. When it lists none: %s",
		program,
		r.skill.Reference("setup.md"),
		then,
	))
}

// argsOptions holds the flags of the args command.
type argsOptions struct {
	// sync is the reason of the --sync flag.
	sync  string
	round int
	final bool
}

// setupArgs adds the flags of the args command.
func setupArgs(flags *flag.FlagSet) func(*run, []string) error {
	var options argsOptions

	flags.IntVar(
		&options.round,
		"round",
		0,
		"resume at review round `N`. The default is the round after the last one that"+
			" history.md records",
	)
	flags.BoolVar(&options.final, "final", false, "give the task one more review round and its final cycle")
	flags.StringVar(
		&options.sync,
		"sync",
		"",
		"first start an agent that merges the base branch and repairs what"+
			" `REASON` names, such as the failing output of a landing. Its agents read the text, so do not name a cap on"+
			" the reviews or the relaunches there",
	)

	return onRun(func(r *run, args []string) error { return r.args(args[0], &options) })
}

// args begins a new launch of a task and prints its first agent. The task
// resumes at its next review round, or at the implementer when no branch of
// the task holds a commit of its own.
//
// The command counts each relaunch after an unconverged result, so that the
// actions of the later results can stop at [maxRepairs].
//
// A relaunch stops a landing of the task that has not begun its commit. The
// command refuses a task whose landing commits or proposes it, as
// [landing.claimed] says.
func (r *run) args(ref string, options *argsOptions) error {
	var (
		agent launch.AgentInput
		was   string
	)

	err := r.change(func() error {
		t, err := r.st.held(ref)
		if err != nil {
			return err
		}

		unlock, err := r.refuseCommitting(ref, "args "+ref)
		if err != nil {
			return err
		}

		defer unlock()

		if stop := r.stopAction(); stop != "" {
			return fmt.Errorf(
				"%s cannot start yet, so the command changed nothing. %s Then run args %s again", ref, stop, ref,
			)
		}

		err = r.refuseLeftovers([]string{ref}, "args "+ref+" again")
		if err != nil {
			return err
		}

		was = t.State
		resumed := r.resumed(ref, options)

		err = r.start(ref)
		if err != nil {
			return err
		}

		if r.unconverged(ref) {
			t.Repairs++
		}

		if options.sync == "" {
			own, err := r.commits(t, ref)
			if err != nil {
				return err
			}

			if own == 0 {
				resumed = nil
			}
		}

		agent, err = r.beginLaunch(ref, resumed)

		return err
	})
	if err != nil {
		return err
	}

	err = r.printJSON(agent)
	r.out.Errorf("%s: %s to %s", ref, was, stateInflight)

	return err
}

// unconverged reports whether the last launch of a task ended unconverged.
// A launch that this version of the program cannot replay does not count,
// because args is the repair of such a launch.
func (r *run) unconverged(ref string) bool {
	last, err := launch.Open(r.taskDir(ref), closeTask)

	return err == nil && last.Value().Status == statusUnconverged
}

// resumed returns what a relaunch learns from the earlier launches.
func (r *run) resumed(ref string, options *argsOptions) *resume {
	round := options.round
	if round == 0 {
		history := r.stored(ref, historyFile)
		round = len(roundHeading.FindAllString(history, -1)) + 1
	}

	last := max(r.st.Config.Rounds, round)

	switch {
	case options.final:
		last = round
	case options.sync != "":
		last = round + 1
	}

	return &resume{
		Round: round, LastRound: last, Sync: options.sync,
		Summary: r.stored(ref, summaryFile), Notes: r.stored(ref, notesFile),
	}
}

// commits returns how many commits the branches of a task hold that their
// base branches lack.
func (r *run) commits(t *task, ref string) (int, error) {
	places, err := r.places(t, ref)
	if err != nil {
		return 0, err
	}

	return sumCommits(places, nil)
}

// sumCommits returns how many commits the branches of the places hold that
// their base branches lack. It leaves out the place except.
func sumCommits(places []*place, except *place) (int, error) {
	sum := 0

	for _, p := range places {
		if p == except {
			continue
		}

		n, err := p.commits()
		if err != nil {
			return 0, err
		}

		sum += n
	}

	return sum, nil
}

// setupStep adds the flags of the step command.
func setupStep(flags *flag.FlagSet) func(*run, []string) error {
	message := cli.Optional(
		flags,
		"error",
		"the error `TEXT` that the notification names, for an output file that holds no"+
			" transcript",
	)

	return onRun(func(r *run, args []string) error {
		output := ""
		if len(args) > 1 {
			output = args[1]
		}

		return r.step(args[0], output, *message)
	})
}

// step records how the last agent of a launch ended, and it prints what
// follows.
//
// Without an output file, no notification of the agent exists, such as
// after an interrupted session. The command then records the result only
// when the agent wrote one, and otherwise it prints the same agent again.
func (r *run) step(ref, output string, message *string) error {
	var (
		held  *taskLaunch
		took  launch.Outcome
		agent launch.AgentInput
		stop  string
	)

	err := r.change(func() error {
		t, err := r.st.held(ref)
		if err != nil {
			return err
		}

		if t.State != stateInflight {
			return fmt.Errorf(
				"%s is %s, and step takes only an inflight task. No agent of the task counts any more, so do not act on its"+
					" notification. The command changed nothing",
				ref,
				t.State,
			)
		}

		held, err = r.heldLaunch(ref)
		if err != nil {
			return err
		}

		if output == "" {
			_, err = held.Finish()
		} else {
			took, err = held.Take(output, message)
		}

		if err != nil {
			return fmt.Errorf("continuing the launch of %s: %w", ref, err)
		}

		if took.Stop != nil {
			r.st.Record(took.Stop)
		}

		stop = r.stopAction()

		if _, waits := held.Call(); !waits || took.Ignored != "" {
			return nil
		}

		t.Stopped = stop != ""
		if !t.Stopped {
			agent, err = r.launchAgent(held)
		}

		return err
	})
	if err != nil {
		return err
	}

	call, waits := held.Call()

	switch {
	case !waits:
		value := held.Value()
		action := value.Action
		value.Action, value.File = "", held.ResultFile()

		err = r.printJSON(value)
		if err != nil {
			return err
		}

		return r.printAction(action)

	case took.Ignored != "":
		r.printf("%s: %s, so the command changed nothing", ref, took.Ignored)

		then := "End the turn, because the agent of the task wakes you when it ends."
		if next := took.Next(program + " step " + ref + " " + proc.Quote(output)); next != "" {
			then = "End the turn. " + next
		}

		return r.printAction(then)

	case stop != "":
		r.printf("%s remains inflight, and it waits for the agent %s", ref, call.Label)

		return r.printAction(stop)

	default:
		err = r.printJSON(agent)
		if err != nil {
			return err
		}

		return r.printAction(startAgent)
	}
}
