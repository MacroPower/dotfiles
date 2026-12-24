# Builds the flake check `claude-context-color`. `home` is the
# home-manager configuration of the terrarium VM.
#
# The check runs the status line command of `home` with the
# claude-powerline config of `home`, for a model with a window of 1M
# tokens. It fails in each of these cases:
#
# - The context segment does not show the critical color 30000 tokens
#   before Claude Code compacts the conversation.
# - The context segment does not show the warning color 90000 tokens
#   before the compaction, such as when the critical color starts too
#   early.
{
  pkgs,
  lib,
  home,
}:
let
  inherit (home.programs.claude-code) settings;
  inherit (home.dotfiles.claude.powerline) colors;

  # Claude Code 2.1.358 compacts 33000 tokens before the conversation
  # reaches autoCompactWindow. It reserves 20000 tokens for the summary
  # and 13000 tokens as a buffer. To measure the point again, run
  # `claude --debug-file <file>` against a mock API that reports the
  # token count, and read the `autocompact: ... level=compact` lines.
  compactAt = settings.autoCompactWindow - 33000;

  payload =
    tokens:
    pkgs.writeText "payload.json" (
      builtins.toJSON {
        context_window = {
          context_window_size = 1000000;
          current_usage.input_tokens = tokens;
        };
      }
    );

  # The escape sequence parameters of the background color `hex`, such
  # as `48;2;255;0;0` for `#ff0000`.
  background =
    hex:
    "48;2;"
    + lib.concatMapStringsSep ";" (start: toString (lib.fromHexString (lib.substring start 2 hex))) [
      1
      3
      5
    ];
in
pkgs.runCommand "claude-context-color" { } ''
  export HOME=$TMPDIR COLUMNS=120 COLORTERM=truecolor FORCE_COLOR=3
  export CLAUDE_POWERLINE_CONFIG=${home.xdg.configFile."claude-powerline/config.json".source}

  fail=0
  # Renders the payload $2, and fails unless the output holds the
  # background color $3. $1 names the color.
  expect() {
    local got
    got=$(${settings.statusLine.command} < "$2")
    if [[ $got != *"$3"* ]]; then
      printf 'the context segment does not show the %s color: %q\n' "$1" "$got" >&2
      fail=1
    fi
  }

  expect critical ${payload (compactAt - 30000)} "${background colors.contextCritical.bg}"
  expect warning ${payload (compactAt - 90000)} "${background colors.contextWarning.bg}"

  [ "$fail" = 0 ]
  touch "$out"
''
