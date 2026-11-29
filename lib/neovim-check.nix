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
# - A delete, x, Y in Normal mode or in Visual mode, zy, or :yank moves
#   the cursor to where an earlier yank started. The earlier yank is a
#   cancelled yank, a yank that :normal leaves incomplete, or a yank to
#   the black hole register. The check types the keys one group at a
#   time. It also runs the yank and the delete in a single :normal
#   command, and in the recording and the replay of a macro. It does not
#   test a yank by :normal!, which still moves the cursor there in a
#   macro or a :normal command.
# - A yank with a motion by line, a search motion, or a textobject of
#   mini.ai or of treesitter moves the cursor away from where the yank
#   started. A y in Visual mode does the same.
# - The tabline does not show one tab for each listed buffer, or marks
#   another tab than the current buffer as current. It shows a tab for
#   the buffer of the starter, of mini.files, or of Telescope. The keys
#   [b, ]b, [B, and ]B do not move to the previous, the next, the first,
#   and the last tab.
# - The current tab does not take the colors of the Normal group, or the
#   current tab with unsaved changes does not take its background.
# - In one window of a split, <leader>d does not unlist the buffer of the
#   window, or the tab page does not keep both windows. On a modified
#   buffer, the key does not ask to confirm, the answer No does not keep
#   the buffer, or the answer Yes does not close it and keep both windows.
#   On the last listed buffer, the window does not stay with an empty
#   listed buffer.
# - The dash key raises an error, or does not open mini.files at the
#   nearest existing directory of the buffer name. The check covers the
#   buffers of a file on disk and of two files missing from disk. It also
#   covers a terminal, a buffer with no name, and a nofile buffer whose
#   name is not a path. Inside a mini.files explorer, the key does not go
#   to the parent directory.
# - The neo-tree sidebar does not open 32 columns wide at the left edge
#   with mini.indentscope off, or does not list dotfiles and put the
#   cursor on the current file. <leader>E does not open and close it.
#   vim-illuminate finds references in the tree. A session saved with the
#   tree open restores a window for the tree. nvim . does not open the
#   tree to the left of an empty window, or also opens mini.files. :e
#   <dir> in a file window opens netrw instead of the tree. Quitting the
#   last file window does not also close the tree and exit.
# - In the neo-tree sidebar, the dash key does not open mini.files at the
#   entry under the cursor. It raises an error on a node whose id is not
#   a path, such as a terminal in the buffers source. A file that the
#   explorer opens from there does not open in the file window, or quits
#   nvim.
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
# current tab. The run that covers <leader>d reads the windows and the
# listed buffers after each press. The runs that cover the dash key read
# the result of its callback and the directories of the explorer. The
# runs that cover neo-tree read the windows, the lines of the tree, the
# session file, and the references that vim-illuminate stores.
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
    # an operator other than y and on the TextYankPost of a :yank. It
    # maps Normal-mode Y through yanky, so each such Y saves the cursor
    # afresh. It drops the saved cursor on each Y in Visual mode and on
    # each zy.
    #
    # The first nineteen cases leave the saved cursor behind with a
    # cancelled yank, a yank by :normal, or a yank to the black hole
    # register. The delete, the Y, the :yank, or the zy after it must act
    # on the cursor line and leave the cursor there. Ten of these cases
    # send the yank and the command after it in one group, so SafeState
    # does not fire between them. Six of the ten run a :normal command.
    # The other four replay the macro that the case before each records
    # in register q, w, e, or r. The remaining cases yank with a motion
    # or from Visual mode and must leave the cursor where it was before
    # the yank. They cover a motion by line, a search motion, textobjects
    # of mini.ai and of treesitter, and a y in Visual mode. The search
    # motion waits for input in Command-line mode, and the textobjects go
    # through Visual mode.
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
      { keys = { ':normal gg"_yyGVY<CR>' } },
      { keys = { "qe", "gg", '"_yy', "G", "V", "Y", "q" } },
      { keys = { "@e" } },
      { keys = { [[:exe "normal gg\"_yyG:yank\r"<CR>]] } },
      { keys = { "qr", "gg", '"_yy', "G", ":yank<CR>", "q" } },
      { keys = { "@r" } },
      { keys = { ':normal gg"_yyGzyy<CR>' } },
      { keys = { ':normal gg"_yyGVzy<CR>' } },
      { keys = { "G", "y", "k" } },
      { keys = { "G", "y", "?", "3", "<CR>" } },
      { lines = { "foo(bar,", "  baz) x" }, keys = { "G$hh", "y", "i", "(" } },
      {
        lines = { "local function f()", "  return 1", "end" },
        ft = "lua",
        keys = { "G$", "y", "af" },
      },
      { lines = { "aaa", "bbb", "ccc" }, keys = { "gg", "l", "V", "j", "y" } },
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
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=5|
    1,2,3,4,5 cursor=5:0 yanked=4|5|
    1,2,3,4,5 cursor=5:0 yanked=3|4|
    foo(bar,,  baz) x cursor=2:5 yanked=bar,|  baz
    local function f(),  return 1,end cursor=3:2 yanked=local function f()|  return 1|end
    aaa,bbb,ccc cursor=2:1 yanked=aaa|bbb|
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

    # bufremove.lua presses <leader>d in each case and writes one line to
    # "removed" with the windows of the tab page and the buffer that it
    # closed. The split cases show a.txt and b.txt in two windows and press
    # the key in the window of a.txt. Each window line names the buffer of
    # each window. A headless nvim cannot show the prompt for a modified
    # buffer. So the modified cases replace vim.fn.confirm with a stub that
    # records the message and answers No, and then Yes. The last case
    # closes the only listed buffer, and its window then shows an empty
    # listed buffer.
    cat >bufremove.lua <<'EOF'
    local seen = {}
    local function wins()
      local t = {}
      for _, w in ipairs(vim.api.nvim_tabpage_list_wins(0)) do
        table.insert(t, vim.fn.fnamemodify(vim.api.nvim_buf_get_name(vim.api.nvim_win_get_buf(w)), ":t"))
      end
      return #t .. " " .. table.concat(t, ",")
    end
    local function split()
      vim.cmd("silent! %bwipeout! | only | edit a.txt | vsplit b.txt | wincmd p")
    end
    local function close() vim.api.nvim_feedkeys(vim.keycode("<leader>d"), "x", false) end
    local function listed(name) return vim.fn.buflisted(vim.fn.bufnr(name)) end
    split()
    close()
    table.insert(seen, "split: " .. wins() .. " a.txt listed=" .. listed("a.txt"))
    local confirm = vim.fn.confirm
    for answer, label in ipairs({ "no", "yes" }) do
      split()
      vim.api.nvim_buf_set_lines(0, 0, -1, false, { "changed" })
      local asked = "none"
      vim.fn.confirm = function(msg)
        asked = msg:gsub("%d+", "N")
        return answer
      end
      close()
      vim.fn.confirm = confirm
      table.insert(seen, ("modified %s: %s a.txt listed=%d asked=%s"):format(label, wins(),
        listed("a.txt"), asked))
    end
    vim.cmd("silent! %bwipeout! | only | edit a.txt")
    close()
    table.insert(seen, ("last: %s name=%q listed=%d a.txt listed=%d"):format(wins(),
      vim.api.nvim_buf_get_name(0), listed("%"), listed("a.txt")))
    vim.fn.writefile(seen, "removed")
    EOF
    timeout 60 nvim -i NONE -u $initLua --headless -c 'luafile bufremove.lua' -c 'qa!' </dev/null
    diff -u --label want --label got - removed <<'EOF'
    split: 2 b.txt,b.txt a.txt listed=0
    modified no: 2 a.txt,b.txt a.txt listed=1 asked=Buffer N has unsaved changes. Do you want to force delete?
    modified yes: 2 b.txt,b.txt a.txt listed=0 asked=Buffer N has unsaved changes. Do you want to force delete?
    last: 1  name="" listed=1 a.txt listed=0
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

    # tree.lua runs one case of the neo-tree sidebar and writes its lines
    # to "treed" next to the tree directory. It names that file with an
    # absolute path, because neo-tree changes the cwd in the edit case.
    # Each case runs in an nvim of its own. The sidebar draws its entries
    # after Neotree returns, so each case waits until the tree lists f.txt.
    # The tree of nvim . leaves sub closed, so the dir case waits for f.md
    # instead.
    #
    # Each window line holds the filetype, the width, the column, and
    # miniindentscope_disable of a window, in the order of the columns.
    # The entries line names each entry below the root, and the entry
    # under the cursor. The dash case presses - in the tree and reads the
    # explorer as dash.lua does. The global map opens the cwd there, so
    # only the map of the tree opens the selected entry.
    #
    # The illuminate case puts the cursor on the f of f.txt, which f.md
    # also holds. neo-tree draws the tree again after Neotree focus, and
    # vim-illuminate drops the references when the buffer changes before
    # its timer runs. So the case tries more than once, and refs=0 holds
    # only when vim-illuminate skips the tree. The write case saves a
    # session with the tree open. The read case restores the session in a
    # new nvim and names the buffer of each window. The window lines skip
    # floating windows, so the dir case also names the filetype of the
    # current window and whether a mini.files explorer is open.
    #
    # The edit case runs :edit sub in the file window, as a user does after
    # startup. netrw defines its FileExplorer autocmds after init.lua, and
    # nvim runs the -c commands before VimEnter. So the case runs tree.lua
    # from a callback that a VimEnter autocmd schedules. The tree then
    # opens to the left of the file window, and netrw does not open. The
    # dashopen case presses - in the tree and opens the file under the
    # cursor from the explorer. The file opens in the file window, and nvim
    # stays open until the case quits, so the VimLeavePre line comes last.
    #
    # The buffers case opens a terminal and shows the buffers source of
    # neo-tree, which lists the terminal under a TERMINALS header. The id
    # of the terminal node is its term:// name, which is not a path. The
    # case presses - on that node, and the map of the tree falls back to
    # the root of the tree. The close case quits the file window with the
    # tree open. neo-tree then closes the tree, so nvim exits before the
    # case writes its alive line, and only the VimLeavePre line reaches
    # treed.
    mkdir -p tree/sub
    touch tree/sub/f.txt tree/.hidden tree/f.md
    cat >tree.lua <<'EOF'
    local case = vim.env.CASE
    local cwd = vim.fn.getcwd()
    local out = vim.fs.dirname(cwd) .. "/treed"
    local seen = {}
    local function rel(p) return (p:gsub(vim.pesc(cwd), "<cwd>")) end
    local function wins()
      local t = {}
      for _, w in ipairs(vim.api.nvim_tabpage_list_wins(0)) do
        if vim.api.nvim_win_get_config(w).relative == "" then table.insert(t, w) end
      end
      table.sort(t, function(a, b) return vim.fn.win_screenpos(a)[2] < vim.fn.win_screenpos(b)[2] end)
      return t
    end
    local function tree()
      for _, w in ipairs(wins()) do
        if vim.bo[vim.api.nvim_win_get_buf(w)].filetype == "neo-tree" then return w end
      end
    end
    local function names(w)
      local t = {}
      for _, l in ipairs(vim.api.nvim_buf_get_lines(vim.api.nvim_win_get_buf(w), 1, -1, false)) do
        table.insert(t, l:match("(%S+)%s*$") or "")
      end
      return table.concat(t, ",")
    end
    local function shown(name)
      return vim.wait(5000, function()
        local w = tree()
        return w ~= nil and names(w):find(name or "f.txt", 1, true) ~= nil
      end, 20)
    end
    local function cursor_name(w)
      local b = vim.api.nvim_win_get_buf(w)
      local l = vim.api.nvim_buf_get_lines(b, vim.api.nvim_win_get_cursor(w)[1] - 1, -1, false)[1]
      return l:match("(%S+)%s*$")
    end
    local function count() return tree() and 1 or 0 end

    if case == "window" then
      vim.cmd("Neotree show")
      shown()
      for _, w in ipairs(wins()) do
        local b = vim.api.nvim_win_get_buf(w)
        table.insert(seen, ("%s %d %d %s"):format(vim.bo[b].filetype, vim.api.nvim_win_get_width(w),
          vim.fn.win_screenpos(w)[2], tostring(vim.b[b].miniindentscope_disable)))
      end
      table.insert(seen, "entries=" .. names(tree()) .. " cursor=" .. cursor_name(tree()))
    elseif case == "toggle" then
      vim.api.nvim_feedkeys(vim.keycode("<leader>E"), "x", false)
      shown()
      table.insert(seen, "trees=" .. count() .. " ft=" .. vim.bo.filetype)
      vim.api.nvim_feedkeys(vim.keycode("<leader>E"), "x", false)
      vim.wait(2000, function() return tree() == nil end, 20)
      table.insert(seen, "trees=" .. count() .. " ft=" .. vim.bo.filetype)
    elseif case == "dash" then
      vim.cmd("Neotree show")
      shown()
      vim.cmd("Neotree focus")
      local selected = cursor_name(tree())
      local ok, err = pcall(vim.cmd, "normal -")
      local st = MiniFiles.get_explorer_state()
      local branch, focus, entry = "nil", "nil", "nil"
      if st then
        branch = table.concat(vim.tbl_map(rel, st.branch), ",")
        focus = rel(st.branch[st.depth_focus])
        local e = MiniFiles.get_fs_entry()
        entry = e and e.name or "nil"
      end
      table.insert(seen, ("selected=%s ok=%s err=%s ft=%s branch=%s focus=%s entry=%s"):format(
        selected, tostring(ok), tostring(err), vim.bo.filetype, branch, focus, entry))
    elseif case == "illuminate" then
      vim.cmd("Neotree show")
      shown()
      vim.cmd("Neotree focus")
      local w = tree()
      local b = vim.api.nvim_win_get_buf(w)
      local refs = require("illuminate.reference")
      for _ = 1, 10 do
        for i, l in ipairs(vim.api.nvim_buf_get_lines(b, 0, -1, false)) do
          local col = l:find("f%.txt")
          if col then vim.api.nvim_win_set_cursor(w, { i, col - 1 }) end
        end
        require("illuminate.engine").refresh_references(b, w)
        if vim.wait(300, function() return #refs.buf_get_references(b) > 0 end, 20) then break end
      end
      table.insert(seen, "word=" .. vim.fn.expand("<cword>") .. " refs=" .. #refs.buf_get_references(b))
    elseif case == "write" then
      vim.cmd("Neotree show")
      shown()
      MiniSessions.write("tree")
      local n = 0
      for _, l in ipairs(vim.fn.readfile(vim.fn.stdpath("data") .. "/session/tree")) do
        if l:find("neo-tree", 1, true) then n = n + 1 end
      end
      table.insert(seen, "trees=" .. count() .. " session-lines=" .. n)
    elseif case == "read" then
      MiniSessions.read("tree")
      for _, w in ipairs(wins()) do
        table.insert(seen, "buffer=" .. rel(vim.api.nvim_buf_get_name(vim.api.nvim_win_get_buf(w))))
      end
    elseif case == "dir" then
      shown("f.md")
      for _, w in ipairs(wins()) do
        local b = vim.api.nvim_win_get_buf(w)
        table.insert(seen, ("ft=%s col=%d"):format(vim.bo[b].filetype, vim.fn.win_screenpos(w)[2]))
      end
      table.insert(seen, "cur=" .. vim.bo.filetype .. " explorer=" .. tostring(MiniFiles.get_explorer_state() ~= nil))
    elseif case == "edit" then
      vim.cmd("edit sub")
      shown()
      for _, w in ipairs(wins()) do
        local b = vim.api.nvim_win_get_buf(w)
        table.insert(seen, ("ft=%s col=%d"):format(vim.bo[b].filetype, vim.fn.win_screenpos(w)[2]))
      end
      table.insert(seen, "cur=" .. vim.bo.filetype)
    elseif case == "dashopen" then
      vim.cmd("Neotree show")
      shown()
      vim.api.nvim_create_autocmd("VimLeavePre", {
        callback = function() vim.fn.writefile({ "dashopen: left" }, out, "a") end,
      })
      vim.cmd("Neotree focus")
      pcall(vim.cmd, "normal -")
      local ok, err = pcall(MiniFiles.go_in, { close_on_file = true })
      vim.wait(500, function() return false end, 50)
      for _, w in ipairs(wins()) do
        local b = vim.api.nvim_win_get_buf(w)
        table.insert(seen, ("%s %d %d %s"):format(vim.bo[b].filetype, vim.api.nvim_win_get_width(w),
          vim.fn.win_screenpos(w)[2], tostring(vim.b[b].miniindentscope_disable)))
      end
      table.insert(seen, ("ok=%s err=%s cur=%s"):format(tostring(ok), tostring(err), rel(vim.api.nvim_buf_get_name(0))))
    elseif case == "buffers" then
      vim.cmd("terminal")
      vim.cmd("edit sub/f.txt")
      vim.cmd("Neotree buffers show")
      vim.wait(5000, function()
        local w = tree()
        if not w then return false end
        for _, l in ipairs(vim.api.nvim_buf_get_lines(vim.api.nvim_win_get_buf(w), 0, -1, false)) do
          if l:find("TERMINALS", 1, true) then return true end
        end
        return false
      end, 20)
      vim.cmd("Neotree buffers focus")
      local state = require("neo-tree.sources.manager").get_state("buffers")
      local node = nil
      vim.wait(5000, function()
        local w = tree()
        if not (w and state.tree) then return false end
        for i = 1, vim.api.nvim_buf_line_count(vim.api.nvim_win_get_buf(w)) do
          vim.api.nvim_win_set_cursor(w, { i, 0 })
          local n = state.tree:get_node()
          if n and n:get_id():find("^term://") then
            node = n
            return true
          end
        end
        return false
      end, 50)
      local ok, err = pcall(vim.cmd, "normal -")
      local st = MiniFiles.get_explorer_state()
      table.insert(seen, ("node=%s ok=%s err=%s ft=%s focus=%s"):format(node and node.type or "nil",
        tostring(ok), tostring(err), vim.bo.filetype, st and rel(st.branch[st.depth_focus]) or "nil"))
    elseif case == "close" then
      vim.cmd("Neotree show")
      shown()
      vim.api.nvim_create_autocmd("VimLeavePre", {
        callback = function() vim.fn.writefile({ "close: left" }, out, "a") end,
      })
      vim.cmd("quit")
      vim.wait(1500, function() return false end, 50)
      table.insert(seen, "alive ft=" .. vim.bo.filetype)
    end
    -- writefile turns a newline inside a line into a NUL byte, and diff
    -- then reports only that the files differ. So an error message with a
    -- traceback goes on one line.
    for i, l in ipairs(seen) do seen[i] = case .. ": " .. (l:gsub("\n", " ")) end
    vim.fn.writefile(seen, out, "a")
    EOF
    for c in "window sub/f.txt" "toggle sub/f.txt" "dash sub/f.txt" "illuminate sub/f.txt" \
      "write sub/f.txt" read "dir ." "edit sub/f.txt" "dashopen sub/f.txt" "buffers sub/f.txt" \
      "close sub/f.txt"; do
      set -- $c
      cmds=(-c 'luafile ../tree.lua' -c 'qa!')
      if [ "$1" = edit ]; then
        cmds=(-c 'autocmd VimEnter * ++once lua vim.schedule(function() pcall(vim.cmd, "luafile ../tree.lua") vim.cmd("qa!") end)')
      fi
      (cd tree && CASE=$1 timeout 60 nvim -i NONE -u $initLua --headless ''${2:-} "''${cmds[@]}" </dev/null >/dev/null)
    done
    diff -u --label want --label got - treed <<'EOF'
    window: neo-tree 32 1 true
    window: text 47 34 nil
    window: entries=sub,f.txt,.hidden,f.md cursor=f.txt
    toggle: trees=1 ft=neo-tree
    toggle: trees=0 ft=text
    dash: selected=f.txt ok=true err= ft=minifiles branch=<cwd>/sub,<cwd>/sub/f.txt focus=<cwd>/sub entry=f.txt
    illuminate: word=f refs=0
    write: trees=1 session-lines=0
    read: buffer=<cwd>/sub/f.txt
    dir: ft=neo-tree col=1
    dir: ft= col=34
    dir: cur=neo-tree explorer=false
    edit: ft=neo-tree col=1
    edit: ft=text col=34
    edit: cur=neo-tree
    dashopen: neo-tree 32 1 true
    dashopen: text 47 34 nil
    dashopen: ok=true err=nil cur=<cwd>/sub/f.txt
    dashopen: left
    buffers: node=terminal ok=true err= ft=minifiles focus=<cwd>
    close: left
    EOF

    touch "$out"
  ''
