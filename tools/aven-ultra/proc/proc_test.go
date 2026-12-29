package proc_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

func TestRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	out, err := proc.Run(dir, "input", "/bin/sh", "-c", "cat; echo warning >&2")
	require.NoError(t, err)
	assert.Equal(t, proc.Output{Stdout: "input", Stderr: "warning\n"}, out)

	out, err = proc.Run(dir, "", "/bin/sh", "-c", "echo a; echo b >&2; exit 3")
	assert.Equal(t, proc.Output{Stdout: "a\n", Stderr: "b\n"}, out)

	var exit *proc.ExitError

	require.ErrorAs(t, err, &exit)
	require.EqualError(t, err, "/bin/sh -c 'echo a; echo b >&2; exit 3' failed in "+dir+":\na\nb\n")

	_, err = proc.Run(dir, "", dir+"/missing")
	require.ErrorContains(t, err, "running "+dir+"/missing: ")
	assert.NotErrorAs(t, err, &exit)
}

func TestJoin(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		want  string
		words []string
	}{
		"plain words":  {words: []string{"aven", "note", "APP-1", "--stdin"}, want: "aven note APP-1 --stdin"},
		"a space":      {words: []string{"a b"}, want: "'a b'"},
		"a quote":      {words: []string{"it's"}, want: `'it'"'"'s'`},
		"an empty one": {words: []string{"a", ""}, want: "a ''"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, proc.Join(tc.words...))
		})
	}
}

func TestTry(t *testing.T) {
	t.Parallel()

	out, ok, err := proc.Try(t.TempDir(), "/bin/sh", "-c", "echo out; exit 3")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "out\n", out.Stdout)

	_, ok, err = proc.Try(t.TempDir(), "/bin/sh", "-c", "exit 0")
	require.NoError(t, err)
	assert.True(t, ok)

	_, ok, err = proc.Try(t.TempDir(), "/missing/program")
	require.Error(t, err)
	assert.False(t, ok)
}

func TestText(t *testing.T) {
	t.Parallel()

	text, err := proc.Text(t.TempDir(), "/bin/sh", "-c", "echo; echo ' a b '")
	require.NoError(t, err)
	assert.Equal(t, "a b", text)

	var exit *proc.ExitError

	_, err = proc.Text(t.TempDir(), "/bin/sh", "-c", "exit 3")
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 3, exit.Status)
}
