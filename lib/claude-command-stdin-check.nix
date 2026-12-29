# Builds the flake check `claude-command-stdin`. `home` is the
# home-manager configuration of the terrarium VM.
#
# Claude Code leaves an open socket as the standard input of a Bash
# command whose text holds a heredoc or a `<` after a space. So
# home/claude.nix sets CLAUDE_ENV_FILE to a script that redirects the
# input of each Bash command from /dev/null.
#
# claude-command-stdin-probe.py runs the claude wrapper of `home`
# against a stub of the Anthropic API, which asks for such Bash
# commands. The check runs the probe under bash and under zsh. It fails
# in each of these cases:
#
# - With the CLAUDE_ENV_FILE of `home`, a program that reads standard
#   input does not get the end of the input at once.
# - With that CLAUDE_ENV_FILE, a redirect or a pipe inside a command
#   does not work, or a hook does not get its input.
# - Without CLAUDE_ENV_FILE, every one of the commands gets the end of
#   the input at once. Claude Code then does not have the bug, so remove
#   CLAUDE_ENV_FILE from the env in home/claude.nix and remove this
#   check. The variable is still necessary when one of them hangs.
{
  pkgs,
  lib,
  home,
}:
pkgs.runCommand "claude-command-stdin"
  {
    nativeBuildInputs = [ pkgs.python3 ];
    CLAUDE_BIN = "${home.programs.claude-code.package}/bin/claude";
    CLAUDE_ENV_FILE = home.programs.claude-code.settings.env.CLAUDE_ENV_FILE;
  }
  ''
    fail=0
    for shell in ${lib.getExe pkgs.bash} ${lib.getExe pkgs.zsh}; do
      for case in fixed control; do
        SHELL=$shell python3 -I ${./claude-command-stdin-probe.py} "$case" || fail=1
      done
    done
    [ "$fail" = 0 ]
    touch "$out"
  ''
