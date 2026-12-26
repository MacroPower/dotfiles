# Builds the flake check `claude-sandbox-pin`. `macs` holds the
# home-manager configuration of every macOS host, by name, and `guest`
# is the one of the terrarium VM.
#
# The claude wrapper of home/claude.nix passes `--settings` with
# sandbox.enabled and sandbox.autoAllowBashIfSandboxed. The Macs and the
# VM share the .claude/settings.local.json of a checkout. Without the
# flag, that file can turn the sandbox of either host on or off. The
# check fails in each of these cases:
#
# - The build command of the wrapper of a Mac does not pass both keys
#   with the values of the user settings of that Mac. Evaluation fails
#   with the name of each such Mac.
# - The DOTFILES_CLAUDE_UNSANDBOXED branch of the build command of a
#   Mac does not prepend a `--settings` that holds the same pin with the
#   sandbox off. Evaluation fails with the name of each such Mac. The
#   check skips a Mac that turns the sandbox off or skips permissions,
#   because its wrapper does not hold the branch.
# - A run of the wrapper of the guest with no arguments does not end its
#   command line with a `--settings` that pins both keys. The pin must
#   hold the values of the user settings of the guest.
# - A run of the wrapper of the guest with a `--settings` of the caller
#   does not end its command line with that `--settings`.
#
# The guest skips permissions, so its wrapper does not hold the
# DOTFILES_CLAUDE_UNSANDBOXED branch. Only the evaluation checks that
# branch.
#
# Claude Code reads only the last `--settings` flag. So the runs replace
# the program of the wrapper with a stub that prints the value of that
# flag.
{
  pkgs,
  lib,
  macs,
  guest,
}:
let
  # The keys of the user settings that the wrapper pins, as the JSON of
  # a `--settings` flag, with sandbox.enabled set to `enabled`.
  pinWith =
    enabled: home:
    builtins.toJSON {
      sandbox = {
        inherit enabled;
        inherit (home.programs.claude-code.settings.sandbox) autoAllowBashIfSandboxed;
      };
    };
  pinOf = home: pinWith home.programs.claude-code.settings.sandbox.enabled home;

  # The DOTFILES_CLAUDE_UNSANDBOXED branch of the wrapper, as the build
  # command quotes it. The branch is the argument of a `--run`, so the
  # build command holds each single quote of the branch as '\''.
  unsandboxedBranch =
    home:
    lib.replaceStrings [ "'" ] [ "'\\''" ]
      ''if [ -n "''${DOTFILES_CLAUDE_UNSANDBOXED-}" ]; then set -- --settings ${lib.escapeShellArg (pinWith false home)} "$@";'';

  # makeWrapper writes the argument of each `--add-flag` and `--run`
  # into the build command as the call site quotes it. The `set --` of a
  # `--run` prepends to the arguments of the caller, and the wrapper
  # passes those after every `--add-flag`. So the branch replaces the
  # pin of the `--add-flag` whenever the variable is set.
  pinsSettings =
    home:
    let
      buildCommand = builtins.unsafeDiscardStringContext home.programs.claude-code.package.buildCommand;
      hasBranch =
        !home.programs.claude-code.settings.sandbox.enabled
        || home.dotfiles.claude.dangerouslySkipPermissions
        || lib.hasInfix "--run '${unsandboxedBranch home}" buildCommand;
    in
    lib.hasInfix "--add-flag --settings" buildCommand
    && lib.hasInfix "--add-flag ${lib.escapeShellArg (pinOf home)}" buildCommand
    && hasBranch;

  unpinnedMacs = lib.attrNames (lib.filterAttrs (_: home: !(pinsSettings home)) macs);

  wrapper = guest.programs.claude-code.package;
in
assert lib.assertMsg (unpinnedMacs == [ ])
  "claude-sandbox-pin: the claude wrapper of these Macs does not pin the sandbox keys of their user settings, or its DOTFILES_CLAUDE_UNSANDBOXED branch does not pass the pin with the sandbox off: ${lib.concatStringsSep ", " unpinnedMacs}";
pkgs.runCommand "claude-sandbox-pin"
  {
    nativeBuildInputs = [ pkgs.jq ];
    want = pinOf guest;
  }
  ''
    stub=$TMPDIR/stub
    cat > "$stub" <<'EOF'
    #!${pkgs.runtimeShell}
    last=
    while [ "$#" -gt 0 ]; do
      if [ "$1" = --settings ]; then
        last=$2
        shift
      fi
      shift
    done
    printf '%s\n' "$last"
    EOF
    chmod +x "$stub"

    # The wrapper of the guest, with the stub in place of the program
    # that it starts.
    claude=$TMPDIR/claude
    target=$(sed -n 's/^exec -a "$0" "\([^"]*\)".*/\1/p' ${wrapper}/bin/claude)
    if [ -z "$target" ]; then
      echo "the wrapper does not hold an exec line" >&2
      exit 1
    fi
    sed "s|$target|$stub|" ${wrapper}/bin/claude > "$claude"
    chmod +x "$claude"
    export XDG_RUNTIME_DIR=$TMPDIR
    unset DOTFILES_CLAUDE_UNSANDBOXED

    fail=0
    expect() {
      local name=$1 want=$2 got=$3
      if ! jq -en --argjson want "$want" --argjson got "''${got:-null}" '$got == $want' > /dev/null; then
        echo "$name: the last --settings is '$got', want '$want'" >&2
        fail=1
      fi
    }

    expect "no arguments" "$want" "$("$claude")"
    expect "a --settings of the caller" '{"disableAllHooks":true}' \
      "$("$claude" --settings '{"disableAllHooks":true}' -p hi)"

    [ "$fail" = 0 ]
    touch "$out"
  ''
