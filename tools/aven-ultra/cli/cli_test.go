package cli_test

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

var errAct = errors.New("the command stopped")

// program returns a program whose commands print their arguments.
func program() *cli.Program[*cli.Output] {
	echo := func(out *cli.Output, args []string) error {
		for _, arg := range args {
			out.Printf("arg=%s", arg)
		}

		return nil
	}

	return &cli.Program[*cli.Output]{
		Name:    "tool group",
		Summary: "Test the program.",
		Open:    func(out *cli.Output) (*cli.Output, error) { return out, nil },
		Commands: []cli.Command[*cli.Output]{
			{Name: "raw", Args: "[FILTER...]", Raw: true, Setup: cli.NoFlags(echo), Help: "print each argument"},
			{Name: "one", Args: "REF", Min: 1, Max: 1, Setup: cli.NoFlags(echo), Help: "print one argument"},
			{Name: "none", Setup: cli.NoFlags(echo), Help: "take nothing"},
			{
				Name: "flags", Required: []string{"run"}, Help: "print a flag", Detail: "It fails after that.",
				Setup: func(fs *flag.FlagSet) func(*cli.Output, []string) error {
					run := fs.String("run", "", "the directory `DIR` of the run")
					fs.Bool("force", false, "replace the run")

					return func(out *cli.Output, _ []string) error {
						out.Printf("run=%s", *run)
						out.Errorf("a warning")

						return errAct
					}
				},
			},
		},
	}
}

func TestProgram(t *testing.T) {
	t.Parallel()

	const usage = "usage: tool group COMMAND\n\nTest the program.\n\nCommands:\n" +
		"  raw        print each argument\n  one        print one argument\n  none       take nothing\n" +
		"  flags      print a flag\n\nRun `tool group COMMAND --help` for the flags of a command."

	tests := map[string]struct {
		err    error
		text   string
		stdout string
		stderr string
		args   []string
	}{
		"help":            {args: []string{"--help"}, stdout: usage + "\n"},
		"no command":      {err: cli.ErrUsage, text: "name a command\n" + usage},
		"unknown command": {args: []string{"two"}, err: cli.ErrUsage, text: `unknown command "two"`},
		"arguments of another program": {
			args: []string{"raw", "--project", "app", "--", "-x"}, stdout: "arg=--project\narg=app\narg=--\narg=-x\n",
		},
		"help of a raw command": {
			args: []string{"raw", "--help"}, stdout: "usage: tool group raw [FILTER...]\n\nPrint each argument.\n",
		},
		"one argument":        {args: []string{"one", "a"}, stdout: "arg=a\n"},
		"too few arguments":   {args: []string{"one"}, err: cli.ErrUsage, text: "one takes the arguments REF"},
		"too many arguments":  {args: []string{"one", "a", "b"}, err: cli.ErrUsage, text: `unexpected argument "b"`},
		"unexpected argument": {args: []string{"none", "a"}, err: cli.ErrUsage, text: `unexpected argument "a"`},
		"missing flag":        {args: []string{"flags"}, err: cli.ErrUsage, text: "flags needs the flag --run"},
		"help of flags": {
			args: []string{"flags", "-h"},
			stdout: "usage: tool group flags --run DIR [FLAGS]\n\nPrint a flag. It fails after that.\n\nFlags:\n" +
				"  --force\n      Replace the run.\n  --run DIR\n      The directory DIR of the run.\n",
		},

		// The caller still gets the output of a command that failed.
		"failed command": {
			args: []string{"flags", "--run", "d"}, stdout: "run=d\n", stderr: "a warning\n", err: errAct,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			err := program().Run(tc.args, &stdout, &stderr)
			if tc.err == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.err)
				require.ErrorContains(t, err, tc.text)
			}

			assert.Equal(t, tc.stdout, stdout.String())
			assert.Equal(t, tc.stderr, stderr.String())
		})
	}
}

// Both outputs can go to one file, and the action of a command that prints
// JSON follows the JSON there.
func TestFlushWritesStderrFirst(t *testing.T) {
	t.Parallel()

	var file bytes.Buffer

	p := program()
	p.Commands[2].Setup = cli.NoFlags(func(out *cli.Output, _ []string) error {
		out.Printf("json")

		err := out.Flush()
		if err != nil {
			return err //nolint:wrapcheck // the test compares only the output
		}

		out.Printf("later")
		out.Errorf("action")

		return nil
	})

	require.NoError(t, p.Run([]string{"none"}, &file, &file))
	assert.Equal(t, "json\naction\nlater\n", file.String())
}

func TestValues(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		models map[string]string
		err    string
		args   []string
		limit  int
	}{
		"no flag":           {limit: 5, models: map[string]string{"default": "opus"}},
		"a count":           {args: []string{"--limit", "8"}, limit: 8, models: map[string]string{"default": "opus"}},
		"a count of zero":   {args: []string{"--limit", "0"}, err: "not a number of 1 or more"},
		"a word as a count": {args: []string{"--limit", "x"}, err: "not a number of 1 or more"},
		"models": {
			args: []string{"--model", "fixer=haiku", "--model", "fixer=sonnet", "--model", "default="}, limit: 5,
			models: map[string]string{"fixer": "sonnet"},
		},
		"an unknown role":   {args: []string{"--model", "cook=opus"}, err: "with a role out of fixer, default"},
		"a model id":        {args: []string{"--model", "fixer=claude-opus"}, err: "takes no model id"},
		"an unknown choice": {args: []string{"--state", "x"}, err: "not one of open, closed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			limit := cli.Count(fs, "limit", 5, "")
			models := cli.Model(fs, []string{"fixer"})
			cli.Choice(fs, "state", []string{"open", "closed"}, "the state `STATE`")

			_, err := cli.Parse(fs, tc.args)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)

				return
			}

			require.NoError(t, err)

			held := map[string]string{"default": "opus"}
			models.Apply(held)

			assert.Equal(t, tc.limit, *limit)
			assert.Equal(t, tc.models, held)
		})
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err     error
		status  int
		printed bool
	}{
		"nil":                {},
		"status":             {err: cli.StatusError(2), status: 2},
		"wrapped status":     {err: fmt.Errorf("landing: %w", cli.StatusError(130)), status: 130},
		"joined status":      {err: errors.Join(cli.StatusError(2), nil), status: 2},
		"status beside text": {err: errors.Join(errAct, cli.StatusError(2)), status: 2},
		"another error":      {err: errAct, status: 1, printed: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, printed := cli.Status(tc.err)
			assert.Equal(t, tc.status, status)
			assert.Equal(t, tc.printed, printed)
		})
	}
}
