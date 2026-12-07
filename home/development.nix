{
  pkgs,
  lib,
  config,
  ...
}:

let
  runOnline = import ../lib/run-online.nix { inherit pkgs; };

  # OSC 52 pbcopy shim for Linux hosts (notably the terrarium lima VM).
  #
  # The chain is: shim -> outer client tty -> SSH -> Ghostty -> macOS clipboard.
  #
  # When inside tmux we deliberately route around tmux's clipboard machinery
  # by writing OSC 52 straight to the attached client's outer tty instead of
  # /dev/tty (the pane PTY). Two reasons:
  #   1. tmux interns the Ms= cap at client-attach time, so a stale session
  #      that started before a fix won't pick it up without detach+reattach.
  #   2. Even with set-clipboard set correctly, OSC 52 from a pane is always
  #      consumed by tmux's parser; if the cached Ms= is wrong the bytes are
  #      silently dropped on re-emit.
  # Writing directly to client_tty puts bytes onto the SSH PTY downstream of
  # tmux entirely, so neither failure mode applies.
  pbcopy-osc52 = pkgs.writeShellScriptBin "pbcopy" ''
    set -eu
    b64=$(${pkgs.coreutils}/bin/base64 -w0 < "''${1:-/dev/stdin}")
    osc() { printf '\e]52;c;%s\a' "$b64"; }

    if [ -n "''${TMUX:-}" ]; then
      client_tty=$(${config.programs.tmux.package}/bin/tmux \
        list-clients -F '#{client_tty}' 2>/dev/null | ${pkgs.coreutils}/bin/head -n1)
      if [ -n "$client_tty" ] && [ -w "$client_tty" ]; then
        osc > "$client_tty"
        exit 0
      fi
    fi

    if osc >/dev/tty 2>/dev/null; then exit 0; fi

    echo "pbcopy: no path to outer terminal (TMUX=''${TMUX:-unset})" >&2
    exit 1
  '';
in

{
  programs = {
    go = {
      enable = true;
      telemetry.mode = "off";
    };

    npm = {
      enable = true;
      package = null; # nodejs is already in home.packages
      settings.prefix = "\${HOME}/.npm";
    };

    uv = {
      enable = true;
      settings = {
        python-downloads = "automatic";
      };
    };
  };

  home = {
    sessionPath = [
      "$HOME/go/bin"
      "$HOME/.npm/bin"
    ];

    sessionVariables = lib.mkIf (config.dotfiles.hostname == "terrarium") {
      UV_PROJECT_ENVIRONMENT = ".venv-linux";
    };

    activation = {
      installPython = lib.hm.dag.entryAfter [ "writeBoundary" ] ''
        ${lib.optionalString pkgs.stdenv.hostPlatform.isDarwin ''
          # uv runs `install_name_tool` from PATH to patch libpython on
          # macOS. Activation starts with an empty PATH, so append the
          # system copy in /usr/bin, which matches the host architecture.
          export PATH="$PATH:/usr/bin"
        ''}
        # uv links the default Python into ~/.local/bin and warns when that
        # directory is missing from PATH. The session PATH holds it (see
        # home.sessionPath in default.nix), but activation does not.
        export PATH="$HOME/.local/bin:$PATH"
        # run-online keeps a download error from failing the activation
        # when the network is down. lib/run-online.nix says when a switch
        # runs the activation without DNS.
        run ${lib.getExe runOnline} ${pkgs.uv}/bin/uv python install --default --preview-features python-install-default
        # `install --default` counts any installed Python as a match, so it
        # never installs a newer patch release or rebuild. `upgrade` does,
        # and `|| true` keeps its download error from failing an offline
        # switch.
        run ${pkgs.uv}/bin/uv python upgrade || true
      '';
    };

    packages =
      with pkgs;
      [
        # Languages & runtimes
        nodejs
        gcc

        # Linters & formatters
        cspell
        editorconfig-checker
        prettier
        shellcheck

        # Python build dependencies
        openssl
        readline
        sqlite
        xz
        zlib
        tcl
      ]
      ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux [
        pbcopy-osc52
      ];
  };
}
