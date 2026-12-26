# Builds the flake check `lix-eval-cache`. `nix` is the nix.package of
# the terrarium VM, `macs` holds the home-manager configuration of every
# macOS host, by name, and `guest` is the one of the terrarium VM.
#
# Lix 2.95.4 and 2.96.0 write the string context of a string in the
# flake eval cache with a space between its elements, but split it on a
# semicolon when they read it. So a repeated nix eval of a string that
# refers to more than one store path, such as the text of a generated
# config file, fails with
# "store path ... contains illegal character ' '". home/claude.nix sets
# NIX_CONFIG to `eval-cache = false` in the env of Claude Code, so that
# the nix commands of Claude Code do not read the cache.
#
# The check evaluates such a string twice with that NIX_CONFIG, and
# then twice without it. It fails in each of these cases:
#
# - The claude-code settings of a Mac set another NIX_CONFIG than the
#   ones of the guest. Evaluation fails with the name of each such Mac.
# - An eval with the NIX_CONFIG of the guest fails or prints the wrong
#   text.
# - The repeated eval without that NIX_CONFIG succeeds. Lix then reads
#   the cache without the bug, so remove NIX_CONFIG from the env in
#   home/claude.nix and remove this check.
#
# The evals use a chroot store under $TMPDIR, so they can write the
# .drv files of the string to a store in the build sandbox.
{
  pkgs,
  lib,
  nix,
  macs,
  guest,
}:
let
  nixConfigOf = home: home.programs.claude-code.settings.env.NIX_CONFIG or "";
  want = nixConfigOf guest;
  otherMacs = lib.attrNames (lib.filterAttrs (_: home: nixConfigOf home != want) macs);

  # A flake whose cfg.text refers to two store paths, as the text of a
  # generated config file does. The derivations are never built, so
  # their system and builder do not matter.
  flake = pkgs.writeText "flake.nix" ''
    {
      outputs = _: let
        drv = name: derivation { inherit name; system = "none"; builder = "/none"; };
      in {
        cfg.text = "''${drv "a"} ''${drv "b"}";
      };
    }
  '';
in
assert lib.assertMsg (otherMacs == [ ])
  "lix-eval-cache: the claude-code settings of these Macs set another NIX_CONFIG than the ones of terrarium: ${lib.concatStringsSep ", " otherMacs}";
pkgs.runCommand "lix-eval-cache"
  {
    agentConfig = want;
  }
  ''
    export HOME=$TMPDIR/home XDG_CACHE_HOME=$TMPDIR/cache
    mkdir -p "$TMPDIR/flake"
    cp ${flake} "$TMPDIR/flake/flake.nix"
    base='experimental-features = nix-command flakes
    flake-registry ='

    # Prints cfg.text of the flake, with the settings of $1 on top of
    # the base settings.
    evalText() {
      NIX_CONFIG="$base
    $1" ${lib.getExe' nix "nix"} eval --store "$TMPDIR/store" --raw "path:$TMPDIR/flake#cfg.text"
    }

    # The first eval writes cfg.text to the cache, and the second reads
    # it from there.
    expected=$(evalText "")
    if evalText "" > /dev/null 2> "$TMPDIR/err"; then
      echo "a repeated nix eval of a string with two store paths succeeds without the NIX_CONFIG of Claude Code." >&2
      echo "Remove NIX_CONFIG from the env in home/claude.nix, and remove the lix-eval-cache check." >&2
      exit 1
    fi
    if ! grep -q "contains illegal character" "$TMPDIR/err"; then
      echo "the repeated nix eval without the NIX_CONFIG of Claude Code fails with another error:" >&2
      cat "$TMPDIR/err" >&2
      exit 1
    fi

    for run in first second; do
      got=$(evalText "$agentConfig")
      if [ "$got" != "$expected" ]; then
        echo "the $run nix eval with the NIX_CONFIG of Claude Code prints '$got', want '$expected'" >&2
        exit 1
      fi
    done
    touch "$out"
  ''
