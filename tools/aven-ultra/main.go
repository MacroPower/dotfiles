package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/closer"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/review"
)

const usage = `usage: aven-ultra COMMAND

Commands:
  check FILE       print OK, or each fault of the result in FILE
  close COMMAND    close the open aven tasks of a repository
  review COMMAND   review the open aven tasks of a repository`

// errUsage reports arguments that do not match the usage text.
var errUsage = errors.New("invalid arguments")

// faultsError holds each fault of a result.
type faultsError []string

// Error returns one line per fault.
func (e faultsError) Error() string {
	return strings.Join(e, "\n")
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the command that args name and returns the exit status.
func run(args []string, stdout, stderr io.Writer) int {
	err := dispatch(args, stdout, stderr)

	status, printed := cli.Status(err)
	if !printed {
		return status
	}

	var faults faultsError

	prefix := "aven-ultra: "
	if errors.As(err, &faults) {
		prefix = ""
	}

	log.New(stderr, prefix, 0).Print(err)

	return status
}

// dispatch runs the command that the first argument names.
func dispatch(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("aven-ultra", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return show(stdout, usage)
	}

	if err != nil {
		return fmt.Errorf("%w: %w\n%s", errUsage, err, usage)
	}

	switch fs.Arg(0) {
	case "check":
		return check(fs.Args()[1:], stdout)
	case "close":
		return closer.Run(fs.Args()[1:], stdout, stderr) //nolint:wrapcheck // the error is a message for the caller
	case "review":
		return review.Run(fs.Args()[1:], stdout, stderr) //nolint:wrapcheck // the error is a message for the caller
	case "":
		return fmt.Errorf("%w: name a command\n%s", errUsage, usage)
	default:
		return fmt.Errorf("%w: unknown command %q\n%s", errUsage, fs.Arg(0), usage)
	}
}

// check checks the result in the file that args name. It shows OK, or it
// returns the faults of the result as a [faultsError].
func check(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: check takes one file\n%s", errUsage, usage)
	}

	faults, err := launch.Check(args[0])
	if err != nil {
		return fmt.Errorf("checking %s: %w", args[0], err)
	}

	if len(faults) > 0 {
		return faultsError(faults)
	}

	return show(stdout, "OK")
}

// show prints a text and a newline.
func show(stdout io.Writer, text string) error {
	_, err := fmt.Fprintln(stdout, text)
	if err != nil {
		return fmt.Errorf("writing to stdout: %w", err)
	}

	return nil
}
