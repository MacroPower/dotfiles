# Builds the flake check `tmux-k9s-copy`. `tmuxConf` is the tmux.conf
# of terrarium, and `k9sSettings` holds programs.k9s.settings of a Mac,
# which turn on the mouse in k9s. By default, tmux hands each drag in a
# pane with mouse reporting to the app. The MouseDrag1Pane binding of
# home/tmux.nix starts a copy-mode selection in a k9s pane instead.
#
# The check runs k9s in a tmux server that loads `tmuxConf`, attaches
# a client in a pseudo-terminal, and runs tmux-k9s-copy-probe.py. The
# probe fails in each of these cases:
#
# - k9s does not turn on mouse reporting.
# - A click on a row and the k9s copy key `c` do not write the name of
#   that row to the outer terminal as OSC 52.
# - A drag across a row in k9s does not start a copy-mode selection, or
#   the release does not write the row text to the outer terminal as
#   OSC 52. The probe drags in k9s started by the nix wrapper, and in
#   k9s started by the wrapped binary, which tmux names `.k9s-wrapped`
#   as it does on macOS.
# - A click on a row after a drag in k9s does not select the row.
# - A paste into the k9s filter prompt does not filter the table.
# - A drag in another app that reports the mouse starts copy mode
#   instead of reaching the app.
# - A drag in an app without mouse reporting does not start copy mode,
#   or writes input to the app.
{
  pkgs,
  tmuxConf,
  k9sSettings,
}:
let
  yaml = pkgs.formats.yaml { };

  k9sConfig = yaml.generate "k9s-config.yaml" k9sSettings;

  kubeconfig = yaml.generate "kubeconfig" {
    apiVersion = "v1";
    kind = "Config";
    clusters = [
      {
        name = "unreachable";
        cluster.server = "https://127.0.0.1:1";
      }
    ];
    contexts =
      map
        (name: {
          inherit name;
          context = {
            cluster = "unreachable";
            user = "probe";
          };
        })
        [
          "alpha-ctx"
          "beta-ctx"
        ];
    current-context = "alpha-ctx";
    users = [
      {
        name = "probe";
        user.token = "probe";
      }
    ];
  };

  # Logs the input it reads to the file that its first argument names.
  # With "mouse" as its second argument, it turns on mouse reporting with
  # drag events in SGR encoding first.
  mouseApp = pkgs.writeText "mouse-app.py" ''
    import os, select, sys, time, tty

    log = open(sys.argv[1], "wb", buffering=0)
    tty.setraw(0)
    if sys.argv[2] == "mouse":
        os.write(1, b"\x1b[?1049h\x1b[?1002h\x1b[?1006hmouse app\r\n")
    else:
        os.write(1, b"\x1b[?1049hplain app\r\n")
    end = time.monotonic() + 120
    while time.monotonic() < end:
        if select.select([0], [], [], 0.2)[0]:
            log.write(os.read(0, 1024))
  '';
in
pkgs.runCommand "tmux-k9s-copy"
  {
    # tcell in k9s reads the terminfo entry of tmux-256color with
    # infocmp.
    nativeBuildInputs = [
      pkgs.ncurses
      pkgs.python3
    ];
    TMUX_BIN = "${pkgs.tmux}/bin/tmux";
    K9S_BIN = "${pkgs.k9s}/bin/k9s";
    K9S_WRAPPED_BIN = "${pkgs.k9s}/bin/.k9s-wrapped";
    TMUX_CONF = tmuxConf;
    MOUSE_APP = mouseApp;
    KUBECONFIG = kubeconfig;
  }
  ''
    export HOME=$TMPDIR/home XDG_CONFIG_HOME=$TMPDIR/config XDG_STATE_HOME=$TMPDIR/state TERM=xterm-256color
    mkdir -p "$HOME" "$XDG_CONFIG_HOME/k9s"
    cp ${k9sConfig} "$XDG_CONFIG_HOME/k9s/config.yaml"
    python3 -I ${./tmux-k9s-copy-probe.py}
    touch $out
  ''
