# Builds the flake check `claude-tmux-images`. `home` is the
# home-manager configuration of the terrarium VM.
#
# In the workmux VM, tmux runs on the Mac, so the claude wrapper of
# `home` puts a `tmux` shim on PATH. The shim answers the queries that
# Claude Code sends to tmux before it draws images. The check runs the
# wrapper in tmux with the tmux.conf of `home`, inside a
# pseudo-terminal that answers as Ghostty does.
# claude-tmux-images-probe.py sends a prompt with an image. The check
# fails in each of these cases:
#
# - The image data does not reach the outer terminal. A bump of Claude
#   Code can change the queries. Compare them with guestTmuxShim in
#   home/claude.nix.
# - The image data reaches the outer terminal without the shim when
#   CLAUDE_CODE_FORCE_TERMINAL_IMAGES is 1. Claude Code then wraps the
#   data for tmux by itself, so replace the shim with that variable.
{ pkgs, home }:
pkgs.runCommand "claude-tmux-images"
  {
    nativeBuildInputs = [ pkgs.python3 ];
    TMUX_BIN = "${home.programs.tmux.package}/bin/tmux";
    TMUX_CONF = home.xdg.configFile."tmux/tmux.conf".source;
    CLAUDE_BIN = "${home.programs.claude-code.package}/bin/claude";
  }
  ''
    # The cases wait on Claude Code, so they run at the same time.
    python3 -I ${./claude-tmux-images-probe.py} shim &
    shim=$!
    python3 -I ${./claude-tmux-images-probe.py} control &
    control=$!
    fail=0
    wait "$shim" || fail=1
    wait "$control" || fail=1
    [ "$fail" = 0 ]
    touch "$out"
  ''
