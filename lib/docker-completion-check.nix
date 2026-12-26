# Builds the flake check `docker-completion`. `host` is the NixOS
# configuration of nixos-orbstack, whose `docker` command is a wrapper
# of hosts/nixos/orbstack.nix that runs nerdctl through sudo. The
# package of that command generates the completions of docker from the
# completion files of nerdctl, so a nixpkgs bump that renames one of
# these files stops the build of the host.
#
# The check fails when the package does not build, or when bash or fish
# does not complete `docker ru` to `docker run`.
{
  pkgs,
  lib,
  host,
}:
let
  wrapper =
    lib.findFirst (package: lib.getName package == "docker-nerdctl-wrapper")
      (throw "docker-completion: nixos-orbstack does not install docker-nerdctl-wrapper")
      host.config.environment.systemPackages;

  # The build cannot run the setuid sudo. nerdctl looks for a rootless
  # containerd when its user is not root, so this sudo runs the command as
  # root of a user namespace.
  testSudo = pkgs.writeShellScriptBin "sudo" ''
    exec ${lib.getExe' pkgs.util-linux "unshare"} --map-root-user "$@"
  '';

  # Prints each completion of `docker ru`. bash-completion finds the
  # completion file through XDG_DATA_DIRS, as in a login shell.
  bashComplete = pkgs.writeText "docker-completion.bash" ''
    source ${pkgs.bash-completion}/share/bash-completion/bash_completion
    _comp_load docker
    spec=$(complete -p docker) || exit 1
    [[ $spec =~ -F\ ([^ ]+) ]] || exit 1
    COMP_WORDS=(docker ru) COMP_CWORD=1 COMP_LINE="docker ru" COMP_POINT=9 COMP_TYPE=9
    "''${BASH_REMATCH[1]}" docker ru docker
    printf '%s\n' "''${COMPREPLY[@]}"
  '';
in
pkgs.runCommand "docker-completion-check"
  {
    nativeBuildInputs = [
      pkgs.fish
      testSudo
      wrapper
    ];
  }
  ''
    export HOME=$TMPDIR
    export XDG_DATA_DIRS=${wrapper}/share

    # nerdctl creates its data directory before it completes a command,
    # and the build cannot write to the default, /var/lib/nerdctl.
    export NERDCTL_TOML=$TMPDIR/nerdctl.toml
    echo "data_root = \"$TMPDIR/nerdctl\"" > "$NERDCTL_TOML"

    # Fails unless the completions $2 of the shell $1 hold `run`. fish
    # prints a description after each completion.
    expect_run() {
      if ! grep -qE '^run([[:space:]]|$)' <<< "$2"; then
        echo "$1 completes docker ru to these words, want run: $2" >&2
        docker __complete ru >&2 || true
        exit 1
      fi
    }

    expect_run bash "$(${lib.getExe pkgs.bashInteractive} ${bashComplete})"
    expect_run fish "$(fish -c 'complete --do-complete "docker ru"')"

    touch "$out"
  ''
