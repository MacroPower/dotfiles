# shellcheck shell=bash
#
# Runs a program that must outlive the command that starts it, such as a
# daemon that later commands talk to, in a systemd scope of its own.
#
# claude-command-scope.sh stops the scope of each command of Claude Code
# when the shell of the command exits, and so stops each process that
# the command left behind. This script moves the program into a scope
# in a slice under the slice of the commands, which no watcher stops. A
# process that the program forks remains in that scope, and the scope
# ends when its last process exits. The scope has the task and memory
# caps of a command scope, and the memory limit of the command slice
# covers it too. home/claude.nix builds this file into the
# claude-command-daemon program and replaces each @name@ placeholder,
# and home/playwright.nix runs playwright-cli through it.
#
# When the user manager does not answer on the user bus, the script
# runs the program with no scope.

if [ "$#" -eq 0 ]; then
  echo "usage: claude-command-daemon PROGRAM [ARGUMENT...]" >&2
  exit 2
fi

if ! @busctl@ --user --timeout=2 call org.freedesktop.systemd1 \
  /org/freedesktop/systemd1 org.freedesktop.DBus.Peer Ping \
  </dev/null >/dev/null 2>&1; then
  exec "$@"
fi

exec @systemdRun@ --user --scope --quiet --collect --expand-environment=no \
  --unit="claude-daemon-$$-${EPOCHREALTIME//[.,]/}" \
  --slice=@daemonSlice@ \
  --description="Claude Code daemon" \
  --property=TasksMax=@tasksMax@ \
  --property=MemoryMax=@memoryMax@ \
  --property=OOMPolicy=stop \
  -- "$@"
