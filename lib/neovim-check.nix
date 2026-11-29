# This function builds a check of the Neovim config of a home-manager
# configuration. The check fails in each of these cases:
#
# - A run of nvim with no UI attached loads the kitty backend of image.nvim
#   or loads diagram.nvim, or prints to stdout or stderr.
# - The TUI does not load both the kitty backend and diagram.nvim, or
#   init.lua stops before the last plugin block.
# - Alt with h, j, k, or l does not move the current line in Normal mode or
#   the selection in Visual mode, or a move by one of these keys changes
#   register "1.
# - A move that raises an error leaves eventignore changed or hides the
#   error.
# - After the moves, a yank to register z leaves the cursor on another line
#   or makes a later delete jump there.
# - A delete, x, or Normal-mode Y moves the cursor to where an earlier yank
#   started. The earlier yank is a cancelled yank, a yank that :normal
#   leaves incomplete, or a yank to the black hole register. The check
#   types the keys one group at a time. It also runs the yank and the
#   delete in a single :normal command, and in the recording and the
#   replay of a macro. It does not test Visual-mode Y or :yank, which
#   still move the cursor there in a macro or a :normal command.
# - A yank with a motion by line, a search motion, or a textobject of
#   mini.ai or of treesitter moves the cursor away from where the yank
#   started.
# - The tabline does not show one tab for each listed buffer, or marks
#   another tab than the current buffer as current. It shows a tab for
#   the buffer of the starter, of mini.files, or of Telescope. The keys
#   [b, ]b, [B, and ]B do not move to the previous, the next, the first,
#   and the last tab.
# - The current tab does not take the colors of the Normal group, or the
#   current tab with unsaved changes does not take its background.
# - The dash key raises an error, or does not open mini.files at the
#   nearest existing directory of the buffer name. The check covers the
#   buffers of a file on disk and of two files missing from disk. It also
#   covers a terminal, a buffer with no name, and a nofile buffer whose
#   name is not a path. Inside a mini.files explorer, the key does not go
#   to the parent directory.
#
# The check runs the nvim of the configuration with its init.lua and its
# plugins. nvim exits 0 when init.lua fails, so no run relies on the exit
# status alone. The runs that cover image.nvim and diagram.nvim read the
# modules that nvim loaded, and the headless ones among them also read
# the output. The run that covers the Alt keys reads the buffer after
# each key and register "1 after the last one. It also reads the result
# of a move that raises an error, and the cursor line and the buffer
# around the yank to z. The run that covers the other yanks types its
# keys the way a person does and reads the buffer, the cursor, and
# register "0 after each case. The run that covers the tabline reads
# the string that mini.tabline draws and the highlight groups of the
# current tab. The runs that cover the dash key read the result of its
# callback and the directories of the explorer.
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

    # yank.lua types the keys of each case into a fresh buffer and writes
    # one line to "yanked" with the buffer, the cursor, and register "0
    # after it. The y mapping of yanky saves the cursor, and the next
    # TextYankPost puts the cursor back there. home/neovim.nix drops the
    # saved cursor on SafeState, which fires only when Neovim waits for
    # typed input. So yank.lua sends each group of keys with nvim_input
    # and waits on a timer before the next group, the way a person types.
    # home/neovim.nix also drops the saved cursor on the TextYankPost of
    # an operator other than y. It maps Normal-mode Y through yanky, so
    # each such Y saves the cursor afresh. No case types Y in Visual mode
    # or runs :yank.
    #
    # The first eleven cases leave the saved cursor behind with a
    # cancelled yank, a yank by :normal, or a yank to the black hole
    # register. The delete or the Y after it must act on the cursor line
    # and leave the cursor there. Four of these cases send the yank and
    # the delete or the Y in one group, so SafeState does not fire
    # between them. Two of the four run a :normal command. The other two
    # replay the macro that the case before each records in register q or
    # register w. The remaining cases yank with a motion and must leave
    # the cursor where it was before the yank. They cover a motion by
    # line, a search motion, which waits for input in Command-line mode,
    # and textobjects of mini.ai and of treesitter, which go through
    # Visual mode.
    cat >yank.lua <<'EOF'
    local five = { "1", "2", "3", "4", "5" }
    local cases = {
      { keys = { "gg", "y", "<Esc>", "G", "dd" } },
      { keys = { "gg", ":normal y<CR>", "G", "dd" } },
      { keys = { "gg", '"_yy', "G", "x" } },
      { keys = { "gg", 'V"_y', "G", "dd" } },
      { keys = { "gg", "y", "<Esc>", "G", "Y" } },
      { keys = { ':normal gg"_yyGx<CR>' } },
      { keys = { "qq", "gg", "y", "<Esc>", "G", "dd", "q" } },
      { keys = { "@q" } },
      { keys = { ':normal gg"_yyGY<CR>' } },
      { keys = { "qw", "gg", "y", "<Esc>", "G", "Y", "q" } },
      { keys = { "@w" } },
      { keys = { "G", "y", "k" } },
      { keys = { "G", "y", "?", "3", "<CR>" } },
      { lines = { "foo(bar,", "  baz) x" }, keys = { "G$hh", "y", "i", "(" } },
      {
        lines = { "local function f()", "  return 1", "end" },
        ft = "lua",
        keys = { "G$", "y", "af" },
      },
    }
    local seen, steps = {}, {}
    for _, case in ipairs(cases) do
      table.insert(steps, function()
        vim.cmd("enew!")
        vim.api.nvim_buf_set_lines(0, 0, -1, false, case.lines or five)
        if case.ft then vim.bo.filetype = case.ft end
        vim.fn.setreg("0", "")
      end)
      for _, keys in ipairs(case.keys) do
        table.insert(steps, function() vim.api.nvim_input(keys) end)
      end
      table.insert(steps, function()
        local pos = vim.api.nvim_win_get_cursor(0)
        local yanked = vim.fn.getreg("0"):gsub("\n", "|")
        table.insert(seen, table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), ",")
          .. " cursor=" .. pos[1] .. ":" .. pos[2] .. " yanked=" .. yanked)
      end)
    end
    table.insert(steps, function()
      vim.fn.writefile(seen, "yanked")
      vim.cmd("qa!")
    end)
    local step = 0
    local function run()
      step = step + 1
      steps[step]()
      if step < #steps then vim.defer_fn(run, 30) end
    end
    vim.schedule(run)
    EOF
    timeout 60 nvim -i NONE -u $initLua --headless -c 'luafile yank.lua' </dev/null
    diff -u --label want --label got - yanked <<'EOF'
    1,2,3,4 cursor=4:0 yanked=
    1,2,3,4 cursor=4:0 yanked=
    1,2,3,4, cursor=5:0 yanked=
    1,2,3,4 cursor=4:0 yanked=
    1,2,3,4,5 cursor=5:0 yanked=5
    1,2,3,4, cursor=5:0 yanked=
    1,2,3,4 cursor=4:0 yanked=
    1,2,3,4 cursor=4:0 yanked=
    1,2,3,4,5 cursor=5:0 yanked=5
    1,2,3,4,5 cursor=5:0 yanked=5
    1,2,3,4,5 cursor=5:0 yanked=5
    1,2,3,4,5 cursor=5:0 yanked=4|5|
    1,2,3,4,5 cursor=5:0 yanked=3|4|
    foo(bar,,  baz) x cursor=2:5 yanked=bar,|  baz
    local function f(),  return 1,end cursor=3:2 yanked=local function f()|  return 1|end
    EOF

    # tabline.lua writes one line to "tabs" for each state of the tabline:
    # the filetype of the current buffer, then the group and the name of
    # each tab that mini.tabline draws. The pattern skips the icon that
    # mini.icons puts before each name. The last two lines compare the
    # colors of the current tabs with those of Normal. Each of [B, ]B, [b,
    # and ]b runs from a buffer where the key of the other case lands on
    # another tab. So a config that swaps the two keys fails the diff.
    cat >tabline.lua <<'EOF'
    local seen = { "showtabline=" .. vim.o.showtabline }
    local function tabs()
      local t = { vim.bo.filetype }
      local line = MiniTabline.make_tabline_string()
      for group, name in line:gmatch("%%#MiniTabline(%w+)#%%%d+@MiniTablineSwitchBuffer@ %S+ (%S+) ") do
        table.insert(t, group .. ":" .. name)
      end
      table.insert(seen, table.concat(t, " "))
    end
    vim.cmd("edit a.txt")
    vim.cmd("edit b.lua")
    vim.cmd("edit c.md")
    tabs()
    for _, keys in ipairs({ "[B", "]B", "[b", "[b", "]b" }) do
      vim.api.nvim_feedkeys(keys, "x", false)
      tabs()
    end
    MiniStarter.open()
    tabs()
    MiniStarter.close()
    MiniFiles.open()
    tabs()
    MiniFiles.close()
    require("telescope.builtin").buffers()
    tabs()
    local function hl(name) return vim.api.nvim_get_hl(0, { name = name, link = false }) end
    local normal = hl("Normal")
    for _, group in ipairs({ "MiniTablineCurrent", "MiniTablineModifiedCurrent" }) do
      local h = hl(group)
      table.insert(seen, group .. " fg=" .. tostring(h.fg == normal.fg)
        .. " bg=" .. tostring(h.bg == normal.bg) .. " bold=" .. tostring(h.bold))
    end
    vim.fn.writefile(seen, "tabs")
    EOF
    timeout 60 nvim -i NONE -u $initLua --headless -c 'luafile tabline.lua' -c 'qa!' </dev/null
    diff -u --label want --label got - tabs <<'EOF'
    showtabline=2
    markdown Hidden:a.txt Hidden:b.lua Current:c.md
    text Current:a.txt Hidden:b.lua Hidden:c.md
    markdown Hidden:a.txt Hidden:b.lua Current:c.md
    lua Hidden:a.txt Current:b.lua Hidden:c.md
    text Current:a.txt Hidden:b.lua Hidden:c.md
    lua Hidden:a.txt Current:b.lua Hidden:c.md
    ministarter Hidden:a.txt Hidden:b.lua Hidden:c.md
    minifiles Hidden:a.txt Visible:b.lua Hidden:c.md
    TelescopePrompt Hidden:a.txt Visible:b.lua Hidden:c.md
    MiniTablineCurrent fg=true bg=true bold=true
    MiniTablineModifiedCurrent fg=false bg=true bold=true
    EOF

    # dash.lua opens the buffer of one case and calls the callback of the
    # dash map. Then it writes one line to "dashed" with the result of the
    # call and the explorer that mini.files shows. branch lists the
    # directories of the explorer, focus names the focused one, and entry
    # names the entry under the cursor. Each case runs in an nvim of its
    # own, because mini.files reopens the latest branch of a directory that
    # it showed before. The explorer of the explorer case shows <cwd>/sub
    # before the call, so its line shows that the map added <cwd> and
    # focused it.
    mkdir -p proj/sub
    touch proj/sub/f.txt
    cat >dash.lua <<'EOF'
    local case = vim.env.CASE
    local cwd = vim.fn.getcwd()
    if case == "term" then vim.cmd("terminal")
    elseif case == "enew" then vim.cmd("enew")
    elseif case == "nofile" then
      vim.cmd("enew | setlocal buftype=nofile")
      vim.api.nvim_buf_set_name(0, cwd .. "/scratch [1]")
    elseif case == "explorer" then MiniFiles.open(cwd .. "/sub/f.txt")
    end
    local ok, err = pcall(vim.fn.maparg("-", "n", false, true).callback)
    local st = MiniFiles.get_explorer_state()
    local function rel(p) return (p:gsub(vim.pesc(cwd), "<cwd>")) end
    local branch, focus, entry = "nil", "nil", "nil"
    if st then
      branch = table.concat(vim.tbl_map(rel, st.branch), ",")
      focus = rel(st.branch[st.depth_focus])
      local e = MiniFiles.get_fs_entry()
      entry = e and e.name or "nil"
    end
    vim.fn.writefile({ ("case=%s ok=%s err=%s ft=%s branch=%s focus=%s entry=%s"):format(
      case, tostring(ok), tostring(err), vim.bo.filetype, branch, focus, entry) }, "../dashed", "a")
    EOF
    for c in "file sub/f.txt" "new sub/new.txt" "newdir newdir/x.txt" term enew nofile "explorer"; do
      set -- $c
      (cd proj && CASE=$1 timeout 60 nvim -i NONE -u $initLua --headless $2 -c 'luafile ../dash.lua' -c 'qa!' </dev/null)
    done
    diff -u --label want --label got - dashed <<'EOF'
    case=file ok=true err=nil ft=minifiles branch=<cwd>/sub,<cwd>/sub/f.txt focus=<cwd>/sub entry=f.txt
    case=new ok=true err=nil ft=minifiles branch=<cwd>/sub focus=<cwd>/sub entry=f.txt
    case=newdir ok=true err=nil ft=minifiles branch=<cwd> focus=<cwd> entry=sub
    case=term ok=true err=nil ft=minifiles branch=<cwd> focus=<cwd> entry=sub
    case=enew ok=true err=nil ft=minifiles branch=<cwd> focus=<cwd> entry=sub
    case=nofile ok=true err=nil ft=minifiles branch=<cwd> focus=<cwd> entry=sub
    case=explorer ok=true err=nil ft=minifiles branch=<cwd>,<cwd>/sub,<cwd>/sub/f.txt focus=<cwd> entry=sub
    EOF

    touch "$out"
  ''
