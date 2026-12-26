# Builds the flake check `claude-effort`. `home` is the home-manager
# configuration of the terrarium VM.
#
# In the user settings, Claude Code ignores a top-level effortLevel for
# Opus 5.5, Sonnet 5.5, and later versions. So home/claude.nix sets the
# effort level of each model in modelSettings.
#
# The check runs the claude wrapper of `home` with the effort and
# auto-compact settings of `home` as the user settings. `/effort status`
# and `/autocompact` print what Claude Code resolves for a model, and
# neither command sends a request. The check fails in each of these
# cases:
#
# - The model of the opus or sonnet alias does not start at high effort.
#   A bump of Claude Code can move an alias to a model without an entry
#   in modelSettings. Add the entry in home/claude.nix.
# - CLAUDE_CODE_EFFORT_LEVEL does not override the level of the entry.
# - The auto-compact window of either model does not come from the
#   settings.
{ pkgs, home }:
let
  settings = pkgs.writeText "settings.json" (
    builtins.toJSON {
      inherit (home.programs.claude-code.settings)
        autoCompactEnabled
        autoCompactWindow
        modelSettings
        ;
    }
  );
in
pkgs.runCommand "claude-effort" { } ''
  export HOME=$TMPDIR/home XDG_RUNTIME_DIR=$TMPDIR
  mkdir -p "$HOME/.claude"
  cp ${settings} "$HOME/.claude/settings.json"
  # Claude Code requires a login or a key before it runs a command.
  export ANTHROPIC_API_KEY=unused

  fail=0
  # Runs the slash command $2 on the model $1, and fails unless the
  # output holds $3.
  expect() {
    local got
    got=$(timeout 60 ${home.programs.claude-code.package}/bin/claude --model "$1" -p "$2" < /dev/null 2>&1) || true
    if [[ $got != *"$3"* ]]; then
      echo "$2 on $1 prints '$got', want '$3'" >&2
      fail=1
    fi
  }

  for model in opus sonnet; do
    expect "$model" "/effort status" "Current effort level: high"
    expect "$model" "/autocompact" "(from settings)"
    CLAUDE_CODE_EFFORT_LEVEL=low expect "$model" "/effort status" "Current effort level: low"
  done

  [ "$fail" = 0 ]
  touch "$out"
''
