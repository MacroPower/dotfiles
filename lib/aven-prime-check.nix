# Builds the flake check `aven-prime`. `home` is the home-manager
# configuration of the terrarium VM.
#
# The check runs the claude-aven-prime hook of the Claude Code settings
# of `home`. The hook prints the open tasks of a project when a session
# starts. Claude Code saves a hook output of more than 10,000 characters
# to a file and shows the session only a preview. So the hook cuts each
# section of the task list and names the command that lists every task
# of the section. The check fails in each of these cases:
#
# - SessionStart does not have a claude-aven-prime hook. The evaluation
#   of the check fails.
# - The hook prints more than 10,000 bytes for a project with many open
#   tasks.
# - For that project, the hook does not print a task of each section, or
#   the total of the open tasks.
# - The number of tasks that the hook reports as left out of a section
#   is wrong, or the command that it prints does not list every task of
#   the section.
# - The hook leaves out a task of a project with few open tasks.
# - The hook prints text outside a tracked project.
{
  pkgs,
  lib,
  home,
}:
let
  hook =
    lib.findFirst (lib.hasSuffix "/bin/claude-aven-prime")
      (throw "aven-prime: SessionStart does not have a claude-aven-prime hook")
      (
        map (hook: hook.command) (
          lib.concatMap (entry: entry.hooks) (home.programs.claude-code.settings.hooks.SessionStart or [ ])
        )
      );
in
pkgs.runCommand "aven-prime" { nativeBuildInputs = [ pkgs.aven ]; } ''
  export HOME=$TMPDIR/home XDG_STATE_HOME=$TMPDIR/home/.local/state AVEN_NO_UPDATE_CHECK=1
  mkdir -p "$HOME" small large
  for project in small large; do
    aven project create $project
    aven project path add $project "$PWD/$project"
  done

  fail() {
    echo "$1" >&2
    exit 1
  }

  # Prints the lines of the section $1 of the hook output `shown`.
  section() {
    sed -n "/^### $1\$/,/^\$/{//!p}" <<<"$shown"
  }

  shown=$(${hook})
  [ -z "$shown" ] || fail "the hook prints text outside a tracked project: $shown"

  cd small
  aven add 'active task' --status active
  read -r _ ready _ <<<"$(aven add 'ready task')"
  read -r _ blocked _ <<<"$(aven add 'blocked task')"
  aven dep add "$blocked" "$ready"
  shown=$(${hook})
  for name in Active Ready Blocked; do
    [[ $(section $name) == *"title=\"''${name,} task\""* && $(section $name | wc -l) == 1 ]] ||
      fail "the hook does not print only the $name task of a small project: $shown"
  done

  # Each section of the large project alone exceeds the limit.
  cd ../large
  each=40
  long=$(printf 'word %.0s' {1..60})
  for ((i = 0; i < each; i++)); do
    aven add "active $i $long" --status active
    read -r _ ready _ <<<"$(aven add "ready $i $long")"
    read -r _ blocked _ <<<"$(aven add "blocked $i $long")"
    aven dep add "$blocked" "$ready"
  done >/dev/null
  shown=$(${hook})

  size=$(wc -c <<<"$shown")
  ((size <= 10000)) || fail "the hook prints $size bytes for a project with many open tasks"
  [[ $shown == *"total=$((3 * each)) "* ]] ||
    fail "the hook does not print the total of the open tasks: $shown"

  # The commands must work from a directory that belongs to no project.
  # `list --ready` also lists active tasks, so the check counts only the
  # tasks of the section.
  cd ..
  for name in Active Ready Blocked; do
    rows=$(section $name | grep -c '^[A-Z0-9]*-[A-Z0-9]* status=') ||
      fail "the hook does not print a task of the $name section: $shown"
    note=$(section $name | tail -n 1)
    [[ $note =~ ^Tasks\ left\ out:\ ([0-9]+)\..*\`(aven\ list\ [a-z\ -]+)\`\.$ ]] ||
      fail "the hook does not say how to list the $name section: $note"
    ((rows + BASH_REMATCH[1] == each)) ||
      fail "the $name section holds $rows of $each tasks, but the hook prints: $note"
    listed=$(''${BASH_REMATCH[2]})
    [[ $(grep -c "title=\"''${name,} [0-9]" <<<"$listed") == "$each" ]] ||
      fail "the command of the $name section does not list its $each tasks: $note"
  done
  touch "$out"
''
