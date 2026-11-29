# This function builds a check of the Neovim config of a home-manager
# configuration. The check fails when a run of nvim with no UI attached
# loads the kitty backend of image.nvim or loads diagram.nvim, or prints
# to stdout or stderr. It also fails when the TUI does not load both, or
# when init.lua stops before the last plugin block. It also fails when
# Alt with h, j, k, or l does not move the current line in Normal mode or
# the selection in Visual mode. A move by one of these keys that changes
# register "1 fails the check too. It also fails when a move that raises
# an error leaves eventignore changed or hides the error. It also fails
# when, after the moves, a yank to register z leaves the cursor on another
# line or makes a later delete jump there.
#
# The check runs the nvim of the configuration with its init.lua and its
# plugins. nvim exits 0 when init.lua fails, so no run relies on the exit
# status alone. The runs that cover image.nvim and diagram.nvim read the
# modules that nvim loaded, and the headless ones among them also read
# the output. The run that covers the Alt keys reads the buffer after
# each key and register "1 after the last one. It also reads the result
# of a move that raises an error, and the cursor line and the buffer
# around the yank to z.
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

    # move.lua presses each Alt key in Normal mode and in Visual mode, and
    # writes one line to "moved" for the buffer after each press. The next
    # line holds register "1. yanky copies each entry of its yank history
    # to the numbered registers, so a move that enters the history changes
    # that register.
    #
    # An unknown direction makes mini.move raise an error partway through a
    # move, after it cuts the line. A count of 1 does not reach the error.
    #
    # The last lines cover a yank to z by hand. The y mapping of yanky saves
    # the cursor, and the TextYankPost handler of yanky restores it. When
    # the handler skips the yank, the cursor stays where the motion left it,
    # and the next delete jumps to the saved line.
    cat >move.lua <<'EOF'
    vim.bo.expandtab = true
    vim.bo.shiftwidth = 2
    vim.api.nvim_buf_set_lines(0, 0, -1, false, { "ab", "cd" })
    vim.fn.setreg("1", "keep")
    local seen = {}
    for _, keys in ipairs({
      "<M-j>", "<M-k>", "<M-l>", "<M-h>",
      "V<M-j><Esc>", "V<M-k><Esc>", "v<M-l><Esc>", "v<M-h><Esc>",
    }) do
      vim.api.nvim_feedkeys(vim.keycode(keys), "x", false)
      table.insert(seen, table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), ","))
    end
    table.insert(seen, "reg1=" .. vim.fn.getreg("1"))
    local ok = pcall(MiniMove.move_line, "bogus", { n_times = 2 })
    table.insert(seen, "failed=" .. tostring(not ok) .. " eventignore=" .. vim.o.eventignore)
    vim.api.nvim_buf_set_lines(0, 0, -1, false, { "ab", "cd", "ef" })
    vim.api.nvim_win_set_cursor(0, { 2, 0 })
    vim.api.nvim_feedkeys('"zyk', "x", false)
    table.insert(seen, "line=" .. vim.fn.line("."))
    vim.api.nvim_feedkeys("Gdd", "x", false)
    table.insert(seen, table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), ","))
    vim.fn.writefile(seen, "moved")
    EOF
    timeout 60 nvim -i NONE -u $initLua --headless -c 'luafile move.lua' -c 'qa!' </dev/null
    diff -u --label want --label got - moved <<'EOF'
    cd,ab
    ab,cd
      ab,cd
    ab,cd
    cd,ab
    ab,cd
    ba,cd
    ab,cd
    reg1=keep
    failed=true eventignore=
    line=2
    ab,cd
    EOF

    touch "$out"
  ''
