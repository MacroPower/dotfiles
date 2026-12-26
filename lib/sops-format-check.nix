# Builds the flake check `sops-format`. `prettier` is the package that
# treefmt formats YAML with.
#
# sops indents YAML by 4 spaces by default, and prettier indents it by
# 2. The stores.yaml.indent setting of .sops.yaml makes the two agree,
# so that the commit hook accepts secrets/dotfiles.yaml as sops writes
# it.
#
# The check runs `task secrets:sync` and then `task secrets:edit` with
# a throwaway key, fake secrets, and the .sops.yaml of the repository.
# It fails when either task fails, writes a wrong value, or writes a file
# that prettier changes.
{ pkgs, prettier }:
let
  # Runs the command after `nix shell nixpkgs#<package> --command`. The
  # package is a build input of the check, because the build cannot fetch
  # it.
  fakeNix = pkgs.writeShellScriptBin "nix" ''
    if [[ "$1 $3" != "shell --command" ]]; then
      echo "unexpected command: nix $*" >&2
      exit 1
    fi
    shift 3
    exec "$@"
  '';

  # Prints the secrets for `doppler secrets download`, and succeeds for
  # `doppler me`.
  fakeDoppler = pkgs.writeShellScriptBin "doppler" ''
    if [[ $1 == secrets ]]; then
      cat ${secrets}
    fi
  '';

  # sops does not encrypt an empty value, so the file also holds a value
  # that is not a sops ciphertext.
  secrets = pkgs.writeText "secrets.json" (
    builtins.toJSON {
      EMPTY = "";
      TOKEN = "old-token";
    }
  );
in
pkgs.runCommand "sops-format"
  {
    nativeBuildInputs = [
      fakeDoppler
      fakeNix
      pkgs.go-task
      pkgs.openssh
      pkgs.sops
      pkgs.ssh-to-age
      prettier
    ];
  }
  ''
    export HOME=$TMPDIR/home
    export SOPS_AGE_KEY_FILE=$HOME/.config/sops/age/keys.txt
    mkdir -p "$HOME/.ssh" "$TMPDIR/repo"
    ssh-keygen -q -t ed25519 -N "" -f "$HOME/.ssh/id_ed25519"
    cd "$TMPDIR/repo"
    cp ${../.sops.yaml} .sops.yaml

    secretsTask() {
      task --taskfile ${../taskfiles/secrets/Taskfile.yaml} --dir . "$1"
    }

    # Fails when the token in the file is not $2, or when prettier
    # changes the file. $1 names the task that wrote the file.
    check() {
      local token
      token=$(sops decrypt --extract '["TOKEN"]' secrets/dotfiles.yaml)
      if [[ $token != "$2" ]]; then
        echo "task secrets:$1 wrote the token '$token', want '$2'" >&2
        exit 1
      fi
      cp secrets/dotfiles.yaml formatted.yaml
      prettier --write --log-level warn formatted.yaml
      if ! diff -u secrets/dotfiles.yaml formatted.yaml >&2; then
        echo "prettier changes the file that task secrets:$1 writes." >&2
        echo "Check the stores.yaml settings of .sops.yaml." >&2
        exit 1
      fi
    }

    secretsTask sync
    check sync old-token

    export EDITOR="sed -i s/old-token/new-token/"
    secretsTask edit
    check edit new-token

    touch "$out"
  ''
