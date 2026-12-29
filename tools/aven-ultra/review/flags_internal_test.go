package review

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err    string
		text   string
		args   []string
		want   []string
		values []string
		on     bool
	}{
		"no arguments": {want: []string{}},
		"flags first": {
			args: []string{"-on", "--text", "a", "x", "y"},
			want: []string{"x", "y"},
			on:   true,
			text: "a",
		},
		"flags last": {
			args: []string{"x", "y", "--text=a b", "--on"},
			want: []string{"x", "y"},
			on:   true,
			text: "a b",
		},
		"flags between": {
			args: []string{"x", "--on", "y", "--text", "a", "z"},
			want: []string{"x", "y", "z"},
			on:   true,
			text: "a",
		},
		"a repeated flag": {
			args:   []string{"x", "--value", "a", "--value", "b"},
			want:   []string{"x"},
			values: []string{"a", "b"},
		},
		"a value that is a": {args: []string{"--text", "--on", "x"}, want: []string{"x"}, text: "--on"},
		"two hyphens":       {args: []string{"x", "--", "--on", "-y"}, want: []string{"x", "--on", "-y"}},
		"texts with a hyphen": {
			args: []string{
				"- drop it",
				"-1",
				"--on = off",
				"-",
				"--on",
			},
			want: []string{"- drop it", "-1", "--on = off", "-"},
			on:   true,
		},
		"an unknown flag":  {args: []string{"x", "--of"}, err: "flag provided but not defined: -of"},
		"no value":         {args: []string{"x", "--text"}, err: "flag needs an argument: -text"},
		"help":             {args: []string{"x", "--help"}, err: flag.ErrHelp.Error()},
		"a wrong boolean":  {args: []string{"--on=maybe"}, err: "invalid boolean value"},
		"a joined boolean": {args: []string{"--on=false", "x"}, want: []string{"x"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var values list

			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			on, text := fs.Bool("on", false, ""), fs.String("text", "", "")
			fs.Var(&values, "value", "")

			got, err := parse(fs, tc.args)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.on, *on)
			assert.Equal(t, tc.text, *text)
			assert.Equal(t, tc.values, []string(values))
		})
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	help := f.cmd("--help")

	for _, c := range table() {
		assert.Contains(t, help, "\n  "+c.name+" ")

		// The help of a command does not need a run.
		assert.Regexp(t, "^usage: aven-ultra review "+c.name+"\\b", f.cmd(c.name, "--help"))
	}

	assert.Contains(
		t,
		f.cmd("set", "--help"),
		"usage: aven-ultra review set --note TEXT REF noted\n\nNote a task by hand.\n\n"+
			"Flags:\n  --note TEXT\n      The reason in TEXT, which the task gets as a note.\n",
	)

	for _, tc := range []struct {
		err  string
		args []string
	}{
		{err: "name a command\nusage: aven-ultra review COMMAND"},
		{args: []string{"land"}, err: `unknown command "land"`},
		{args: []string{"init", "--run", "x"}, err: "init needs the flag --project"},
		{args: []string{"init", "--limit", "0"}, err: "not a number of 1 or more"},
		{args: []string{"init", "--status", "done"}, err: "not one of inbox, backlog, todo, active"},
		{args: []string{"init", "--model", "reviewer=claude-opus-5-5"}, err: "The Agent tool takes no model id"},
		{args: []string{"status", "x"}, err: `unexpected argument "x"`},
		{args: []string{"add"}, err: "add takes the arguments REF..."},
		{args: []string{"answer", "A1"}, err: "answer takes the arguments ID... TEXT"},
		{args: []string{"relaunch", "a", "b"}, err: `unexpected argument "b"`},
	} {
		err := f.refused(tc.args...)
		assert.Contains(t, err, "aven-ultra: invalid arguments: ")
		assert.Contains(t, err, tc.err)
		assert.Contains(t, err, "\nusage: aven-ultra review ")
	}
}
