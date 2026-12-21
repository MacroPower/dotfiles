{ config, pkgs, ... }:

let
  base00 = "#${config.lib.stylix.colors.base00}";
  inherit (import ../lib/nerdfonts.nix) icons;

  # smart-splits.nvim 3.0.0 ships no multiplexer backends, and nixpkgs
  # does not package this one. The backend sets the tmux pane option
  # @pane-is-vim, which the C-hjkl bindings in tmux.nix read.
  smart-splits-backend-tmux = pkgs.vimUtils.buildVimPlugin {
    pname = "smart-splits-backend-tmux";
    version = "0-unstable-2026-10-02";
    src = pkgs.fetchFromGitHub {
      owner = "smart-splits-nvim";
      repo = "backend-tmux";
      rev = "9e9e6aa9b3eb7a8d3896a993611622ac97abff52";
      hash = "sha256-RcJdM6wFHZOEOK+cXVIT10anktqGgIilPmojFpdY+4g=";
    };
    dependencies = [ pkgs.vimPlugins.smart-splits-nvim ];
  };

  # The main branch of multicursor.nvim, which nixpkgs ships, drives its
  # cursors from Lua. On Neovim 0.13 with this config, the first key after
  # v or V moves only the main cursor. The native branch drives the
  # cursors of Neovim 0.13 itself and does not have that fault. Go back to
  # the nixpkgs package after main takes the native branch.
  multicursor-nvim-native = pkgs.vimPlugins.multicursor-nvim.overrideAttrs (old: rec {
    version = "0-unstable-2026-11-04";
    name = "vimplugin-${old.pname}-${version}";
    src = pkgs.fetchFromGitHub {
      owner = "jake-stewart";
      repo = "multicursor.nvim";
      rev = "0d23a6e49cc2bd43566015147b12e204552dc705";
      hash = "sha256-z3R9hwK+q5PQXd194Sd+oxqrTjMVCmEZAv7Gv2BAhFg=";
    };
  });
in
{
  programs.neovim = {
    enable = true;
    viAlias = true;
    vimAlias = true;
    vimdiffAlias = true;

    extraPackages = with pkgs; [
      ripgrep
      fd
      cookie

      # LSP servers
      gopls
      nixd
      lua-language-server
      bash-language-server
      pyright
      yaml-language-server
      vscode-langservers-extracted # jsonls, html, css, eslint
      taplo
      marksman
      dockerfile-language-server
      tofu-ls

      # Formatters / linters used by conform.nvim and nvim-lint
      stylua
      nixfmt
      shfmt
      shellcheck
      statix
      deadnix
      yamllint
      prettierd
      opentofu
      ruff
      gotools
      gofumpt

      # Mermaid / diagram rendering
      imagemagick
      mermaid-cli
    ];

    extraLuaPackages = ps: [ ps.magick ];

    plugins = with pkgs.vimPlugins; [
      # Loaded first so MiniIcons.mock_nvim_web_devicons() registers
      # the package.preload shim before telescope requires it,
      # and so mini.notify provides vim.notify before noice loads.
      {
        plugin = mini-nvim;
        type = "lua";
        config = ''
          require("mini.pairs").setup({})
          require("mini.ai").setup({})
          require("mini.icons").setup({})
          MiniIcons.mock_nvim_web_devicons()
          require("mini.notify").setup({})
          require("mini.surround").setup({})
          require("mini.move").setup({})
          -- mini.move yanks the moved text into register z. yanky records
          -- yanks in its history and copies the history into the numbered
          -- registers, so ignore TextYankPost while a move runs.
          for _, name in ipairs({ "move_line", "move_selection" }) do
            local move = MiniMove[name]
            MiniMove[name] = function(...)
              local saved = vim.o.eventignore
              vim.opt.eventignore:append("TextYankPost")
              local ok, err = pcall(move, ...)
              vim.o.eventignore = saved
              assert(ok, err)
            end
          end
          require("mini.indentscope").setup({
            symbol = "│",
            options = { try_as_border = true },
            draw = { animation = require("mini.indentscope").gen_animation.none() },
          })
          -- mini.nvim 0.18 passes the `float` of vim.diagnostic.config() to
          -- vim.diagnostic.jump, and Neovim 0.13 warns about that option.
          -- With `float = false`, the jump.on_jump of that config opens the
          -- float instead.
          require("mini.bracketed").setup({
            diagnostic = { options = { float = false } },
          })
          require("mini.tabline").setup({})
          require("mini.splitjoin").setup({})
          -- :bdelete closes every window that shows the buffer. MiniBufremove
          -- shows another buffer in each of those windows instead, so the
          -- layout stays.
          require("mini.bufremove").setup({})
          vim.keymap.set("n", "<leader>d", function() MiniBufremove.delete() end,
            { desc = "close buffer, keep window" })

          local hi = require("mini.hipatterns")
          hi.setup({
            highlighters = {
              hex_color = hi.gen_highlighter.hex_color({ style = "inline" }),
            },
          })
          require("mini.sessions").setup({ autoread = false, autowrite = true })
          -- With blank in sessionoptions, :mksession saves the windows of
          -- nofile buffers, such as the neo-tree sidebar. The session then
          -- restores each of them as an empty file buffer.
          vim.opt.sessionoptions:remove("blank")

          local starter = require("mini.starter")
          -- The query keys of the starter leave out the dash, so that -
          -- opens the file tree from the starter.
          starter.setup({
            evaluate_single = true,
            query_updaters = "abcdefghijklmnopqrstuvwxyz0123456789_.",
            items = {
              starter.sections.recent_files(5, true),
              starter.sections.sessions(5, true),
              starter.sections.builtin_actions(),
            },
            content_hooks = {
              starter.gen_hook.adding_bullet(),
              starter.gen_hook.aligning("center", "center"),
            },
            header = function()
              local out = vim.fn.system({ "cookie", "-s", "-cow", "random" })
              return (out:gsub("%s+$", ""))
            end,
            footer = "",
          })

          require("mini.snippets").setup({
            snippets = {
              require("mini.snippets").gen_loader.from_lang(),
            },
          })

          vim.keymap.set("n", "<leader>qs", function() MiniSessions.read() end,
            { desc = "restore session" })
          vim.keymap.set("n", "<leader>ql", function()
            MiniSessions.read(MiniSessions.get_latest())
          end, { desc = "restore last session" })

          require("mini.jump2d").setup({
            mappings = { start_jumping = "s" },
          })

          require("mini.diff").setup({})
          vim.keymap.set("n", "<leader>gn", "]h", { desc = "next hunk", remap = true })
          vim.keymap.set("n", "<leader>gp", "[h", { desc = "prev hunk", remap = true })
          local function hunk_at_cursor(action)
            local line = vim.api.nvim_win_get_cursor(0)[1]
            require("mini.diff").do_hunks(0, action, { line_start = line, line_end = line })
          end
          vim.keymap.set("n", "<leader>gS", function() hunk_at_cursor("apply") end,
            { desc = "stage hunk" })
          vim.keymap.set("n", "<leader>gR", function() hunk_at_cursor("reset") end,
            { desc = "reset hunk" })
          vim.keymap.set("n", "<leader>gP", function()
            require("mini.diff").toggle_overlay()
          end, { desc = "toggle hunk overlay" })

          require("mini.git").setup({})
          vim.keymap.set("n", "<leader>gs", "<cmd>Git<cr>",            { desc = "status" })
          vim.keymap.set("n", "<leader>gb", "<cmd>Git blame -- %<cr>", { desc = "blame" })

          vim.api.nvim_create_autocmd("FileType", {
            pattern = { "help", "lazy", "mason", "notify", "Trouble", "trouble", "neo-tree", "starter", "TelescopePrompt" },
            callback = function() vim.b.miniindentscope_disable = true end,
          })
        '';
      }

      # Appearance
      {
        plugin = onedark-nvim;
        type = "lua";
        config = ''
          require("onedark").setup({
            style = "dark",
            colors = { bg0 = "${base00}" },
            highlights = {
              NormalFloat = { bg = "${base00}" },
              FloatBorder = { bg = "${base00}" },
              -- onedark gives the current tab no colors, so it takes the grey of
              -- the tabline fill and renders dimmer than the hidden tabs.
              MiniTablineCurrent = { fg = "$fg", bg = "${base00}", fmt = "bold" },
              MiniTablineModifiedCurrent = { fg = "$orange", bg = "${base00}", fmt = "bold,italic" },
            },
          })
          require("onedark").load()
        '';
      }
      {
        plugin = lualine-nvim;
        type = "lua";
        config = ''
          require("lualine").setup({
            options = { theme = "onedark", icons_enabled = true },
          })
        '';
      }

      # Navigation
      plenary-nvim
      telescope-fzf-native-nvim
      {
        plugin = telescope-nvim;
        type = "lua";
        config = ''
          local builtin = require("telescope.builtin")
          require("telescope").setup({})
          pcall(require("telescope").load_extension, "fzf")
          vim.keymap.set("n", "<leader>p", builtin.find_files, { desc = "files" })
          vim.keymap.set("n", "<leader>f", builtin.live_grep, { desc = "ripgrep" })
          vim.keymap.set("n", "<leader>b", builtin.buffers, { desc = "buffers" })
          vim.keymap.set("n", "<leader>r", builtin.resume, { desc = "resume picker" })
        '';
      }
      # With the default hijack_netrw_behavior, open_default, nvim . and
      # :e <dir> open the tree in its sidebar. neo-tree disables netrw with
      # autocmd! FileExplorer *, but init.lua runs before netrwPlugin.vim
      # defines that group, so the command does not find it. The VimEnter
      # autocmd removes the group after netrw has defined it.
      {
        plugin = neo-tree-nvim;
        type = "lua";
        config = ''
          vim.api.nvim_create_autocmd("VimEnter", { once = true, command = "silent! autocmd! FileExplorer *" })
          -- l and Right expand a closed directory, move into an open one,
          -- and open a file. h and Left use close_node, which closes an
          -- open directory and otherwise closes the parent and moves the
          -- cursor to it. The open command of neo-tree closes an open
          -- directory, so l moves to its first entry instead. The tree
          -- maps no space key, because neo-tree maps it to toggle_node,
          -- which runs in place of a leader key typed after timeoutlen.
          local function enter(state)
            local node = state.tree:get_node()
            if node.type == "directory" and node:is_expanded() then
              local first = node:get_child_ids()[1]
              if first then require("neo-tree.ui.renderer").focus_node(state, first) end
            else
              state.commands.open(state)
            end
          end
          require("neo-tree").setup({
            close_if_last_window = true,
            window = {
              width = 32,
              mappings = {
                ["-"] = "close_window",
                ["l"] = enter,
                ["<Right>"] = enter,
                ["h"] = "close_node",
                ["<Left>"] = "close_node",
                ["<space>"] = "none",
              },
            },
            filesystem = {
              follow_current_file = { enabled = true },
              use_libuv_file_watcher = true,
              filtered_items = { hide_dotfiles = false },
            },
          })
          vim.keymap.set("n", "<leader>E", "<cmd>Neotree toggle<cr>", { desc = "file tree" })
          -- - closes the tree of any source when one is open in the tab,
          -- and otherwise opens the filesystem tree at its root in the
          -- left sidebar and enters it, with the cursor on the file of the
          -- buffer. Inside the tree, the map of the tree closes it.
          --
          -- The map reveals the file only when it exists under the root of
          -- the tree. For any other buffer, such as a help page, a
          -- terminal, or a file outside the cwd, it passes reveal false, so
          -- that follow_current_file does not reveal it either. For a path
          -- outside the root, neo-tree 3.42 asks whether to change the cwd,
          -- draws the tree twice at once, and both draws fail.
          vim.keymap.set("n", "-", function()
            local manager = require("neo-tree.sources.manager")
            for _, w in ipairs(vim.api.nvim_tabpage_list_wins(0)) do
              if vim.bo[vim.api.nvim_win_get_buf(w)].filetype == "neo-tree" then
                manager.close_all()
                return
              end
            end
            local path = vim.api.nvim_buf_get_name(0)
            local state = manager.get_state("filesystem")
            local root = state.path or manager.get_cwd(state)
            local reveal = vim.uv.fs_stat(path) ~= nil
              and require("neo-tree.utils").is_subpath(root, path)
            require("neo-tree.command").execute({
              action = "focus",
              source = "filesystem",
              position = "left",
              reveal = reveal,
            })
          end, { desc = "toggle file tree" })
        '';
      }
      smart-splits-backend-tmux
      {
        plugin = smart-splits-nvim;
        type = "lua";
        config = ''
          require("smart-splits").setup({
            mux = { backend = "smart-splits-backend-tmux" },
            move = { at_edge = "stop" },
            resize = { amount = 3 },
            swap = { move_cursor = true },
            ignored_buftypes = { "nofile", "quickfix", "prompt" },
            ignored_filetypes = { "TelescopePrompt", "trouble", "Trouble" },
          })

          local ss = require("smart-splits")
          for _, m in ipairs({ "n", "t" }) do
            vim.keymap.set(m, "<c-h>", ss.move_cursor_left,  { desc = "window left" })
            vim.keymap.set(m, "<c-j>", ss.move_cursor_down,  { desc = "window down" })
            vim.keymap.set(m, "<c-k>", ss.move_cursor_up,    { desc = "window up" })
            vim.keymap.set(m, "<c-l>", ss.move_cursor_right, { desc = "window right" })
          end

          vim.keymap.set("n", "<c-s-h>", ss.resize_left,  { desc = "resize left" })
          vim.keymap.set("n", "<c-s-j>", ss.resize_down,  { desc = "resize down" })
          vim.keymap.set("n", "<c-s-k>", ss.resize_up,    { desc = "resize up" })
          vim.keymap.set("n", "<c-s-l>", ss.resize_right, { desc = "resize right" })
        '';
      }
      {
        plugin = yanky-nvim;
        type = "lua";
        config = ''
          require("yanky").setup({
            ring = { storage = "shada" },
            highlight = { on_put = true, on_yank = true },
          })
          pcall(require("telescope").load_extension, "yank_history")

          -- The y mapping of yanky saves the cursor, and the next
          -- TextYankPost puts the cursor back there. A cancelled yank does
          -- not fire TextYankPost, and Neovim does not fire TextYankPost
          -- for a yank to the black hole register. In both cases the saved
          -- cursor outlives the yank, and the next delete moves the cursor
          -- there before it removes the text. So drop the saved cursor when
          -- Neovim waits for the next command. SafeState does not fire
          -- while an operator is pending or a mapping runs, so a textobject
          -- of mini.ai or of treesitter, which leaves Operator-pending mode
          -- for Visual mode, keeps the saved cursor for its yank. A search
          -- motion waits for input in Command-line mode before the yank
          -- runs, so the callback skips a SafeState in that mode.
          local preserve = require("yanky.preserve_cursor")
          vim.api.nvim_create_autocmd("SafeState", {
            group = vim.api.nvim_create_augroup("YankyDropSavedCursor", { clear = true }),
            callback = function()
              if vim.fn.mode() ~= "c" then
                preserve.state = {}
              end
            end,
          })
          -- A macro or a :normal command runs its keys without a wait for
          -- input, so SafeState does not fire between the yank and the
          -- delete. The y mapping always starts the y operator, so the
          -- TextYankPost of any other operator drops the saved cursor
          -- before yanky restores it. The default Y in Normal mode and in
          -- Visual mode also starts the y operator, but without yanky, and
          -- so does zy. So the Normal-mode Y mapping goes through yanky to
          -- save the cursor afresh. The mappings of Visual-mode Y and of
          -- zy drop the saved cursor before the built-in command runs. The
          -- ex command :yank also yanks without yanky. Every yank of the y
          -- mapping runs in Operator-pending mode or comes from Visual
          -- mode, and a :yank does neither. So the TextYankPost of a :yank
          -- also drops the saved cursor. A yank by :normal! skips the
          -- mappings and runs the y operator without yanky, and it keeps
          -- the saved cursor. So in a macro or a :normal command, a yank
          -- by :normal! after a cancelled yank or a yank to the black hole
          -- register still moves the cursor to where that earlier yank
          -- started.
          local yanky = require("yanky")
          local on_yank = yanky.on_yank
          yanky.on_yank = function(...)
            local event = vim.v.event
            local pending = vim.fn.mode(1):sub(1, 2) == "no"
            if event.operator ~= "y" or not (event.visual or pending) then
              preserve.state = {}
            end
            return on_yank(...)
          end

          vim.keymap.set({ "n", "x" }, "y", "<Plug>(YankyYank)",      { desc = "yank" })
          vim.keymap.set("n", "Y", "<Plug>(YankyYank)$", { remap = true, desc = "yank to end of line" })
          vim.keymap.set("x", "Y", function()
            preserve.state = {}
            return "Y"
          end, { expr = true, desc = "yank lines" })
          vim.keymap.set({ "n", "x" }, "zy", function()
            preserve.state = {}
            return "zy"
          end, { expr = true, desc = "yank without trailing spaces" })
          vim.keymap.set({ "n", "x" }, "p", "<Plug>(YankyPutAfter)",  { desc = "put after" })
          vim.keymap.set({ "n", "x" }, "P", "<Plug>(YankyPutBefore)", { desc = "put before" })
          -- ]p / [p are yanky's documented defaults; avoids clobbering <c-p>/<c-n>
          -- which blink and built-in keyword completion both use.
          vim.keymap.set("n", "]p", "<Plug>(YankyCycleForward)",  { desc = "cycle yank forward" })
          vim.keymap.set("n", "[p", "<Plug>(YankyCycleBackward)", { desc = "cycle yank backward" })
          vim.keymap.set("n", "<leader>sy", "<cmd>Telescope yank_history<cr>", { desc = "yank history" })
        '';
      }
      {
        plugin = harpoon2;
        type = "lua";
        config = ''
          local harpoon = require("harpoon")
          harpoon:setup({})
          vim.keymap.set("n", "<leader>ha", function() harpoon:list():add() end, { desc = "harpoon add" })
          vim.keymap.set("n", "<leader>he", function() harpoon.ui:toggle_quick_menu(harpoon:list()) end, { desc = "harpoon menu" })
          vim.keymap.set("n", "<leader>1", function() harpoon:list():select(1) end, { desc = "harpoon 1" })
          vim.keymap.set("n", "<leader>2", function() harpoon:list():select(2) end, { desc = "harpoon 2" })
          vim.keymap.set("n", "<leader>3", function() harpoon:list():select(3) end, { desc = "harpoon 3" })
          vim.keymap.set("n", "<leader>4", function() harpoon:list():select(4) end, { desc = "harpoon 4" })
        '';
      }
      {
        plugin = grug-far-nvim;
        type = "lua";
        config = ''
          require("grug-far").setup({})
          vim.keymap.set("n", "<leader>sr", function() require("grug-far").open() end, { desc = "find/replace" })
          vim.keymap.set("n", "<leader>sw", function()
            require("grug-far").open({ prefills = { search = vim.fn.expand("<cword>") } })
          end, { desc = "find/replace word" })
          vim.keymap.set("v", "<leader>sr", function()
            require("grug-far").with_visual_selection()
          end, { desc = "find/replace selection" })
          vim.keymap.set("n", "<leader>sf", function()
            require("grug-far").open({ prefills = { paths = vim.fn.expand("%") } })
          end, { desc = "find/replace in file" })
        '';
      }
      # Git
      {
        plugin = diffview-nvim;
        type = "lua";
        config = ''
          require("diffview").setup({})
          vim.keymap.set("n", "<leader>gv", "<cmd>DiffviewOpen<cr>", { desc = "diffview" })
          vim.keymap.set("n", "<leader>gV", "<cmd>DiffviewClose<cr>", { desc = "diffview close" })
          vim.keymap.set("n", "<leader>gh", "<cmd>DiffviewFileHistory %<cr>", { desc = "file history" })
          vim.keymap.set("n", "<leader>gH", "<cmd>DiffviewFileHistory<cr>", { desc = "branch history" })
        '';
      }
      {
        plugin = conflict-marker-vim;
        type = "lua";
        config = ''
          vim.keymap.set("n", "<leader>gx", function()
            local hits = vim.fn.systemlist({ "git", "grep", "-nE", "^<<<<<<< " })
            if vim.v.shell_error ~= 0 or #hits == 0 then
              vim.notify("no conflict markers found", vim.log.levels.INFO)
              return
            end
            local items = {}
            for _, line in ipairs(hits) do
              local f, n, t = line:match("^([^:]+):(%d+):(.*)$")
              if f then
                table.insert(items, { filename = f, lnum = tonumber(n), text = t })
              end
            end
            vim.fn.setqflist({}, " ", { title = "Git conflicts", items = items })
            vim.cmd("copen")
          end, { desc = "list conflicts" })
        '';
      }

      # Editing
      vim-repeat
      vim-sleuth
      # Disable treesitter/lsp/illuminate/etc. on files >5 MiB so opening
      # minified JSON or large generated artifacts doesn't hang nvim.
      # matchparen is intentionally omitted from `features` -- upstream
      # leaves it disabled session-wide once tripped, which breaks `%` for
      # normal files in the same session.
      {
        plugin = bigfile-nvim;
        type = "lua";
        config = ''
          require("bigfile").setup({
            filesize = 5,
            features = {
              "indent_blankline",
              "illuminate",
              "lsp",
              "treesitter",
              "syntax",
              "vimopts",
              "filetype",
              {
                name = "mini_indentscope",
                opts = { defer = true },
                disable = function(buf)
                  vim.b[buf].miniindentscope_disable = true
                end,
              },
            },
          })
        '';
      }
      {
        plugin = vim-illuminate;
        type = "lua";
        config = ''
          require("illuminate").configure({
            providers = { "lsp", "treesitter", "regex" },
            delay = 100,
            filetypes_denylist = {
              "neo-tree", "starter", "TelescopePrompt", "trouble", "Trouble",
              "lazy", "mason", "notify", "help",
            },
            under_cursor = false,
          })
        '';
      }
      {
        plugin = multicursor-nvim-native;
        type = "lua";
        config = ''
          local mc = require("multicursor-nvim")
          mc.setup()

          -- VSCode-style single-chord bindings for high-frequency actions
          vim.keymap.set({ "n", "x" }, "<C-n>",      function() mc.matchAddCursor(1) end,  { desc = "match add next" })
          vim.keymap.set({ "n", "x" }, "<C-S-n>",    function() mc.matchAddCursor(-1) end, { desc = "match add prev" })
          vim.keymap.set({ "n", "x" }, "<M-n>",      mc.matchAllAddCursors,                { desc = "match all" })
          vim.keymap.set({ "n", "x" }, "<C-A-Up>",   function() mc.lineAddCursor(-1) end,  { desc = "add cursor up" })
          vim.keymap.set({ "n", "x" }, "<C-A-Down>", function() mc.lineAddCursor(1) end,   { desc = "add cursor down" })
          vim.keymap.set({ "n", "x" }, "<C-S-Up>",   function() mc.lineSkipCursor(-1) end, { desc = "skip cursor up" })
          vim.keymap.set({ "n", "x" }, "<C-S-Down>", function() mc.lineSkipCursor(1) end,  { desc = "skip cursor down" })

          -- Niche actions remain on leader
          vim.keymap.set({ "n", "x" }, "<leader>ms", function() mc.matchSkipCursor(1) end,   { desc = "match skip next" })
          vim.keymap.set({ "n", "x" }, "<leader>mS", function() mc.matchSkipCursor(-1) end,  { desc = "match skip prev" })
          vim.keymap.set("n",          "<leader>ma", mc.alignCursors,                        { desc = "align cursors" })
          vim.keymap.set("x",          "<leader>mt", function() mc.transposeCursors(1) end,  { desc = "transpose >" })
          vim.keymap.set("x",          "<leader>mT", function() mc.transposeCursors(-1) end, { desc = "transpose <" })
          vim.keymap.set("n",          "<leader>mr", mc.restoreCursors,                      { desc = "restore cursors" })

          -- VSCode-style alt+click adds a cursor at the click position
          vim.keymap.set("n", "<M-LeftMouse>",   mc.handleMouse)
          vim.keymap.set("n", "<M-LeftDrag>",    mc.handleMouseDrag)
          vim.keymap.set("n", "<M-LeftRelease>", mc.handleMouseRelease)

          vim.keymap.set({ "n", "x" }, "<C-q>", mc.toggleCursor, { desc = "toggle cursor" })

          mc.addKeymapLayer(function(layerSet)
            layerSet({ "n", "x" }, "<left>",  mc.prevCursor)
            layerSet({ "n", "x" }, "<right>", mc.nextCursor)
            layerSet({ "n", "x" }, "<leader>x", mc.deleteCursor)
            layerSet("n", "<esc>", function()
              if not mc.cursorsEnabled() then
                mc.enableCursors()
              else
                mc.clearCursors()
              end
            end)
          end)
        '';
      }

      # Learning -- which-key auto-discovers `desc` from vim.keymap.set;
      # we only need to declare the <leader>g group label here.
      {
        plugin = which-key-nvim;
        type = "lua";
        config = ''
          local wk = require("which-key")
          wk.setup({ preset = "modern", delay = 500 })
          wk.add({
            { "<leader>g", group = "git",             icon = { icon = "${icons.git} ",      color = "orange" } },
            { "<leader>t", group = "treesitter",      icon = { icon = "${icons.tree} ",     color = "green"  } },
            { "<leader>c", group = "code",            icon = { icon = "${icons.code} ",     color = "orange" } },
            { "<leader>r", group = "refactor/resume", icon = { icon = "${icons.refresh} ",  color = "cyan"   } },
            { "<leader>s", group = "search/symbols",  icon = { icon = "${icons.search} ",   color = "green"  } },
            { "<leader>x", group = "trouble",         icon = { icon = "${icons.fileTree} ", color = "red"    } },
            { "<leader>q", group = "session",         icon = { icon = "${icons.save} ",     color = "azure"  } },
            { "<leader>n", group = "noice",           icon = { icon = "${icons.fire} ",     color = "orange" } },
            { "<leader>h", group = "harpoon",         icon = { icon = "${icons.harpoon} ",  color = "cyan"   } },
            { "<leader>m", group = "multicursor",     icon = { icon = "${icons.cursor} ",   color = "yellow" } },
          })
        '';
      }

      # Markdown rendering
      {
        plugin = render-markdown-nvim;
        type = "lua";
        config = ''
          require("render-markdown").setup({})
        '';
      }
      {
        plugin = image-nvim;
        type = "lua";
        config = ''
          -- processor = "magick_rock" pairs with extraLuaPackages = [ ps.magick ]
          -- on programs.neovim; switching back to magick_cli means dropping the
          -- rock from that list.

          -- The kitty backend writes to stdout, and its setup aborts init.lua
          -- when stdout is a file. So the config skips image.nvim when no UI
          -- is attached, such as under nvim --headless.
          if #vim.api.nvim_list_uis() > 0 then
            require("image").setup({
              backend = "kitty",
              processor = "magick_rock",
              integrations = {
                markdown = { enabled = false },
                neorg    = { enabled = false },
              },
              max_height_window_percentage = math.huge,
              max_width_window_percentage  = math.huge,
              window_overlap_clear_enabled = true,
              window_overlap_clear_ft_ignore = {
                "cmp_menu", "cmp_docs", "snacks_notif", "scrollview", "scrollview_sign",
              },
            })
          end
        '';
      }
      {
        plugin = diagram-nvim;
        type = "lua";
        config = ''
          -- diagram.nvim renders through image.nvim, which the config sets up
          -- only when a UI is attached.
          if #vim.api.nvim_list_uis() > 0 then
            require("diagram").setup({
              integrations = {
                require("diagram.integrations.markdown"),
              },
              renderer_options = {
                mermaid = {
                  background = "transparent",
                  theme      = "dark",
                  scale      = 2,
                },
              },
            })
          end
        '';
      }

      # Treesitter (replaces vim-polyglot). main-branch nvim-treesitter no longer
      # exposes nvim-treesitter.configs; highlight/indent are wired up directly
      # against vim.treesitter, and textobjects has its own setup call.
      {
        plugin = nvim-treesitter-context;
        type = "lua";
        config = ''
          require("treesitter-context").setup({ max_lines = 3 })
        '';
      }
      {
        plugin = nvim-treesitter.withAllGrammars;
        type = "lua";
        config = ''
          vim.api.nvim_create_autocmd("FileType", {
            callback = function(args)
              local lang = vim.treesitter.language.get_lang(vim.bo[args.buf].filetype)
              if not lang or not pcall(vim.treesitter.start, args.buf, lang) then
                return
              end
              vim.bo[args.buf].indentexpr = "v:lua.require'nvim-treesitter'.indentexpr()"
            end,
          })
        '';
      }
      {
        plugin = nvim-treesitter-textobjects;
        type = "lua";
        config = ''
          require("nvim-treesitter-textobjects").setup({
            select = { lookahead = true },
            move = { set_jumps = true },
          })

          local select = require("nvim-treesitter-textobjects.select")
          local move = require("nvim-treesitter-textobjects.move")

          local function sel(query)
            return function() select.select_textobject(query, "textobjects") end
          end

          for _, mode in ipairs({ "x", "o" }) do
            vim.keymap.set(mode, "af", sel("@function.outer"), { desc = "function outer" })
            vim.keymap.set(mode, "if", sel("@function.inner"), { desc = "function inner" })
            vim.keymap.set(mode, "ac", sel("@class.outer"), { desc = "class outer" })
            vim.keymap.set(mode, "ic", sel("@class.inner"), { desc = "class inner" })
            vim.keymap.set(mode, "aa", sel("@parameter.outer"), { desc = "parameter outer" })
            vim.keymap.set(mode, "ia", sel("@parameter.inner"), { desc = "parameter inner" })
          end

          vim.keymap.set("n", "]f", function() move.goto_next_start("@function.outer", "textobjects") end, { desc = "next function" })
          vim.keymap.set("n", "]a", function() move.goto_next_start("@parameter.inner", "textobjects") end, { desc = "next parameter" })
          vim.keymap.set("n", "[f", function() move.goto_previous_start("@function.outer", "textobjects") end, { desc = "prev function" })
          vim.keymap.set("n", "[a", function() move.goto_previous_start("@parameter.inner", "textobjects") end, { desc = "prev parameter" })
        '';
      }

      {
        plugin = nvim-ts-autotag;
        type = "lua";
        config = ''require("nvim-ts-autotag").setup({})'';
      }

      # Folding driven by treesitter (with indent fallback). Fold options live
      # in init.lua so they're set at startup before any buffer opens.
      promise-async
      {
        plugin = nvim-ufo;
        type = "lua";
        config = ''
          require("ufo").setup({
            provider_selector = function(bufnr, filetype, buftype)
              return { "treesitter", "indent" }
            end,
          })
          vim.keymap.set("n", "zR", require("ufo").openAllFolds,  { desc = "open all folds" })
          vim.keymap.set("n", "zM", require("ufo").closeAllFolds, { desc = "close all folds" })
        '';
      }

      # Snippets (loaded before blink-cmp so the source has data;
      # mini.snippets is set up in the mini-nvim block at the top).
      friendly-snippets

      # Completion (must come before lspconfig so capabilities are available)
      {
        plugin = blink-cmp;
        type = "lua";
        config = ''
          require("blink.cmp").setup({
            keymap = { preset = "default" },
            completion = {
              documentation = { auto_show = true, auto_show_delay_ms = 200 },
              ghost_text = { enabled = true },
            },
            signature = { enabled = true },
            snippets = { preset = "mini_snippets" },
            sources = {
              default = { "lazydev", "lsp", "path", "snippets", "buffer" },
              providers = {
                lazydev = {
                  name = "LazyDev",
                  module = "lazydev.integrations.blink",
                  score_offset = 100,
                },
              },
            },
          })
        '';
      }

      # JSON/YAML schemas (loaded before lspconfig so it can require("schemastore"))
      SchemaStore-nvim

      # LSP
      {
        plugin = fidget-nvim;
        type = "lua";
        config = ''require("fidget").setup({})'';
      }
      {
        plugin = lazydev-nvim;
        type = "lua";
        config = ''
          require("lazydev").setup({
            library = {
              { path = "''${3rd}/luv/library", words = { "vim%.uv" } },
            },
          })
        '';
      }
      {
        plugin = nvim-lspconfig;
        type = "lua";
        config = ''
          -- Neovim has no built-in filetype for OpenTofu's .tofu extension.
          vim.filetype.add({ extension = { tofu = "terraform" } })

          vim.diagnostic.config({
            virtual_text = { prefix = "●" },
            severity_sort = true,
            float = { border = "rounded", source = true },
            -- Every diagnostic jump opens the float. Neovim 0.13 warns
            -- when a call to vim.diagnostic.jump passes `float`.
            jump = {
              on_jump = function(_, bufnr)
                vim.diagnostic.open_float({ bufnr = bufnr, scope = "cursor", focus = false })
              end,
            },
          })

          vim.api.nvim_create_autocmd("LspAttach", {
            callback = function(ev)
              local tb = require("telescope.builtin")
              local map = function(mode, lhs, rhs, desc)
                vim.keymap.set(mode, lhs, rhs, { buffer = ev.buf, desc = desc })
              end
              map("n", "gd", tb.lsp_definitions, "definition")
              map("n", "gD", vim.lsp.buf.declaration, "declaration")
              map("n", "gr", tb.lsp_references, "references")
              map("n", "gi", tb.lsp_implementations, "implementation")
              map("n", "gy", tb.lsp_type_definitions, "type definition")
              map("n", "K", vim.lsp.buf.hover, "hover")
              map("n", "<leader>rn", vim.lsp.buf.rename, "rename")
              map({ "n", "v" }, "<leader>ca", vim.lsp.buf.code_action, "code action")
              map("n", "<leader>e", vim.diagnostic.open_float, "diagnostic float")
              map("n", "<leader>ss", tb.lsp_document_symbols, "document symbols")
              map("n", "<leader>sS", tb.lsp_dynamic_workspace_symbols, "workspace symbols")
              map("n", "[d", function() vim.diagnostic.jump({ count = -1 }) end, "prev diagnostic")
              map("n", "]d", function() vim.diagnostic.jump({ count = 1 }) end, "next diagnostic")
            end,
          })

          vim.lsp.config("*", {
            capabilities = require("blink.cmp").get_lsp_capabilities(),
          })

          local servers = {
            gopls = {},
            nixd = {},
            bashls = {},
            pyright = {},
            taplo = {},
            marksman = {},
            dockerls = {},
            tofu_ls = { filetypes = { "terraform", "terraform-vars" } },
            tflint = {},
            lua_ls = {
              settings = {
                Lua = {
                  workspace = { checkThirdParty = false },
                  telemetry = { enable = false },
                },
              },
            },
            yamlls = {
              settings = {
                yaml = {
                  schemaStore = { enable = false, url = "" },
                  schemas = require("schemastore").yaml.schemas(),
                  validate = true,
                  format = { enable = true },
                },
              },
            },
            jsonls = {
              settings = {
                json = {
                  schemas = require("schemastore").json.schemas(),
                  validate = { enable = true },
                },
              },
            },
          }
          for name, cfg in pairs(servers) do
            vim.lsp.config(name, cfg)
          end
          vim.lsp.enable(vim.tbl_keys(servers))
        '';
      }

      # Linting (LSP-adjacent diagnostics from external linters)
      {
        plugin = nvim-lint;
        type = "lua";
        config = ''
          require("lint").linters_by_ft = {
            sh = { "shellcheck" },
            bash = { "shellcheck" },
            nix = { "statix", "deadnix" },
            yaml = { "yamllint" },
          }
          vim.api.nvim_create_autocmd({ "BufWritePost", "BufReadPost", "InsertLeave" }, {
            callback = function() require("lint").try_lint() end,
          })
        '';
      }

      # Diagnostics / quickfix list
      {
        plugin = trouble-nvim;
        type = "lua";
        config = ''
          require("trouble").setup({})
          vim.keymap.set("n", "<leader>xx", "<cmd>Trouble diagnostics toggle<cr>", { desc = "diagnostics" })
          vim.keymap.set("n", "<leader>xX", "<cmd>Trouble diagnostics toggle filter.buf=0<cr>", { desc = "buffer diagnostics" })
          vim.keymap.set("n", "<leader>xs", "<cmd>Trouble symbols toggle focus=false<cr>", { desc = "symbols" })
          vim.keymap.set("n", "<leader>xl", "<cmd>Trouble lsp toggle focus=false win.position=right<cr>", { desc = "LSP refs/defs" })
          vim.keymap.set("n", "<leader>xL", "<cmd>Trouble loclist toggle<cr>", { desc = "location list" })
          vim.keymap.set("n", "<leader>xQ", "<cmd>Trouble qflist toggle<cr>", { desc = "quickfix list" })
        '';
      }

      # TODO/FIXME/HACK highlights and search (loaded after trouble for :TodoTrouble)
      {
        plugin = todo-comments-nvim;
        type = "lua";
        config = ''
          local todo = require("todo-comments")
          todo.setup({})
          vim.keymap.set("n", "]t", function() todo.jump_next() end, { desc = "next todo" })
          vim.keymap.set("n", "[t", function() todo.jump_prev() end, { desc = "prev todo" })
          vim.keymap.set("n", "<leader>st", "<cmd>TodoTelescope<cr>", { desc = "todos" })
          vim.keymap.set("n", "<leader>xt", "<cmd>TodoTrouble<cr>", { desc = "todos (trouble)" })
        '';
      }

      # UI: cmdline, messages, popupmenu, LSP routing (depends on nui;
      # vim.notify is provided by mini.notify, set up in the mini-nvim block).
      nui-nvim
      {
        plugin = noice-nvim;
        type = "lua";
        config = ''
          require("noice").setup({
            lsp = {
              override = {
                ["vim.lsp.util.convert_input_to_markdown_lines"] = true,
                ["vim.lsp.util.stylize_markdown"] = true,
                ["cmp.entry.get_documentation"] = true,
              },
            },
            presets = {
              bottom_search = true,
              command_palette = true,
              long_message_to_split = true,
              lsp_doc_border = true,
            },
          })
          vim.keymap.set("n", "<leader>nl", "<cmd>NoiceLast<cr>", { desc = "last message" })
          vim.keymap.set("n", "<leader>nh", "<cmd>NoiceHistory<cr>", { desc = "message history" })
          vim.keymap.set("n", "<leader>nd", "<cmd>NoiceDismiss<cr>", { desc = "dismiss messages" })
        '';
      }

      # Formatting
      {
        plugin = conform-nvim;
        type = "lua";
        config = ''
          require("conform").setup({
            formatters_by_ft = {
              lua = { "stylua" },
              nix = { "nixfmt" },
              go = { "goimports", "gofumpt" },
              sh = { "shfmt" },
              bash = { "shfmt" },
              json = { "prettierd" },
              jsonc = { "prettierd" },
              yaml = { "prettierd" },
              markdown = { "prettierd" },
              html = { "prettierd" },
              css = { "prettierd" },
              scss = { "prettierd" },
              javascript = { "prettierd" },
              javascriptreact = { "prettierd" },
              typescript = { "prettierd" },
              typescriptreact = { "prettierd" },
              vue = { "prettierd" },
              svelte = { "prettierd" },
              terraform = { "tofu_fmt" },
              ["terraform-vars"] = { "tofu_fmt" },
              python = { "ruff_format" },
            },
            format_on_save = {
              timeout_ms = 1000,
              lsp_format = "fallback",
            },
          })
          vim.keymap.set({ "n", "v" }, "<leader>F", function()
            require("conform").format({ async = true, lsp_format = "fallback" })
          end, { desc = "format" })
        '';
      }
    ];

    initLua = builtins.readFile ../configs/nvim/init.lua;
  };

  # Cheat sheet shown in the tmux hints pane when nvim is the active command
  # (tmux-hints.sh reads ~/.config/hints/$cmd.txt).
  xdg.configFile."hints/nvim.txt".source = ../configs/hints/nvim.txt;
}
