# CLAUDE.md

## Overview

Declarative system configuration using **nix-darwin** + **home-manager**, managed as a Nix flake. macOS hosts use [Lix](https://lix.systems/) (a Nix implementation) as the package manager. Configures system packages, Homebrew casks and brews, shell (fish), dev tools, and app settings across macOS and NixOS hosts. We also support a generic "Linux" host that is used for e2e testing via Dagger.

## Key Commands

```bash
# Update all flake inputs
task update

# Run the local checks (lint, tests, and evaluation of every host)
task check

# Run every check, which adds the checks that need Dagger
task check:all

# Format all files
task format

# Apply config via task (auto-detects platform)
task switch
```

## Architecture

- **`flake.nix`**: Entry point. Declares inputs, flake-parts scaffolding, and host configurations. For each host configuration, `flake.nix` imports a host file under `hosts/` and passes the attrset that the file holds to a builder from `lib/`. Some host files, such as `hosts/linux/container.nix`, hold a function that returns the attrset, and `flake.nix` calls that function with arguments such as `system`.
- **`lib/`**: Builder functions (`mkDarwin`, `mkHome`, `mkNixOS`) and shared config (overlays, home-manager modules). `lib/default.nix` is the entry point, and each builder lives in its own file. Each builder takes by name the attributes of the attrset that `flake.nix` passes to it. Every builder takes `homeModule`. `mkDarwin` also takes attributes such as `hostname` and `darwinModule`, and `mkNixOS` also takes attributes such as `hostModule`. In the file of each builder, the second argument list names every attribute that the builder takes from that attrset.
- **`lib/stylix.nix`**: Shared stylix theme config (base16 scheme, fonts, cursor) that `mkDarwin`, `mkHome`, and `mkNixOS` import. `home/stylix.nix` turns off the stylix targets of tools that set their own theme.
- **`lib/neovim-check.nix`**: Function that builds the flake check `neovim-headless`, which `flake.nix` adds on Linux systems from the terrarium config. `task check` does not build it, so after you change the Neovim config, run `nix build --no-link '.#checks.<system>.neovim-headless'`. The check fails in each of these cases:
  - A run of nvim with no UI attached loads the kitty backend of image.nvim or loads diagram.nvim, or prints to stdout or stderr.
  - The TUI does not load both the kitty backend and diagram.nvim, or init.lua stops before the last plugin block.
  - Alt with h, j, k, or l does not move the current line in Normal mode or the selection in Visual mode, or a move by one of these keys changes register `"1`.
  - A move that raises an error leaves `eventignore` changed or hides the error.
  - After the moves, a yank to register `z` leaves the cursor on another line or makes a later delete jump there.
  - With the cursor on the last line of a buffer taller than the window, the window shows fewer than `scrolloff` rows below the cursor.
  - A delete, `x`, `Y` in Normal mode or in Visual mode, `zy`, or `:yank` moves the cursor to where an earlier yank started. The earlier yank is a cancelled yank, a yank that `:normal` leaves incomplete, or a yank to the black hole register. The check types the keys one group at a time. It also runs the yank and the delete in a single `:normal` command, and in the recording and the replay of a macro. It does not test a yank by `:normal!`, which still moves the cursor there in a macro or a `:normal` command.
  - A yank with a motion by line, a search motion, or a textobject of mini.ai or of treesitter moves the cursor away from where the yank started. A `y` in Visual mode does the same.
  - With a multicursor.nvim cursor on each of three lines, the first motion in Visual mode moves only some of the cursors. A later `d` or `x` does not act at every cursor.
  - `<leader>ti` does not run `:Inspect` at the cursor in Normal mode, or does not pass the lines of a Visual selection to `:Inspect` as its range.
  - The tabline does not show one tab for each listed buffer, or marks another tab than the current buffer as current. It shows a tab for the buffer of the starter, of neo-tree, or of Telescope. The keys `[b`, `]b`, `[B`, and `]B` do not move to the previous, the next, the first, and the last tab.
  - The current tab does not take the colors of the Normal group, or the current tab with unsaved changes does not take its background.
  - In one window of a split, `<leader>d` does not unlist the buffer of the window, or the tab page does not keep both windows. On a modified buffer, the key does not ask to confirm, the answer No does not keep the buffer, or the answer Yes does not close it and keep both windows. On the last listed buffer, the window does not remain open with an empty listed buffer.
  - The neo-tree sidebar does not open 32 columns wide at the left edge with mini.indentscope off, or does not list dotfiles and put the cursor on the current file. `<leader>E` does not open and close it. vim-illuminate finds references in the tree. A session saved with the tree open restores a window for the tree.
  - `nvim .` does not open the tree to the left of an empty window. `:e <dir>` in a file window opens netrw instead of the tree. Quitting the last file window does not also close the tree and exit.
  - With no tree open, `-` raises an error or a neo-tree error, or does not focus one filesystem tree at the cwd at the left edge. For a file on disk, the cursor of that tree is not on the file. The check also opens a file missing from disk, a file outside the cwd, a terminal, a buffer with no name, a `nofile` buffer whose name is not a path, and the starter. For each of them, the cursor is not on the root. For the file outside the cwd, the key asks a question or changes the cwd.
  - `-` does not close a filesystem tree or a buffers tree that is open, from the file window or from inside the tree.
  - In the tree, `l` and Right do not open a closed directory, move into an open one, or open a file in the file window. `h` and Left do not close an open directory, or move from a file to its closed parent. The tree maps the space key, which then runs in place of a slow leader key.
- **`lib/run-online.nix`**: Function that builds `run-online`, which runs each command of a home-manager activation step that fetches from the network. When the command fails and `http://github.com` does not answer, `run-online` prints a warning and exits 0. A switch that runs the activation while DNS is down then still succeeds, such as a terrarium switch that restarts CoreDNS. Run each new network step through `run ${lib.getExe runOnline} <command>`, and add the step to the list of the flake check `run-online`. `task check` does not build that check, so after you change `run-online` or a network step, run `nix build --no-link '.#checks.<system>.run-online'` on a Linux system. The check fails when `run-online` fails its tests, or when a listed step of terrarium does not run its command through `run-online`.
- **`lib/terrarium-loopback-check.nix`**: Function that builds the flake check `terrarium-loopback`, which `flake.nix` adds on Linux systems. The `terrarium-loopback` nftables table of `hosts/nixos/terrarium.nix` sends each TCP connection of a non-root process to a loopback address straight to the server. So the terrarium daemon does not redirect that connection to Envoy. The check loads the nftables tables of terrarium into a network namespace. In place of the boot-time table of the daemon, it loads a copy of the NAT chain of the daemon. Then it runs `lib/terrarium-loopback-probe.py` in the namespace. `task check` does not build the check, so after you change the nftables tables of terrarium, run `nix build --no-link '.#checks.<system>.terrarium-loopback'`. The check fails in each of these cases:
  - A TCP connection to a closed port of a loopback address opens instead of failing with `connection refused`.
  - A TCP connection to a server on a loopback address reaches another server, such as Envoy.
  - A TCP connection to port 53 of CoreDNS does not go to the DNS proxy of the daemon.
  - A TCP connection to an address of the VM outside loopback does not go to Envoy.
- **`lib/tmux-k9s-copy-check.nix`**: Function that builds the flake check `tmux-k9s-copy`, which `flake.nix` adds on Linux systems. k9s turns on mouse reporting, so tmux hands each drag in a k9s pane to k9s by default. The `MouseDrag1Pane` binding of `home/tmux.nix` starts a copy-mode selection there instead. The check runs `lib/tmux-k9s-copy-probe.py`, which drives k9s with the k9s settings of a Mac in a tmux server that loads the tmux.conf of terrarium. `task check` does not build the check, so after you change the mouse bindings of `home/tmux.nix` or the mouse setting of `home/k9s.nix`, run `nix build --no-link '.#checks.<system>.tmux-k9s-copy'`. The check fails in each of these cases:
  - k9s does not turn on mouse reporting.
  - A click on a row and the k9s copy key `c` do not write the name of that row to the outer terminal as OSC 52.
  - A drag across a row in k9s does not start a copy-mode selection, or the release does not write the text of the row to the outer terminal as OSC 52. The check drags in k9s started by its nix wrapper, and in k9s started by the wrapped binary, which tmux names `.k9s-wrapped` as it does on macOS.
  - A click on a row after a drag in k9s does not select the row.
  - A paste into the k9s filter prompt does not filter the table.
  - A drag in another app that reports the mouse starts copy mode instead of reaching the app.
  - A drag in an app without mouse reporting does not start copy mode, or writes input to the app.
- **`lib/mcp-host-proxy-check.nix`**: Function that builds the flake check `mcp-host-proxy`, which `flake.nix` adds on Linux systems. It reads the home configurations of terrarium and of every Mac, because every Mac runs the same terrarium image. Its evaluation fails when the `github`, `gmail`, or `cloudflare` MCP server of terrarium does not reach a proxy that a launchd agent of each Mac runs, even on a Mac that leaves the bundle of the server off. It also fails when no agent of a Mac restarts that proxy after sops-nix writes new secrets, or when a Mac that runs a gmail proxy does not install `gmail-mcp-login`. The Lima defaults of each Mac must also ignore the port of each host proxy socket of terrarium with a rule for a port range, or the evaluation fails. The `hostProxy` entry of a server in `home/claude.nix` configures that path.
- **`lib/claude-sandbox-pin-check.nix`**: Function that builds the flake check `claude-sandbox-pin`, which `flake.nix` adds on Linux systems. The `claude` wrapper of `home/claude.nix` passes `--settings` with `sandbox.enabled` and `sandbox.autoAllowBashIfSandboxed`. So the `.claude/settings.local.json` of a checkout, which macOS and terrarium share, cannot turn the sandbox of either host on or off. `task check` does not build the check, so after you change the wrapper, run `nix build --no-link '.#checks.<system>.claude-sandbox-pin'`. The check fails in each of these cases:
  - The wrapper of a Mac does not pin the values of the user settings of that Mac. The evaluation of the check fails.
  - The `DOTFILES_CLAUDE_UNSANDBOXED` branch of the wrapper of a Mac does not pass the same pin with the sandbox off. The evaluation of the check fails.
  - A run of the wrapper of terrarium with no arguments does not end its command line with a `--settings` that holds the pin.
  - A run of the wrapper of terrarium with a `--settings` of the caller does not end its command line with that flag.
- **`lib/cf-wrapper-check.nix`**: Function that builds the flake check `cf-wrapper`, which `flake.nix` adds on Linux systems. `home/cloudflare.nix` installs `cf`, the Cloudflare CLI, on the Macs only. Its wrapper reads the write token and the account ID from sops for each command. `task check` does not build the check, so after you change `home/cloudflare.nix`, the Cloudflare secrets of `home/secrets.nix`, or the workmux config, or bump nixpkgs, run `nix build --no-link '.#checks.<system>.cf-wrapper'`. The check fails in each of these cases:
  - A Mac does not install `cf`, or terrarium installs it. The evaluation of the check fails.
  - A Linux host declares the sops secret of the write token, so sops-nix writes the token to a file on that host. The evaluation of the check fails.
  - The `env_passthrough` list of workmux or the workmux wrapper of a Mac names a Cloudflare variable. That list sends each of its variables into the VM. The evaluation of the check fails.
  - The sandbox of Claude Code on a Mac does not unset a variable that the wrapper reads from sops. The evaluation of the check fails.
  - A request of `cf` does not carry the token or the account ID.
  - An API command of `cf` runs code of the current directory, which is the `cf` of its `node_modules` or its `cloudflare.config.ts`.
  - The wrapper runs `cf` although it cannot read a secret.
- **`lib/claude-effort-check.nix`**: Function that builds the flake check `claude-effort`, which `flake.nix` adds on Linux systems. In the user settings, Claude Code ignores a top-level `effortLevel` for Opus 5.5, Sonnet 5.5, and later versions. So `home/claude.nix` sets the effort level of each model in `modelSettings`. The check runs the Claude Code of terrarium with these settings and reads the output of `/effort status` and `/autocompact`. `task check` does not build the check, so after you change `modelSettings` or `autoCompactWindow`, or bump Claude Code, run `nix build --no-link '.#checks.<system>.claude-effort'`. The check fails in each of these cases:
  - The model of the `opus` or `sonnet` alias does not start at high effort, such as after a bump that moves the alias to a model without an entry in `modelSettings`.
  - `CLAUDE_CODE_EFFORT_LEVEL` does not override the level of `modelSettings`.
  - The auto-compact window of either model does not come from the settings.
- **`lib/claude-tmux-images-check.nix`**: Function that builds the flake check `claude-tmux-images`, which `flake.nix` adds on Linux systems. In the workmux VM, tmux runs on the Mac, so the wrapper of `home/claude.nix` puts a `tmux` shim on `PATH` that answers the image queries of Claude Code. The check runs `lib/claude-tmux-images-probe.py`, which sends a prompt with an image to the Claude Code of terrarium. `task check` does not build the check, so after you change the shim or `allow-passthrough` in `home/tmux.nix`, or bump Claude Code or tmux, run `nix build --no-link '.#checks.<system>.claude-tmux-images'`. The check fails in each of these cases:
  - The data of an image thumbnail does not reach the outer terminal.
  - The data reaches the outer terminal without the shim when `CLAUDE_CODE_FORCE_TERMINAL_IMAGES` is `1`. Claude Code then does not need the shim, so replace it with that variable.
- **`lib/claude-powerline-color-check.nix`**: Function that builds the flake check `claude-powerline-color`, which `flake.nix` adds on Linux systems. The `context` segment of the status line takes its critical color from `criticalThreshold` in `home/claude.nix`. Claude Code compacts a conversation 33000 tokens before it reaches `autoCompactWindow`, so the threshold must lie before that point. The `weekly` segment takes its color from the distance between the usage and an even spend, because `home/claude.nix` sets its `colorBy` to `pace`. The check renders the status line of terrarium, and it renders the `context` segment for a model with a window of 1M tokens. `task check` does not build the check, so after you change the `context` segment, the `weekly` segment, or `autoCompactWindow`, or bump claude-powerline, run `nix build --no-link '.#checks.<system>.claude-powerline-color'`. The check fails in each of these cases:
  - The `context` segment does not show the critical color 30000 tokens before the compaction.
  - The `context` segment does not show the warning color 90000 tokens before the compaction.
  - The `weekly` segment does not show its own color at 90% used when an even spend has reached 90%.
  - The `weekly` segment does not show the warning color at 30% used, or the critical color at 40% used, when an even spend has reached 20%.
- **`lib/workmux-status-check.nix`**: Function that builds the flake check `workmux-status`, which `flake.nix` adds on Linux systems. The `workmux-status` hooks of `home/claude.nix` show in the tmux window whether Claude Code is working or waits for the user. The check runs the hooks of terrarium in a tmux pane. `task check` does not build the check, so after you change these hooks or the `workmux-status` script, or bump workmux, run `nix build --no-link '.#checks.<system>.workmux-status'`. The check fails in each of these cases:
  - `UserPromptSubmit`, `Notification`, `PostToolUse`, or `PostToolUseFailure` does not have a `workmux-status` hook. The evaluation of the check fails.
  - The hook of `UserPromptSubmit` does not set a status, or the hook of `Notification` does not replace that status.
  - A tool call that succeeds or fails does not leave the window at the working status, or does not set a waiting window to that status.
- **`lib/aven-prime-check.nix`**: Function that builds the flake check `aven-prime`, which `flake.nix` adds on Linux systems. The `claude-aven-prime` hook of `home/claude.nix` prints the open aven tasks of a project when a session starts. Claude Code saves a hook output of more than 10,000 characters to a file and shows the session only a preview. So the hook cuts each section of the task list and names the command that lists every task of the section. The check runs the hook of terrarium in projects with test tasks. `task check` does not build the check, so after you change the hook or bump aven, run `nix build --no-link '.#checks.<system>.aven-prime'`. The check fails in each of these cases:
  - `SessionStart` does not have a `claude-aven-prime` hook. The evaluation of the check fails.
  - The hook prints more than 10,000 bytes for a project with many open tasks.
  - For that project, the hook does not print a task of each section, or the total of the open tasks.
  - The number of tasks that the hook reports as left out of a section is wrong, or the command that it prints does not list every task of the section.
  - The hook leaves out a task of a project with few open tasks.
  - The hook prints text outside a tracked project.
- **`lib/lix-eval-cache-check.nix`**: Function that builds the flake check `lix-eval-cache`, which `flake.nix` adds on Linux systems. Lix 2.95.4 reads a string from the flake eval cache wrong when the string refers to more than one store path, such as the text of a generated config file. A repeated `nix eval` of such a string fails with `store path ... contains illegal character ' '`. So `home/claude.nix` sets `NIX_CONFIG` to `eval-cache = false` in the env of Claude Code. `task check` does not build the check, so after you change that variable or bump Lix, run `nix build --no-link '.#checks.<system>.lix-eval-cache'`. The check fails in each of these cases:
  - The Claude Code settings of a Mac set another `NIX_CONFIG` than the ones of terrarium. The evaluation of the check fails.
  - A repeated `nix eval` of such a string with the `NIX_CONFIG` of terrarium fails or prints other text.
  - A repeated `nix eval` of such a string without that `NIX_CONFIG` succeeds. Lix then reads the cache right, so remove the variable and the check.
- **`lib/photo-cli-check.nix`**: Function that builds the flake check `photo-cli`, which `flake.nix` adds on Linux systems. The wrapper of `home/photo-cli.nix` passes `dotfiles.photo-cli.settings` to photo-cli as environment variables. The `appsettings.json` that photo-cli bundles overrides these variables, so `pkgs/photo-cli.nix` deletes the file. The check runs the wrapper, reads the output of `photo-cli settings`, and runs `photo-cli copy`, `photo-cli archive`, `photo-cli list`, and `photo-cli address` on generated photos. `task check` does not build the check, so after you change `home/photo-cli.nix` or `pkgs/photo-cli.nix`, run `nix build --no-link '.#checks.<system>.photo-cli'`. The check fails in each of these cases:
  - The date formats or the supported extensions that `home/photo-cli.nix` sets do not reach photo-cli.
  - A value that another module sets in `dotfiles.photo-cli.settings`, such as the level of a log category with a dot in its name, does not reach photo-cli.
  - A variable that the shell sets does not override the value of the wrapper.
  - The `expectedDayRange` that another module sets in `dotfiles.photo-cli.commandDefaults` does not stop `copy` or `archive` with exit code 35 when the photos span more days. A `-w` on the command line does not override that default.
  - photo-cli rejects a value that `dotfiles.photo-cli.commandDefaults.archive.albumType` accepts.
  - `dotfiles.photo-cli.commandDefaults.address.reverseGeocode` does not accept the same providers as `photo-cli address`.
  - The `hasPaidLicense` that another module sets in `dotfiles.photo-cli.commandDefaults` does not turn off the rate limit of LocationIq in `copy` or `archive`. A `-h false` on the command line does not override that default.
  - Without a path on the command line, `archive` or `list` does not use the `ArchivePath` and the `ArchiveDatabasePath` that another module sets in `dotfiles.photo-cli.settings`. The flags for these paths on the command line do not override them.
- **`lib/btrix-check.nix`**: Function that builds the flake check `btrix`, which `flake.nix` adds on Linux systems. The web-archive skill of Claude Code captures web pages with `btrix`, the wrapper of `home/btrix.nix` that runs browsertrix-crawler in Docker. The check runs the wrapper with a test `docker` that writes a small WACZ, so it does not test the image. After you change the image tag, also run `btrix page https://example.com/` from the new build on a host with Docker. `task check` does not build the check, so after you change `home/btrix.nix`, run `nix build --no-link '.#checks.<system>.btrix'`. The check fails in each of these cases:
  - terrarium does not install `btrix`. The evaluation of the check fails.
  - `btrix page` or `btrix site` does not write the WACZ to `<archivesDir>/<host>/<date>-<slug>.wacz`, does not print that path, or does not pass the URL and its scope to the crawler.
  - `btrix page` or `btrix site` runs the crawler, succeeds, or changes the earlier WACZ when a WACZ with the same date and slug exists.
  - `btrix page` succeeds although the crawler fails.
  - `btrix page` or `btrix validate` accepts a WACZ with a file that is missing or does not match its hash, or a WACZ without a WARC file.
  - `btrix validate` accepts a file that is not a ZIP archive.
- **`lib/playwright-chromium-check.nix`**: Function that builds the flake check `playwright-chromium`, which `flake.nix` adds on Linux systems. The Chromium that Playwright downloads gets its shared libraries from nix-ld on NixOS. `hosts/nixos/terrarium.nix` and `hosts/nixos/orbstack.nix` take their list from `chromiumLibraries` of `pkgs/playwright-cli.nix`, and the `playwright-cli` wrapper uses the same list. The check starts the unpatched Chromium that the Playwright of nixpkgs downloads, which can be another revision than the one of `playwright-cli`. `task check` does not build the check, so after you change `programs.nix-ld` or `chromiumLibraries`, or bump nixpkgs, run `nix build --no-link '.#checks.<system>.playwright-chromium'`. The check fails when `chrome` or `chrome-headless-shell` does not render a page with the nix-ld libraries of a `<system>` host that installs `playwright-cli`, such as `nixos-orbstack` on `aarch64-linux`.
- **`lib/docker-completion-check.nix`**: Function that builds the flake check `docker-completion`, which `flake.nix` adds on `aarch64-linux`, the system of `nixos-orbstack`. On that host, `docker` is a wrapper of `hosts/nixos/orbstack.nix` that runs nerdctl. The wrapper generates its completions from the completion files of nerdctl, so a nixpkgs bump that renames one of these files stops the build of the host. `task check` does not build the check, so after you change the wrapper or bump nixpkgs, run `nix build --no-link '.#checks.aarch64-linux.docker-completion'`. The check fails when the wrapper does not build, or when bash or fish does not complete `docker ru` to `docker run`.
- **`lib/yt-dlp-check.nix`**: Function that builds the flake check `yt-dlp`, which `flake.nix` adds on Linux systems. The web-archive skill of Claude Code saves video and audio with `yt-dlp` and the defaults of `configs/yt-dlp/config`. So `home/claude.nix` imports `home/yt-dlp.nix`, which installs both. `task check` does not build the check, so after you change `home/yt-dlp.nix`, `configs/yt-dlp/config`, or the imports or the web-archive skill of `home/claude.nix`, or bump yt-dlp, run `nix build --no-link '.#checks.<system>.yt-dlp'`. The check runs `yt-dlp` with the config of terrarium and the plugin `lib/yt-dlp-offline-plugin.py`, which replaces YouTube with a local test server. The check fails in each of these cases:
  - A host that loads the skill does not install `yt-dlp` or does not write that config. The evaluation of the check fails.
  - `yt-dlp` requests a translation of a manual subtitle track, such as `en-de-DE`, or does not request each original English track.
  - `yt-dlp` does not save the video, or does not embed the other subtitle tracks, when a subtitle track fails with HTTP 429.
- **`lib/ca-bundle-check.nix`**: Function that builds the flake check `ca-bundle`, which `flake.nix` adds on Linux systems. The OpenSSL of a uv-managed Python reads its CA certificates from `/etc/ssl/cert.pem`, so `hosts/nixos/default.nix` links that path to the CA bundle of the host. `task check` does not build the check, so after you change that link, run `nix build --no-link '.#checks.<system>.ca-bundle'`. The evaluation of the check fails when `/etc/ssl/cert.pem` of a NixOS host is not its CA bundle.
- **`lib/sops-format-check.nix`**: Function that builds the flake check `sops-format`, which `flake.nix` adds on every system. The `stores.yaml.indent` setting of `.sops.yaml` makes sops write YAML in the format of prettier, so that the commit hook accepts `secrets/dotfiles.yaml` as sops writes it. The check runs `task secrets:sync` and `task secrets:edit` with a throwaway key and fake secrets. `task nix:lint` builds the check. The check fails when either task fails, writes a wrong value, or writes a file that prettier changes.
- **`hosts/shared.nix`**: Nix settings shared between nix-darwin and NixOS (experimental features, GC, store optimization, flake registry).
- **`hosts/darwin/`**: Per-host metadata for macOS machines. `hosts/darwin/default.nix` has system-level nix-darwin config (Homebrew, PAM/Touch ID, user accounts).
- **`hosts/nixos/`**: NixOS system configs. Each host has its own file, which imports `default.nix`: `orbstack.nix` (OrbStack container), `truenas.nix` (TrueNAS server), and `terrarium.nix` (Lima sandbox VM). `default.nix` holds the shared NixOS settings and imports `../shared.nix`, `../options.nix` (the `dotfiles.system` options), `claude-tmp.nix`, and `clones.nix`, so every NixOS host gets those modules. `orbstack.nix` also imports `orbstack-hardware.nix` (OrbStack guest settings), and `terrarium.nix` also imports `lima-hardware.nix` (Lima guest settings) and `dagger-sandbox-engine.nix` (the Dagger engine of the workmux VM for sandboxed commands on macOS). The Sandboxed Dagger section of `README.md` describes that engine.
- **`hosts/nixos/claude-tmp.nix` and `hosts/nixos/clones.nix`**: `claude-tmp.nix` keeps each session directory of Claude Code under `/tmp/claude-<uid>` whole, and `clones.nix` keeps each clone under `/tmp/git` whole. `tmpfiles-check.nix` holds the function that builds a system check for `claude-tmp.nix` and for `clones.nix`. The check fails the system build when the daily cleanup of `/tmp` deletes a file under `/tmp/claude-<uid>` or under `/tmp/git`.
- **`hosts/linux/`**: Non-NixOS Linux hosts using standalone home-manager (`mkHome`). `container.nix` is the Dagger dev container config.
- **`home/`**: Home-manager modules. Each `.nix` file is a self-contained module for a tool domain, such as shell, git, editors, or Kubernetes. [Home Modules](#home-modules) covers which modules each host gets.
- **`configs/`**: Raw config files, normally symlinked into `~/.config/` via `xdg.configFile` and `home.file`.
- **`pkgs/`**: Custom Nix package derivations. The `pkg:update` task in `taskfiles/nix/Taskfile.yaml` runs each `pkgs/<name>-update.sh` script that its `SCRIPTS` variable lists. When a script fails, the task runs the remaining scripts, then exits with an error that names each script that failed. Each script updates the derivations of one upstream project. `task nix:pkg:update:check`, which `task lint` runs, fails when `SCRIPTS` and the scripts disagree, or when the tree does not hold a package file that the check requires. It also fails when a file of `pkgs/` pins a `version` and no script updates that file. For `pkgs/<name>-update.sh`, the check requires `pkgs/<name>.nix` and each file that the script names as `$DIRNAME/<file>.nix`, so name each package file in a script in that form. When you delete a package file, delete the lines of each update script that update it, and delete the script and its entry in `SCRIPTS` when the file carries the name of the script.
- **`ci/`**: Dagger module that runs the check tasks in CI. The [Checks](#checks) section describes it.
- **`toolchains/`**: Dagger modules for the work that needs a container, such as the dev containers and the vulnerability scan.
- **`devbox.json`**: The tools that the check tasks run, each at a pinned version.
- **`Taskfile.yaml`**: Task runner for common operations (`task switch` auto-detects platform and uses `nh`).

## Checks

Each check is a target of the Taskfile that runs its tools from the Devbox environment or through Nix. A local run does not need Dagger.

In CI, `.github/workflows/validate.yaml` calls the `ci` Dagger module, which runs the same targets in a container of the Devbox environment. That container comes from the `devbox` toolchain of `github.com/MacroPower/x`.

- Direnv puts the Devbox tools on `PATH`. In a shell without direnv, run a check as `devbox run -- task check`.
- Add a check as a target that `lint` or `test` depends on. CI and the commit hook then run it without another change.
- Add a tool that a check runs to `devbox.json` with a pinned version. The CI container has only those tools, Nix, and the base packages of Debian.
- Write a function of a Dagger module only for work that needs a container. `task check:ci` runs the checks that need Dagger.
- Do not give a check the `sources` key of Task. Task records the checksum of the sources before the commands run, so a killed run counts as a pass. It also keeps that checksum in the `.task` directory of the worktree, so a fresh worktree repeats the check.
- The Go, golangci-lint, and Nix caches already skip finished work. To skip other work, follow `_test:slow` in `taskfiles/py/Taskfile.yaml`. It writes a record only after a pass, under a hash of the sources, and every worktree of the host reads the record. The records lie in `~/Library/Caches/dotfiles-checks` on macOS and in `~/.cache/dotfiles-checks` on Linux. `task nix:flake-check` keeps records of the same kind under a hash of the git tree and the Nix version. To run a check again on sources that passed, pass `--force` to its task, such as `task nix:flake-check --force`.
- List each new Go module in `taskfiles/go/Taskfile.yaml` and each new Python test file in `taskfiles/py/Taskfile.yaml`. `task check` fails on a module or a test file that the lists leave out.

The commit hook runs `task check:staged`, which runs `task check` on a copy of the staged tree. `scripts/staged-tree.sh` makes the copy, which is not a git repository, and passes the hash of the tree in `STAGED_TREE`.

`dagger.toml` installs the Dagger modules of the repository. Dagger loads each module from its committed bindings, so run `task dagger:generate` after you change the signature of a function, and commit the result. `task dagger:update VERSION=<tag>` changes every pin of the Dagger version except the `dagger` flake input.

## Home Modules

The builders in `lib/` give each host `home/default.nix` and the `homeModule` of the host's file under `hosts/`. Each module of `home/` reaches a host through one of these imports:

- `home/default.nix` imports the modules that every host gets, such as `fish.nix` and `git.nix`.
- The `homeModule` of a host imports the other modules that the host needs, such as `development.nix` and `firefox.nix`.
- `lib/mkDarwin.nix` imports more modules for every macOS host, such as `kubernetes.nix` and `virtualization.nix`.
- Some modules of `home/` import other modules of `home/`. For example, `claude.nix` imports `playwright.nix`.

Import a new module in `home/default.nix` only when every host needs it.

A module that `home/default.nix` imports must not read an option of a module that only some hosts import, such as `claude.nix`. The `homeModule` of `hosts/nixos/truenas.nix` does not import any module of `home/`. So the evaluation of that host fails when a module that every host gets reads an option of a module that the host does not import. Declare an option that both modules read in `home/options.nix`. For example, `options.nix` declares `dotfiles.findExcludes`, which `fish.nix` reads on every host and `claude.nix` reads on each host that imports `claude.nix`.

`lib/mkDarwin.nix` also sets options that the modules it imports declare, such as `dotfiles.kubernetes.extraKrewPlugins`. When a builder sets an option, import the module that declares the option, either in that builder or in `home/default.nix`. The home configuration of a host whose `homeModule` leaves that module out then still evaluates.

## Code Style

- Prefer explicit configuration, such as named imports and spelled-out lists, over automatic file discovery or convention-based loading.

## Claude Code Configuration

Claude Code config lives in this repo and is symlinked into `~/.claude/` by `home/claude.nix`. When asked to edit Claude skills, agents, settings, hooks, slash commands, status line, or anything else under `~/.claude/`, edit the source in this repo, not the symlink target.

- **Skills**: `configs/claude/skills/<name>/` (each skill is a directory with `SKILL.md` plus assets). Claude Code prompts before the Skill tool loads a skill whose `SKILL.md` sets `allowed-tools` or another field outside the safe set of the Skill tool, such as `hooks` or `shell`. hook-router denies that prompt to a Workflow agent. So each skill that `commitSkills` in `home/claude.nix` names and that the model can load, such as `commit`, must have a `Skill(<name>)` entry in `dotfiles.claude.permissions.allow` when it sets such a field. A new skill that covers committing belongs in `commitSkills`. An assertion in `home/claude.nix` fails the evaluation of a host that lacks the entry.
- **Agents**: `configs/claude/agents/<name>.md`.
- **Settings, hooks, slash commands, status line, MCP servers, env**: defined in `home/claude.nix` (the home-manager module that generates `settings.json` and writes files into `~/.claude/`).
- **Global instructions (`~/.claude/CLAUDE.md`)**: also rendered by `home/claude.nix`.
- **Host-specific instructions**: `dotfiles.claude.hostContext` in the host's file under `hosts/`. `home/claude.nix` appends it to that host's `~/.claude/CLAUDE.md` as the `## Host Environment` section. Put guidance that holds on only one host there, so that the other hosts do not render it.
- **Clone directory**: `cloneRoot` in `home/claude.nix`. Agents clone other repositories into `/tmp/git` on a Linux host and into `~/Library/Caches/git-clones` on a Darwin host. In a skill, send agents to the directory that their instructions name, never to a fixed path.
- **Temporary directory**: `claudeTmpDir` in `home/claude.nix`. Claude Code keeps the scratchpad and the other temporary files of each session in `/tmp/claude-<uid>` on a Linux host and in `~/Library/Caches/claude-tmp/claude-<uid>` on a Darwin host. In a skill, name the scratchpad of the session, never a fixed path.
- **Repos directory**: `dotfiles.reposDir` in `home/options.nix`, which defaults to `~/Documents/repos`. A host sets its own path in its file under `hosts/`, and the terrarium VM sets the macOS path that its mount uses. The macOS hosts share one terrarium image. So each macOS host that enables `dotfiles.claude.lima` must set the path that `hosts/nixos/terrarium.nix` sets, and `lib/mkDarwin.nix` fails the evaluation of a macOS host whose path differs. In a skill, write `@reposDir@` for the path, never a fixed path, and set that skill's `source` in `home/claude.nix` to `pkgs.replaceVars` of its `SKILL.md`, as `wm-spawn` does. `replaceVars` renders one file, so use this only for a skill whose only file is `SKILL.md`. In a script of a skill, read the path from the `DOTFILES_REPOS_DIR` variable, which `home/claude.nix` sets in the `env` of the Claude Code settings, as `aven-ultraclose` does.
- **Archives directory**: `dotfiles.archivesDir` in `home/options.nix`, which defaults to `~/Documents/archives`. btrix, yt-dlp, and the web-archive skill save each capture there. The terrarium VM sets the macOS path that its mount uses, and `lib/mkDarwin.nix` fails the evaluation of a macOS host that enables `dotfiles.claude.lima` with another path. In a skill, read the path from the `DOTFILES_ARCHIVES_DIR` variable, which `home/claude.nix` sets, and never write a fixed path.

Permission rules, hook-router command rules, and fetch rules steer model behavior, such as pointing Claude at an MCP tool or prompting before a remote write. They are not a security boundary. The sandbox provides security by limiting access to credentials and the filesystem. Write and review these rules for the behavior they produce, and never add a rule or keep a prompt only to close an escape path.

After editing, run `task switch` to re-link. Never edit files under `~/.claude/` directly. The next `home-manager` activation overwrites them.
