# shellcheck shell=bash
#
# Runs one command of Claude Code in a systemd scope of its own.
#
# Claude Code runs each Bash tool command, each hook command, and each
# stdio MCP server through the program that CLAUDE_CODE_SHELL_PREFIX
# names. It passes the whole command line as the one argument of that
# program. home/claude.nix builds this file into that program with
# writeShellApplication, and replaces each @name@ placeholder with a
# store path or a limit. test_claude_command_scope.py fills the
# placeholders in the same way.
#
# The scope caps the tasks and the memory of the command and of every
# process that it starts. A process remains in the scope when it joins a
# new process group or session. When the processes of the scope need
# more memory than the cap, the kernel kills one of them. OOMPolicy=stop
# then makes systemd stop the whole scope. Every scope sits in one
# slice, whose own memory limit covers all the commands together. When
# the scopes of the slice need more memory than that limit, the kernel
# kills the largest process of any scope. systemd then stops that scope.
#
# A watcher process waits for the shell of the command to exit, and
# then stops the scope. So no process that the command left behind
# runs on after the command ends or after Claude Code kills it at its
# timeout. The watcher starts in a new session and is not a child of
# this process. So it survives the kill of the process tree that
# Claude Code sends at a timeout. claude-command-daemon.sh starts a
# process that must outlive its command in a scope that no watcher
# stops.
#
# The scope lives in the user manager, so a restart or a crash of the
# user manager ends the command. When the user manager does not answer
# on the user bus, the script runs the command with no scope, so the
# commands that bring the user manager back still run. A command that
# already runs in a scope of this slice, such as a hook of a `claude`
# process that a Bash command started, remains in that scope.

command=${1:?usage: claude-command-scope COMMAND}

shell=@bash@
case ${SHELL-} in
*/bash | */zsh)
  if [ -x "$SHELL" ]; then
    shell=$SHELL
  fi
  ;;
esac

slice=@slice@
cgroup=$(</proc/self/cgroup)
case $cgroup in
*"/$slice/"*)
  exec "$shell" -c "$command"
  ;;
esac

# A socket file of the user bus outlives the user manager, so only a
# call that the manager answers shows that systemd-run can start a
# scope.
if ! @busctl@ --user --timeout=2 call org.freedesktop.systemd1 \
  /org/freedesktop/systemd1 org.freedesktop.DBus.Peer Ping \
  </dev/null >/dev/null 2>&1; then
  exec "$shell" -c "$command"
fi

# The scope keeps the PID of this process, because systemd-run and the
# shell each replace the process before them.
unit="claude-command-$$-${EPOCHREALTIME//[.,]/}"

# tail checks every second whether the process still runs.
# shellcheck disable=SC2016
@setsid@ --fork @bash@ -c '"$1" --pid="$2" --follow /dev/null; "$3" --user stop "$4"' \
  claude-command-watcher @tail@ "$$" @systemctl@ "$unit.scope" \
  </dev/null >/dev/null 2>&1

# The fixed description keeps the text of the command out of the
# journal lines of the user manager and out of `systemctl --user`.
# systemd-run expands ${name} and $name in its arguments by default,
# which changes a command that holds a parameter expansion of the shell,
# such as ${x##*/} or $$.
exec @systemdRun@ --user --scope --quiet --collect --expand-environment=no \
  --unit="$unit" --slice="$slice" \
  --description="Claude Code command" \
  --property=TasksMax=@tasksMax@ \
  --property=MemoryMax=@memoryMax@ \
  --property=OOMPolicy=stop \
  --property=TimeoutStopSec=10s \
  -- "$shell" -c "$command"
