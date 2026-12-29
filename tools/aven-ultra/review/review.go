package review

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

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

var (
	// errUsage reports arguments that do not match the usage text.
	errUsage = errors.New("invalid arguments")

	// errNoRepo reports a working directory outside a git repository.
	errNoRepo = errors.New("run this from inside a git repository")
)

// run is one command on the run of a repository.
type run struct {
	stdout io.Writer
	stderr io.Writer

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
	return runWith(reviewTask, args, stdout, stderr)
}

// runWith is [Run] with the loop of the launches.
func runWith(loop launch.Loop[launchInput, result], args []string, stdout, stderr io.Writer) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}

	switch name {
	case "":
		return fmt.Errorf("%w: name a command\n%s", errUsage, usage())
	case "-h", "-help", "--help":
		return show(stdout, usage())
	}

	for _, c := range table() {
		if c.name != name {
			continue
		}

		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		act := c.setup(fs)

		positional, err := parse(fs, args[1:])
		if errors.Is(err, flag.ErrHelp) {
			return show(stdout, c.usage(fs))
		}

		if err == nil {
			err = c.check(fs, positional)
		}

		if err != nil {
			return fmt.Errorf("%w: %w\n%s", errUsage, err, c.usage(fs))
		}

		// A reader such as head can close the pipe before the command ends.
		// A write to stdout or stderr then kills the program, so the command
		// must save the state before the first write.
		var out, warnings bytes.Buffer

		r, err := open(loop, &out, &warnings)
		if err != nil {
			return err
		}

		return errors.Join(act(r, positional), flush(stderr, &warnings), flush(stdout, &out))
	}

	return fmt.Errorf("%w: unknown command %q\n%s", errUsage, name, usage())
}

// flush writes the output that a command collected.
func flush(to io.Writer, output *bytes.Buffer) error {
	_, err := output.WriteTo(to)
	if err != nil {
		return fmt.Errorf("writing the output: %w", err)
	}

	return nil
}

// show prints a text and a newline.
func show(stdout io.Writer, text string) error {
	_, err := fmt.Fprintln(stdout, text)
	if err != nil {
		return fmt.Errorf("writing to stdout: %w", err)
	}

	return nil
}

// open returns a command on the repository of the working directory. The
// command has no run directory yet.
func open(loop launch.Loop[launchInput, result], stdout, stderr io.Writer) (*run, error) {
	out, ok, err := tryIn("", "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	first, _, _ := strings.Cut(out.Stdout, "\n")

	repo, found := strings.CutPrefix(first, "worktree ")
	if !ok || !found {
		return nil, errNoRepo
	}

	records, err := runs.Open(skillName)
	if err != nil {
		return nil, fmt.Errorf("finding the runs of this host: %w", err)
	}

	installed, err := skill.Find(skillName)
	if err != nil {
		return nil, fmt.Errorf("finding the skill: %w", err)
	}

	return &run{stdout: stdout, stderr: stderr, loop: loop, repo: repo, records: records, skill: installed}, nil
}

// printf prints one line of output. [Run] writes the output to stdout
// after the command saved the state.
func (r *run) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.stdout, format+"\n", args...) //nolint:errcheck // best effort
}

// warnf prints a warning. [Run] writes the warnings to stderr after the
// command saved the state.
func (r *run) warnf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.stderr, "aven-ultra: warning: "+format+"\n", args...) //nolint:errcheck // best effort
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
