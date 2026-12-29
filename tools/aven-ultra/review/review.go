package review

import (
	"fmt"
	"io"
	"path/filepath"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/skill"
)

const (
	// program is the start of each command, as the caller types it.
	program = "aven-ultra review"

	// skillName is the name of the skill that runs the commands. It also
	// names the directory of its records.
	skillName = "aven-ultrareview"

	summary = "Review the open aven tasks of a repository with agents, and keep the state of the run.\n" +
		"Run each command from inside the repository."
)

// run is one command on the run of a repository.
type run struct {
	out *cli.Output

	// loop decides which agent of a launch comes next.
	loop launch.Loop[launchInput, result]

	// st is the state of the run. [run.edit] loads it.
	st *state

	// repo is the path of the main checkout.
	repo string

	// dir is the run directory.
	dir string

	records runs.Records
	skill   skill.Skill
}

// Run runs the command that the first argument names.
func Run(args []string, stdout, stderr io.Writer) error {
	return newProgram(reviewTask).Run(args, stdout, stderr) //nolint:wrapcheck // the error is a message for the caller
}

// newProgram returns the commands with the loop of their launches.
func newProgram(loop launch.Loop[launchInput, result]) *cli.Program[*run] {
	return &cli.Program[*run]{
		Name:     program,
		Summary:  summary,
		Commands: table(),
		Open:     func(out *cli.Output) (*run, error) { return open(loop, out) },
	}
}

// open returns a command on the repository of the working directory. The
// command has no run directory yet.
func open(loop launch.Loop[launchInput, result], out *cli.Output) (*run, error) {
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

	return &run{out: out, loop: loop, repo: repo, records: records, skill: installed}, nil
}

// printf prints one line of output, as [cli.Output.Printf] does.
func (r *run) printf(format string, args ...any) {
	r.out.Printf(format, args...)
}

// warnf prints a warning.
func (r *run) warnf(format string, args ...any) {
	r.out.Errorf("aven-ultra: warning: "+format, args...)
}

// An absentError says why this host has no run of a repository.
type absentError struct {
	cause error

	// elsewhere is set when the run belongs to another host.
	elsewhere bool
}

// Error implements error.
func (e *absentError) Error() string {
	if e.elsewhere {
		return e.cause.Error() + ", so the run belongs to another host. This host has no run of this repository." +
			" Start one with init"
	}

	return "no run found, because " + e.cause.Error() + ". Start one with init"
}

// Unwrap returns the cause.
func (e *absentError) Unwrap() error {
	return e.cause
}

// find returns the run directory that this host records for the
// repository. The error is an [*absentError] when the host does not record
// a run, or when the directory does not hold a state file. A run belongs to
// another host when another host recorded it and its directory does not
// exist on this host.
func (r *run) find() (string, error) {
	record, err := r.records.Read(r.repo)
	if err != nil {
		return "", &absentError{cause: err}
	}

	if exists(filepath.Join(record.Run, "state.json")) {
		return record.Run, nil
	}

	file := r.records.File(r.repo)

	local, err := record.Local()
	if err != nil {
		return "", fmt.Errorf("reading the record of the run: %w", err)
	}

	if !local && !exists(record.Run) {
		return "", &absentError{
			cause: fmt.Errorf(
				"the host %s recorded the run at %s in %s, and that directory does not exist on this host",
				record.Host, record.Run, file,
			),
			elsewhere: true,
		}
	}

	return "", &absentError{
		cause: fmt.Errorf("%s names the run at %s, which holds no state.json", file, record.Run),
	}
}

// change finds the run of the repository and runs change on its state, as
// [run.edit] does.
func (r *run) change(claim bool, change func() error) error {
	dir, err := r.find()
	if err != nil {
		return err
	}

	r.dir = dir

	return r.edit(claim, change)
}
