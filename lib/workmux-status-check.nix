# Builds the flake check `workmux-status`. `home` is the home-manager
# configuration of the terrarium VM.
#
# The workmux-status hooks of home/claude.nix show in the tmux window
# whether Claude Code is working or waits for the user.
#
# The check runs the workmux-status hooks of the Claude Code settings of
# `home` in a tmux pane, and reads the status that workmux sets on the
# window. It fails in each of these cases:
#
# - UserPromptSubmit, Notification, PostToolUse, or PostToolUseFailure
#   does not have a workmux-status hook. The evaluation of the check
#   fails.
# - The hook of UserPromptSubmit does not set a status, or the hook of
#   Notification does not replace that status.
# - After the hook of PostToolUse or of PostToolUseFailure, the window
#   does not show the working status. The turn continues after a call
#   that fails, so the window must not ask for attention. The check runs
#   each hook on a working window and on a waiting window. A window
#   waits when Claude Code asks the user to approve a call.
{
  pkgs,
  lib,
  home,
}:
let
  # The script that runs each workmux-status hook of `event`.
  statusHook =
    event:
    let
      commands = lib.filter (lib.hasInfix "/bin/workmux-status ") (
        map (hook: hook.command) (
          lib.concatMap (entry: entry.hooks) (home.programs.claude-code.settings.hooks.${event} or [ ])
        )
      );
    in
    if commands == [ ] then
      throw "workmux-status: ${event} does not have a workmux-status hook"
    else
      pkgs.writeShellScript "workmux-status-${event}" (lib.concatLines commands);
in
pkgs.runCommand "workmux-status"
  {
    nativeBuildInputs = [
      pkgs.git
      pkgs.tmux
    ];
  }
  ''
    export HOME=$TMPDIR/home TMUX_TMPDIR=$TMPDIR XDG_RUNTIME_DIR=$TMPDIR TERM=xterm-256color
    mkdir -p "$HOME"
    cd "$HOME"
    tmux -f /dev/null new-session -d -s probe 'sleep 300'
    trap 'tmux kill-server' EXIT
    TMUX_PANE=$(tmux list-panes -a -F '#{pane_id}')
    TMUX=$(tmux display-message -p -t "$TMUX_PANE" '#{socket_path},#{pid},0')
    export TMUX TMUX_PANE

    # Runs the hook script $1 and sets `shown` to the status of the
    # window.
    fire() {
      timeout 30 "$1" <<< '{"session_id":"probe"}'
      shown=$(tmux show-options -wqv -t "$TMUX_PANE" @workmux_status)
    }

    fail=0
    # Fails unless the window shows the working status. $1 is the event
    # whose hook ran, and $2 is the status of the window before it.
    expectWorking() {
      if [ "$shown" != "$working" ]; then
        echo "$1 on a $2 window shows '$shown', want '$working'" >&2
        fail=1
      fi
    }

    fire ${statusHook "UserPromptSubmit"}
    working=$shown
    if [ -z "$working" ]; then
      echo "UserPromptSubmit does not set a status" >&2
      exit 1
    fi

    # Runs the hook script $2 of the event $1 on a working window and on
    # a waiting window.
    check() {
      fire ${statusHook "UserPromptSubmit"}
      fire "$2"
      expectWorking "$1" working

      fire ${statusHook "Notification"}
      if [ "$shown" = "$working" ]; then
        echo "Notification shows the working status '$shown'" >&2
        fail=1
      fi
      fire "$2"
      expectWorking "$1" waiting
    }

    check PostToolUse ${statusHook "PostToolUse"}
    check PostToolUseFailure ${statusHook "PostToolUseFailure"}

    [ "$fail" = 0 ]
    touch "$out"
  ''
