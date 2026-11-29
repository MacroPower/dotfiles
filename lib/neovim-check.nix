# This function builds a check of the Neovim config of a home-manager
# configuration. The check fails when a run of nvim with no UI attached
# loads the kitty backend of image.nvim or loads diagram.nvim, or prints
# to stdout or stderr. It also fails when the TUI does not load both, or
# when init.lua stops before the last plugin block.
#
# The check runs the nvim of the configuration with its init.lua and its
# plugins. nvim exits 0 when init.lua fails, so every run reads the
# modules that nvim loaded instead of the exit status. The headless runs
# also read the output.
#
# The check needs script of util-linux to give nvim a terminal, so it
# builds only on Linux.
{
  pkgs,
  # The home-manager configuration, as config.home-manager.users holds it.
  home,
}:
pkgs.runCommand "neovim-headless-check"
  {
    nativeBuildInputs = [
      home.programs.neovim.finalPackage
      pkgs.util-linux
    ];
    initLua = home.xdg.configFile."nvim/init.lua".source;
    pack = home.xdg.dataFile."nvim/site/pack/hm".source;
  }
  ''
    export HOME=$PWD/home SHELL=$BASH
    mkdir -p "$HOME/.local/share/nvim/site/pack"
    ln -s "$pack" "$HOME/.local/share/nvim/site/pack/hm"

    # The block of conform is the last plugin block of home/neovim.nix. So
    # conform=true shows that init.lua ran past the blocks that only a UI
    # runs.
    cat >probe.lua <<'EOF'
    vim.fn.writefile({
      "kitty=" .. tostring(package.loaded["image/backends/kitty"] ~= nil),
      "diagram=" .. tostring(package.loaded["diagram"] ~= nil),
      "conform=" .. tostring(package.loaded["conform"] ~= nil),
    }, "loaded")
    EOF
    run="timeout 60 nvim -i NONE -u $initLua -c 'luafile probe.lua' -c 'qa!'"

    # expect <case> <modules> <file>...: the probe found <modules>, and
    # each <file> of output is empty.
    expect() {
      local name=$1 want=$2 got file failed=
      shift 2
      got=$(paste -sd ' ' loaded)
      if [[ $got != "$want" ]]; then
        echo "$name: got '$got', want '$want'"
        failed=1
      fi
      for file in "$@"; do
        if [[ -s $file ]]; then
          echo "$name: nvim printed to $file:"
          cat -v "$file"
          echo
          failed=1
        fi
      done
      [[ -z $failed ]] || exit 1
      rm loaded
    }

    headless="kitty=false diagram=false conform=true"

    eval "$run --headless" </dev/null >stdout 2>stderr
    expect "headless, stdout on a file" "$headless" stdout stderr

    eval "$run --headless" </dev/null 2>stderr | cat >stdout
    expect "headless, stdout on a pipe" "$headless" stdout stderr

    script -qec "$run --headless 2>stderr" /dev/null </dev/null >stdout
    expect "headless, stdout on a terminal" "$headless" stdout stderr

    # The TUI draws on the terminal, and the nvim server of the TUI uses
    # stderr as its stdout. So this run redirects neither of the two.
    TERM=xterm-kitty script -qec "$run" /dev/null </dev/null >screen
    expect "TUI" "kitty=true diagram=true conform=true"

    touch "$out"
  ''
