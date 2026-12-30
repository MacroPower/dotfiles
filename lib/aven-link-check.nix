# Builds the flake check `aven-link`. `macs` holds the home-manager
# configuration of every macOS host, by name, and `guest` is the one of
# the terrarium VM.
#
# The evaluation of the check fails when a Mac does not install the app of
# pkgs/aven-link.nix, which opens `aven://<ref>` links.
#
# A Linux system cannot build the app, so the check runs the script that
# the app calls. It builds the script with the tmux-popup-run of `guest`
# and with an `open` command that logs its arguments. The script then runs
# against a tmux server that loads the tmux.conf of `guest`, with clients
# in pseudo-terminals. aven-link-probe.py fails in each of these cases:
#
# - With two clients, the task does not open in a popup of the client that
#   has the focus, or it also opens in the other client.
# - With two focused clients, the popup does not open in the one with the
#   latest activity.
# - aven does not run in the directory of the active pane.
# - The popup does not open when the focus returns to the client only after
#   the script starts, as it does after the confirmation dialog of Ghostty.
# - The hooks of the workmux sidebar run while the popup is open, or they
#   are missing after it closes.
# - The popup or the window of a task that aven does not know closes before
#   the user can read the error.
# - No client has the focus, or no tmux server runs, and the script does
#   not start exactly one Ghostty window on the task. One case has a client
#   in a popup, which tmux always marks as focused.
# - The script opens a popup or a window for a link that is not `aven://`
#   and exactly one ref.
# - A click on an aven link in tmux does not open the popup, or the app in
#   the pane also gets the click.
# - A click on another link opens the popup, or an app that reads the mouse
#   does not get the click.
{
  pkgs,
  lib,
  macs,
  guest,
}:
let
  packageOf =
    name: home: lib.findFirst (package: lib.getName package == name) null home.home.packages;

  missing = lib.attrNames (lib.filterAttrs (_: home: packageOf "aven-link" home == null) macs);

  open = pkgs.writeShellScriptBin "open" ''
    IFS=$'\t'
    printf '%s\n' "$*" >>"$OPEN_LOG"
  '';

  inherit
    (pkgs.callPackage ../pkgs/aven-link.nix {
      tmuxPopupRun = packageOf "tmux-popup-run" guest;
      # The probe starts one tmux server per case, so the client that the
      # script calls must read the socket of the case.
      tmux = pkgs.writeShellScriptBin "tmux" ''
        exec ${lib.getExe pkgs.tmux} -S "$TMUX_SOCKET" "$@"
      '';
      popupArgs = [
        "-w"
        "80%"
        "-h"
        "80%"
      ];
      ghosttyArgs = [ "--keybind=cmd+x=unbind" ];
      openDir = "${open}/bin";
    })
    handler
    ;
in
assert lib.assertMsg (
  missing == [ ]
) "aven-link: these Macs do not install the app: ${lib.concatStringsSep ", " missing}";
pkgs.runCommand "aven-link"
  {
    nativeBuildInputs = [
      pkgs.aven
      pkgs.python3
    ];
    TMUX_BIN = lib.getExe pkgs.tmux;
    TMUX_CONF = guest.xdg.configFile."tmux/tmux.conf".source;
    AVEN_BIN = lib.getExe pkgs.aven;
    HANDLER = lib.getExe handler;
  }
  ''
    export HOME=$TMPDIR/home XDG_CONFIG_HOME=$TMPDIR/config XDG_STATE_HOME=$TMPDIR/state \
      AVEN_NO_UPDATE_CHECK=1 TERM=xterm-256color
    mkdir -p "$HOME"
    python3 -I ${./aven-link-probe.py}
    touch $out
  ''
