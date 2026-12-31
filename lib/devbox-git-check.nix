# Builds the flake check `devbox-git`. `home` is the home-manager
# configuration of the terrarium VM.
#
# home/git.nix gives the VM a git that retries a failed open of the
# index. The devbox of home/tools.nix puts that git ahead of the git of
# each project. The check runs that devbox in two projects whose
# packages hold another git and a jq. The build sandbox does not have a
# network or a Nix daemon, so a stub answers the nix commands of devbox.
# The check fails in each of these cases:
#
# - The git of `home` does not carry pkgs/git-retry-index-open.patch.
#   Evaluation fails.
# - `devbox run`, the shellenv that direnv loads, or a `devbox run` of one
#   project inside another project finds another git than the one of
#   `home` first on PATH.
# - One of these finds another jq than the one of the project first.
{
  pkgs,
  lib,
  home,
}:
let
  git = home.programs.git.package;
  devbox = lib.findFirst (
    package: lib.getName package == "devbox"
  ) (throw "devbox-git: terrarium does not install devbox") home.home.packages;

  # Devbox runs nix to read its version, to resolve nixpkgs, and to get
  # the environment of the packages.
  nix = pkgs.writeShellScriptBin "nix" ''
    case "$*" in
      *--version*)
        echo "nix (Nix) 2.31.0"
        echo "System type: ${pkgs.stdenv.hostPlatform.system}"
        ;;
      *print-dev-env*)
        echo '{"variables":{"PATH":{"type":"exported","value":"/nix-env/bin"}}}'
        ;;
    esac
  '';
in
assert lib.assertMsg (lib.any (lib.hasSuffix "git-retry-index-open.patch") (
  map toString (git.patches or [ ])
)) "devbox-git: the git of terrarium does not carry pkgs/git-retry-index-open.patch";
pkgs.runCommand "devbox-git"
  {
    nativeBuildInputs = [ nix ];
  }
  ''
    export HOME=$TMPDIR/home USER=nobody
    export DEVBOX=${lib.getExe' devbox "devbox"}
    mkdir "$HOME"
    for project in outer inner; do
      bin=$TMPDIR/$project/.devbox/nix/profile/default/bin
      mkdir -p "$bin"
      echo '{"packages": {}}' > "$TMPDIR/$project/devbox.json"
      for tool in git jq; do
        printf '#!${pkgs.runtimeShell}\n' > "$bin/$tool"
        chmod +x "$bin/$tool"
      done
    done

    # Prints the git and the jq that come first on PATH.
    cat > "$TMPDIR/tools" <<'EOF'
    #!${pkgs.runtimeShell}
    command -v git jq
    EOF
    # Runs the tools script in the project named inner.
    cat > "$TMPDIR/nested" <<'EOF'
    #!${pkgs.runtimeShell}
    cd "$TMPDIR/inner" && "$DEVBOX" run -- "$TMPDIR/tools"
    EOF
    chmod +x "$TMPDIR/tools" "$TMPDIR/nested"

    fail=0
    # Compares the output $3 of the case $1 with the git of the VM and
    # the jq of the project $2.
    expect() {
      local want="${git}/bin/git
    $TMPDIR/$2/.devbox/nix/profile/default/bin/jq"
      if [ "$3" != "$want" ]; then
        printf '%s finds these tools:\n%s\nwant:\n%s\n' "$1" "$3" "$want" >&2
        fail=1
      fi
    }

    cd "$TMPDIR/outer"
    expect "devbox run" outer "$("$DEVBOX" run -- "$TMPDIR/tools")"
    expect "a nested devbox run" inner "$("$DEVBOX" run -- "$TMPDIR/nested")"
    expect "devbox shellenv" outer "$(
      eval "$("$DEVBOX" shellenv --init-hook --install --no-refresh-alias)"
      "$TMPDIR/tools"
    )"
    expect "a devbox run inside devbox shellenv" inner "$(
      eval "$("$DEVBOX" shellenv --init-hook --install --no-refresh-alias)"
      "$TMPDIR/nested"
    )"

    [ "$fail" = 0 ]
    touch "$out"
  ''
