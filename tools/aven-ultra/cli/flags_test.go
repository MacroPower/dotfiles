package cli_test

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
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

			var values cli.List

			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			on, text := fs.Bool("on", false, ""), fs.String("text", "", "")
			fs.Var(&values, "value", "")

			got, err := cli.Parse(fs, tc.args)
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
