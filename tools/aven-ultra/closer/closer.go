package closer

import (
	"fmt"
	"io"
	"path/filepath"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/skill"
)

const (
	// program is the start of each command, as the caller types it.
	program = "aven-ultra close"

	// skillName is the name of the skill that runs the commands. It also
	// names the directory of its records.
	skillName = "aven-ultraclose"

	summary = "Close the open aven tasks of a repository with agents, and land each finished task.\n" +
		"Run each command from inside the repository."
)

// run is one command on the run of a repository.
type run struct {
	out *cli.Output

	// st is the state of the run. [run.current] and [run.edit] load it.
	st *state

	// synced holds each work clone that the command has synced.
	synced map[cloneKey]bool

	// repo is the path of the main checkout.
	repo string

	// dir is the run directory.
	dir string

	records runs.Records
	skill   skill.Skill
}

// Run runs the command that the first argument names.
func Run(args []string, stdout, stderr io.Writer) error {
	return newProgram().Run(args, stdout, stderr) //nolint:wrapcheck // the error is a message for the caller
}

// newProgram returns the commands.
func newProgram() *cli.Program[*run] {
	return &cli.Program[*run]{Name: program, Summary: summary, Commands: table(), Open: open}
}

// open returns a command on the repository of the working directory. The
// command has no run directory yet.
func open(out *cli.Output) (*run, error) {
	repo, err := runs.MainCheckout("")
	if err != nil {
		return nil, err //nolint:wrapcheck // the error is a message for the caller
	}

	records, err := runs.Open(skillName)
	if err != nil {
		return nil, fmt.Errorf("finding the runs of this host: %w", err)
	}

	installed, err := skill.Find(skillName)
	if err != nil {
		return nil, fmt.Errorf("finding the skill: %w", err)
	}

	return &run{out: out, repo: repo, records: records, skill: installed, synced: map[cloneKey]bool{}}, nil
}

// printf prints one line of output.
func (r *run) printf(format string, args ...any) {
	r.out.Printf(format, args...)
}

// flush writes the output that the command collected.
func (r *run) flush() error {
	return r.out.Flush() //nolint:wrapcheck // the error names the output
}

// namedRun is the run that this host records for a repository.
type namedRun struct {
	// st is nil when the host does not record a run, or when the command
	// cannot read the state file of the recorded directory. cause then says
	// why.
	st *state

	// dir is empty when the command cannot read a record.
	dir   string
	cause string

	// elsewhere is set when the run belongs to another host. Another host
	// recorded such a run, and its directory does not exist on this host.
	elsewhere bool
}

// named returns the run that this host records for the repository.
func (r *run) named() (namedRun, error) {
	record, err := r.records.Read(r.repo)
	if err != nil {
		return namedRun{cause: err.Error()}, nil //nolint:nilerr // the cause holds the error
	}

	found := namedRun{dir: record.Run}
	names := fmt.Sprintf("%s names the run at %s", r.records.File(r.repo), record.Run)

	found.st, err = loadState(record.Run)
	if err == nil {
		return found, nil
	}

	if exists(filepath.Join(record.Run, stateFile)) {
		found.cause = fmt.Sprintf("%s, and the command cannot read it (%v)", names, err)

		return found, nil
	}

	local, err := record.Local()
	if err != nil {
		return found, fmt.Errorf("reading the record of the run: %w", err)
	}

	if !local && !exists(record.Run) {
		found.elsewhere = true
		found.cause = fmt.Sprintf(
			"the host %s recorded the run at %s in %s, and that directory does not exist on this host",
			record.Host, record.Run, r.records.File(r.repo),
		)

		return found, nil
	}

	found.cause = names + ", which holds no " + stateFile

	return found, nil
}

// current finds the run that this host records, and it loads the state of
// that run.
func (r *run) current() error {
	found, err := r.named()

	switch {
	case err != nil:
		return err
	case found.elsewhere:
		return fmt.Errorf(
			"%s, so the run belongs to another host. This host has no run of this repository. Start a run with init",
			found.cause,
		)

	case found.st == nil:
		return fmt.Errorf("no run found for this repository, because %s. Start a run with init", found.cause)
	}

	r.dir, r.st = found.dir, found.st

	return nil
}

// onRun returns a command that finds the run of the repository first.
func onRun(act func(r *run, args []string) error) func(r *run, args []string) error {
	return func(r *run, args []string) error {
		err := r.current()
		if err != nil {
			return err
		}

		return act(r, args)
	}
}

// foreign reports whether the run comes from another session than the
// session of this command. The program cannot compare the two when the run
// records no session, or when this command runs outside a session. The run
// then counts as a run of the session of this command.
func (st *state) foreign() bool {
	mine := runs.Session()

	return mine != "" && st.Session != "" && mine != st.Session
}

// version returns the version of the installed skill text.
func (r *run) version() (string, error) {
	version, err := r.skill.Version()
	if err != nil {
		return "", fmt.Errorf("finding the version of the skill: %w", err)
	}

	return version, nil
}

// newRunReason returns why the session of this command starts a new run in
// place of a run, or an empty text when the session continues the run.
//
// A session continues each run that has an unfinished task, with one
// exception. It does not continue a run that comes from another session and
// from another version of the skill text. That run holds the config, the
// rules.md, and the notes.md of that version.
//
// A run without a task has not started, so a new run loses nothing of it.
// The session continues that run only when the run records the session of
// this command and the installed version of the skill text.
func (r *run) newRunReason(st *state) (string, error) {
	version, err := r.version()
	if err != nil {
		return "", err
	}

	other, mine := st.foreign(), runs.Session()

	switch {
	case len(st.Tasks) > 0 && st.ended():
		return "this run has ended", nil
	case len(st.Tasks) > 0 && other && st.Skill != version:
		return "this run comes from another session and another version of the skill", nil
	case len(st.Tasks) > 0:
		return "", nil
	case other:
		return "this run holds no task, and another session created it", nil
	case st.Skill != version:
		return "this run holds no task, and another version of the skill created it", nil
	case st.Session == mine:
		return "", nil

	// The run and the command differ in their sessions, but one of them
	// names no session. So foreign counts the run as a run of this session.
	case mine == "":
		return "this run holds no task, and this command runs outside a session", nil
	default:
		return "this run holds no task, and it records no session", nil
	}
}

// counted returns a count and its noun.
func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}

	return fmt.Sprintf("%d %s", n, noun)
}

// action returns the text of an ACTION line. After the skill changes, each
// line tells the session to read SKILL.md again, because the action can
// name a command or a step that the caller does not know. As
// [run.reread] says, the caller must not hold the lock of the run.
func (r *run) action(text string) (string, error) {
	reread, err := r.reread()
	if err != nil {
		return "", err
	}

	return "ACTION " + reread + text, nil
}

// reread returns the text that tells the session to read SKILL.md again, or
// an empty text while the session knows the installed version.
//
// A home-manager switch can happen while a landing runs its check. So the
// function compares the versions when the command prints its line, and it
// records a change that it finds. Its caller must not hold the lock of the
// run.
func (r *run) reread() (string, error) {
	st, err := loadState(r.dir)
	if err != nil {
		// The action must reach the caller even when the command cannot
		// read or write the state file, such as on a full disk.
		return "", nil //nolint:nilerr // see the comment
	}

	mine := runs.Session()
	before, held := st.Loaded[mine]

	err = r.skill.Load(st.Loaded, mine)
	if err != nil {
		return "", fmt.Errorf("finding the version of the skill: %w", err)
	}

	if after := st.Loaded[mine]; mine != "" && (!held || before != after) {
		_ = r.edit(func() error { return nil }) //nolint:errcheck // see the comment above
	}

	reread, err := r.skill.Reread(st.Loaded, mine)
	if err != nil {
		return "", fmt.Errorf("finding the version of the skill: %w", err)
	}

	return reread, nil
}

// printAction prints an ACTION line.
func (r *run) printAction(text string) error {
	line, err := r.action(text)
	if err != nil {
		return err
	}

	r.printf("%s", line)

	return nil
}

// warnAction prints an ACTION line to stderr, for a command whose stdout
// holds only JSON. Both outputs can go to one file, and the line follows the
// JSON.
func (r *run) warnAction(text string) error {
	line, err := r.action(text)
	if err != nil {
		return err
	}

	err = r.flush()
	if err != nil {
		return err
	}

	r.out.Errorf("%s", line)

	return nil
}

// printJSON prints a value as JSON text.
func (r *run) printJSON(value any) error {
	text, err := runs.Encode(value, " ")
	if err != nil {
		return fmt.Errorf("encoding the output: %w", err)
	}

	r.printf("%s", text)

	return nil
}
