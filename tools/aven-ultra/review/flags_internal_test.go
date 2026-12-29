package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUsage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	help := f.cmd("--help")

	for _, c := range table() {
		assert.Contains(t, help, "\n  "+c.Name+" ")

		// The help of a command does not need a run.
		assert.Regexp(t, "^usage: aven-ultra review "+c.Name+"\\b", f.cmd(c.Name, "--help"))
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
