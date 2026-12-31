# Builds the flake check `delta-hyperlinks`. `home` is the home-manager
# configuration of the terrarium VM.
#
# home/git.nix turns on the links of delta, and
# pkgs/workmux-delta-no-hyperlinks.patch turns them off for the diff view
# of `workmux dashboard`. The check commits to a repository with a GitHub
# remote, and it uses the git config and the workmux config of `home`. It
# fails in each of these cases:
#
# - The output of delta for `git show` does not link the commit hash or
#   a `#123` reference of the commit message to GitHub.
# - That output holds a file:// link.
# - The diff view of `workmux dashboard` does not show the text of a
#   changed line. A link sequence in the output of delta hides that text.
# - `workmux add` fails, or the output of delta in a shell pane of the
#   window that it creates does not link a `#123` reference to GitHub.
{
  pkgs,
  lib,
  home,
}:
let
  workmux = lib.findFirst (
    package: lib.getName package == "workmux"
  ) (throw "delta-hyperlinks: terrarium does not install workmux") home.home.packages;
in
pkgs.runCommand "delta-hyperlinks"
  {
    nativeBuildInputs = [
      pkgs.git
      pkgs.tmux
      pkgs.which
      home.programs.delta.package
    ];
  }
  ''
    export HOME=$TMPDIR/home TMUX_TMPDIR=$TMPDIR XDG_RUNTIME_DIR=$TMPDIR TERM=xterm-256color
    export LC_ALL=C.UTF-8 SHELL=${pkgs.runtimeShell}
    mkdir -p "$HOME/.config/git" "$HOME/.config/workmux" "$HOME/repo"
    ln -s ${home.xdg.configFile."git/config".source} "$HOME/.config/git/config"
    ln -s ${home.xdg.configFile."workmux/config.yaml".source} "$HOME/.config/workmux/config.yaml"
    cd "$HOME/repo"
    git init -q
    git remote add origin https://github.com/owner/repo
    echo before > file
    git add file
    git commit -qm 'feat: add a file (#123)'

    fail=0
    git show | delta --paging=never > show
    for url in "commit/$(git rev-parse HEAD)" issues/123; do
      if ! grep -qF "]8;;https://github.com/owner/repo/$url" show; then
        echo "delta does not link to $url" >&2
        fail=1
      fi
    done
    if grep -qF file:// show; then
      echo "delta links to a file" >&2
      fail=1
    fi
    [ "$fail" = 0 ] || cat -v show >&2
    rm show

    echo 'text of the changed line' > file
    # The dashboard shows the diff of a worktree only when a pane of the
    # worktree has an agent status.
    tmux -f /dev/null new-session -d -s probe -x 120 -y 40 'sleep 300'
    trap 'tmux kill-server' EXIT
    pane=$(tmux list-panes -a -F '#{pane_id}')
    socket=$(tmux display-message -p '#{socket_path},#{pid},0')
    TMUX=$socket TMUX_PANE=$pane ${workmux}/bin/workmux set-window-status working
    tmux new-window -n dashboard '${workmux}/bin/workmux dashboard --diff; sleep 300'
    shown=
    for _ in $(seq 60); do
      shown=$(tmux capture-pane -p -t probe:dashboard)
      [[ $shown == *'text of the changed line'* ]] && break
      sleep 0.5
    done
    if [[ $shown != *'text of the changed line'* ]]; then
      printf 'workmux dashboard does not show the changed line:\n%s\n' "$shown" >&2
      fail=1
    fi

    # tmux gives the panes of a new window the PATH of the client that
    # creates the window, which is workmux here.
    if ! TMUX=$socket TMUX_PANE=$pane timeout 60 ${workmux}/bin/workmux add links > add 2>&1; then
      echo "workmux add fails:" >&2
      cat add >&2
      fail=1
    else
      # The last pane of the workmux config holds a plain shell.
      shell=$(tmux list-panes -t probe:wm-links -F '#{pane_id}' | tail -n 1)
      tmux send-keys -t "$shell" "git show | delta --paging=never > $HOME/pane; touch $HOME/done" Enter
      for _ in $(seq 60); do
        [ -e "$HOME/done" ] && break
        sleep 0.5
      done
      if ! grep -qsF "]8;;https://github.com/owner/repo/issues/123" "$HOME/pane"; then
        echo "delta does not link to GitHub in a pane of workmux add" >&2
        tmux capture-pane -p -t "$shell" >&2
        cat -v "$HOME/pane" >&2 || true
        fail=1
      fi
    fi

    [ "$fail" = 0 ]
    touch "$out"
  ''
