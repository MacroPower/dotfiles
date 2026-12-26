package pkillguard_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"mvdan.cc/sh/v3/syntax"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/pkillguard"
)

// check parses command and runs the guard on it.
func check(t *testing.T, command string) (string, bool) {
	t.Helper()

	prog, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	require.NoError(t, err)

	return pkillguard.Check(prog, command)
}

func TestCheck(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		command string
		deny    bool
	}{
		"bare pattern":            {command: "pkill -f scratch/srv; echo after", deny: true},
		"quoted pattern":          {command: `pkill -f "http.server 8931"`, deny: true},
		"escaped space":           {command: `echo "a b"; pkill -f a\ b`, deny: true},
		"absolute path of pkill":  {command: "/usr/bin/pkill -f srv", deny: true},
		"after other commands":    {command: "cd /x && make; pkill -f srv || true", deny: true},
		"command substitution":    {command: "echo $(pkill -f srv)", deny: true},
		"function body":           {command: "stop() { pkill -f srv; }; stop", deny: true},
		"alternation":             {command: "pkill -f 'nothing-[x]|srv'", deny: true},
		"end anchor":              {command: "pkill -f 'srv.*$'", deny: true},
		"across lines":            {command: "pkill -f 'one.*two'\necho two", deny: true},
		"space for a line break":  {command: "echo a\necho b; pkill -f '[a] echo'", deny: true},
		"question mark for a tab": {command: "echo a\techo b; pkill -f 'a[?]echo'", deny: true},
		"options after pattern":   {command: "pkill srv -f", deny: true},
		"pattern after --":        {command: "pkill -f -- srv", deny: true},
		"long option":             {command: "pkill --full srv", deny: true},
		"option cluster":          {command: "pkill -ef srv", deny: true},
		"ignored case":            {command: "echo SRV; pkill -if '[s]rv'", deny: true},
		"signal number":           {command: "pkill -9 -f srv", deny: true},
		"signal name":             {command: "pkill -KILL -f srv", deny: true},
		"signal name, lowercase":  {command: "pkill -term -f srv", deny: true},
		"signal option":           {command: "pkill --signal KILL -f srv", deny: true},
		"signal option with =":    {command: "pkill --signal=TERM -f srv", deny: true},
		"user option":             {command: `pkill -u "$USER" -f srv`, deny: true},
		"inline user variable":    {command: `pkill -u"$USER" -f srv`, deny: true},
		"unreadable option":       {command: `pkill "$SIG" -f srv`, deny: true},
		"exact with wildcards":    {command: "pkill -xf '.*srv.*'", deny: true},
		"second call":             {command: "pkill -f '[s]rv-a'; pkill -f other", deny: true},
		"assigned variable":       {command: `P=/tmp/srv; $P & pkill -f "$P"`, deny: true},
		"assignment of variable":  {command: `D=/tmp/x; P=$D/srv; echo /tmp/x/srv; pkill -f "${P}"`, deny: true},
		"loop variable":           {command: `for p in srv-a srv-b; do pkill -f "$p"; done`, deny: true},
		"bracket and plain text":  {command: "./scratch/srv & sleep 1; pkill -f '[s]cratch/srv'", deny: true},
		"quoted tilde":            {command: "pkill -f '~/bin/srv'", deny: true},
		"tilde":                   {command: "pkill -f ~/bin/srv"},
		"tilde in a variable":     {command: `P=~/bin/srv; $P & pkill -f "$P"`},
		"question mark for a line break": {
			command: "echo a\necho b; pkill -f 'a[?]echo'",
		},
		"bracketed character":     {command: "pkill -f '[s]cratch/srv'; echo after"},
		"unassigned variable":     {command: `pkill -f "$S/server"`},
		"unmatched variable":      {command: `S=/tmp/x; pkill -f "$S/server"`},
		"reassigned variable":     {command: `P=srv; P=$(cat f); pkill -f "$P"`},
		"appended variable":       {command: `P=srv; P+=$X; pkill -f "$P"`},
		"unreadable expansion":    {command: `P=srv; pkill -f "${P%v}"`},
		"extended glob":           {command: `pkill -f @(srv)`},
		"arithmetic":              {command: `pkill -f "$((1 + 2))"`},
		"start anchor":            {command: "pkill -f '^python -m http'"},
		"exact":                   {command: "pkill -xf srv"},
		"without -f":              {command: "pkill srv"},
		"without a pattern":       {command: "pkill -f"},
		"invalid pattern":         {command: "pkill -f 'srv['"},
		"ignored ancestors":       {command: "pkill -A -f srv"},
		"ignored ancestors, long": {command: "pkill --ignore-ancestors -f srv"},
		"ignored ancestors in cluster": {
			command: "pkill -Af srv",
		},
		"signal zero":            {command: "pkill -0 -f srv"},
		"interrupt":              {command: "pkill -SIGINT -f srv"},
		"quit":                   {command: "pkill -QUIT -f srv"},
		"quit number":            {command: "pkill -3 -f srv"},
		"continue number":        {command: "pkill -18 -f srv"},
		"harmless long signal":   {command: "pkill --signal WINCH -f srv"},
		"children of a parent":   {command: `pkill -P "$pid" -f srv`},
		"inline option value":    {command: "pkill -fP123 srv"},
		"inline parent number":   {command: "pkill -P123 -f srv"},
		"inline parent variable": {command: "pkill -P$$ -f srv"},
		"inline long variable":   {command: `pkill --parent="$pid" -f srv`},
		"inline long path":       {command: `pkill --pidfile="$d/srv.pid" -f srv`},
		"terminal":               {command: "pkill --terminal=pts/1 -f srv"},
		"pgrep":                  {command: "pgrep -f srv"},
		"text of a commit":       {command: `git commit -m "stop using pkill -f srv"`},
		"heredoc":                {command: "cat <<'EOF' > stop.sh\npkill -f srv\nEOF"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reason, deny := check(t, tc.command)
			assert.Equal(t, tc.deny, deny)
			assert.Equal(t, tc.deny, strings.HasPrefix(reason, pkillguard.ReasonPrefix))
		})
	}
}

// TestCheckReason checks that the reason quotes the call and names a
// fix that the guard accepts.
func TestCheckReason(t *testing.T) {
	t.Parallel()

	reason, deny := check(t, "make; pkill -f scratch/srv; echo after")
	require.True(t, deny)
	assert.Contains(t, reason, "`pkill -f scratch/srv`")
	assert.Contains(t, reason, "`cmd & p=$!; ...; kill \"$p\"`")
	assert.Contains(t, reason, "`pkill -A -f <pattern>`")

	reason, deny = check(t, "pkill -f "+strings.Repeat("\u00e9", 60))
	require.True(t, deny)
	assert.Contains(t, reason, strings.Repeat("\u00e9", 20)+"...`")
}
