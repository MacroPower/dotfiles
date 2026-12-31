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
- **`lib/run-online.nix`**: Function that builds `run-online`. Run each command of a home-manager activation step that fetches from the network as `run ${lib.getExe runOnline} <command>`, so that a switch succeeds while the network is down. Add the step to the list of the flake check `run-online` in `flake.nix`.
- **`lib/*-check.nix`**: Functions that build the flake checks. The [Flake Checks](#flake-checks) section names each check and when to run it.
- **`hosts/shared.nix`**: Nix settings shared between nix-darwin and NixOS (experimental features, GC, store optimization, flake registry).
- **`hosts/darwin/`**: Per-host metadata for macOS machines. `hosts/darwin/default.nix` has system-level nix-darwin config (Homebrew, PAM/Touch ID, user accounts).
- **`hosts/nixos/`**: NixOS system configs. Each host has its own file, which imports `default.nix`: `truenas.nix` (TrueNAS server) and `terrarium.nix` (Lima sandbox VM). `default.nix` holds the shared NixOS settings and imports `../shared.nix`, `../options.nix` (the `dotfiles.system` options), `claude-tmp.nix`, and `clones.nix`, so every NixOS host gets those modules. `terrarium.nix` also imports `lima-hardware.nix` (Lima guest settings) and `dagger-sandbox-engine.nix` (the Dagger engine of the workmux VM for sandboxed commands on macOS). The Sandboxed Dagger section of `README.md` describes that engine.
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
- The Go, golangci-lint, and Nix caches already skip finished work. To skip other work, follow `task nix:flake-check`, whose task is in `taskfiles/nix/Taskfile.yaml`. It writes a record only after a pass, under a hash of the git tree and the Nix version, and every worktree of the host reads the record. The records lie in `~/Library/Caches/dotfiles-checks` on macOS and in `~/.cache/dotfiles-checks` on Linux. To run a check again on sources that passed, pass `--force` to its task, such as `task nix:flake-check --force`.
- To evaluate single hosts, run `task nix:hosts -- <host>...`, or `task nix:hosts` for every host. It evaluates the hosts one after another, so it needs less memory than `task nix:flake-check`. It prints the name and the drvPath of each host, and marks each host whose drvPath differs from the merge base with `master`. Name another base with `--base <rev>`. It records the drvPath of each host under the same key as `task nix:flake-check`, so a second run on an equal tree prints the result at once.
- List each new Go module in `taskfiles/go/Taskfile.yaml` and each new Python test file in `taskfiles/py/Taskfile.yaml`. `task check` fails on a module or a test file that the lists leave out.

The commit hook runs `task check:staged`, which runs `task check` on a copy of the staged tree. `scripts/staged-tree.sh` makes the copy, which is not a git repository, and passes the hash of the tree in `STAGED_TREE`.

`dagger.toml` installs the Dagger modules of the repository. Dagger loads each module from its committed bindings. After every edit of a hand-written Go file of a module, even an edit of only a comment or an import, run `task dagger:generate` and commit the result. The bindings of the module, and of each module that depends on it, hold its doc comments and line numbers, so such an edit can make them stale. `task dagger:update VERSION=<tag>` changes every pin of the Dagger version except the `dagger` flake input.

## Flake Checks

`task check` evaluates each of these flake checks but builds only `sops-format`. After you change or bump something that the entry of a check names, build that check on a Linux system:

```bash
nix build --no-link '.#checks.<system>.<name>'
```

After a bump that can break several checks, such as one of nixpkgs, run `task nix:checks` on a Linux system. It builds every check of the `checks` output for that system, which also holds the host configurations of the system. A check whose build fails does not stop the builds of the others. An evaluation error in any check stops the task before it builds anything, so fix the error and run the task again.

The header comment of `lib/<name>-check.nix` says what the check tests and lists each case in which it fails. Read it when a check fails. When you add a check, write its failure cases in that header. Then add one line with its name and its triggers to this list, which is in alphabetical order:

- **`aven-link`**: `pkgs/aven-link.nix`, `scripts/aven-link.sh`, `tmux-popup-run`, `avenLink`, or the mouse bindings of `home/tmux.nix`, tmux, or aven.
- **`aven-prime`**: The `claude-aven-prime` hook of `home/claude.nix`, or aven.
- **`btrix`**: `home/btrix.nix`.
- **`ca-bundle`**: The link of `/etc/ssl/cert.pem` in `hosts/nixos/default.nix`.
- **`cf-wrapper`**: `home/cloudflare.nix`, the Cloudflare secrets of `home/secrets.nix`, the workmux config, or nixpkgs.
- **`claude-check-in`**: The `claude-check-in` hooks or the `claude-check-in` script of `home/claude.nix`.
- **`claude-command-stdin`**: `CLAUDE_ENV_FILE` in `home/claude.nix`, or Claude Code.
- **`claude-effort`**: `modelSettings` or `autoCompactWindow` in `home/claude.nix`, or Claude Code.
- **`claude-powerline-color`**: The `context` segment, the `weekly` segment, or `autoCompactWindow` in `home/claude.nix`, or claude-powerline.
- **`claude-sandbox-pin`**: The `claude` wrapper of `home/claude.nix`.
- **`claude-tmux-images`**: The `tmux` shim of `home/claude.nix`, `allow-passthrough` in `home/tmux.nix`, Claude Code, or tmux.
- **`delta-hyperlinks`**: `programs.delta` in `home/git.nix`, `pkgs/workmux-delta-no-hyperlinks.patch`, the `PATH` of the workmux wrapper in `home/claude.nix`, delta, or workmux.
- **`devbox-git`**: The `devbox` wrapper of `home/tools.nix`, `pkgs/devbox-path-prefix.patch`, `programs.git.package` in `home/git.nix`, or devbox.
- **`lix-eval-cache`**: `NIX_CONFIG` in `home/claude.nix`, or Lix.
- **`mcp-host-proxy`**: A `hostProxy` entry or its proxy in `home/claude.nix`, or the port rules of the Lima defaults in `home/virtualization.nix`.
- **`neovim-headless`**: The Neovim config in `home/neovim.nix` or `configs/nvim/init.lua`. The file of the check is `lib/neovim-check.nix`.
- **`photo-cli`**: `home/photo-cli.nix` or `pkgs/photo-cli.nix`.
- **`playwright-chromium`**: `programs.nix-ld` of a NixOS host, `chromiumLibraries` in `pkgs/playwright-cli.nix`, or nixpkgs.
- **`run-online`**: `lib/run-online.nix`, which also holds the tests of the check, or an activation step that fetches from the network.
- **`sops-format`**: `.sops.yaml` or `taskfiles/secrets/Taskfile.yaml`. `task nix:lint` builds the check, and the check exists on every system.
- **`terrarium-loopback`**: The nftables tables of `hosts/nixos/terrarium.nix`.
- **`tmux-k9s-copy`**: The mouse bindings of `home/tmux.nix`, or the mouse setting of `home/k9s.nix`.
- **`tmux-obsidian-task`**: `tmuxObsidianTask` in `home/tmux.nix`, or fd.
- **`workmux-status`**: The `workmux-status` hooks or the `workmux-status` script of `home/claude.nix`, or workmux.
- **`yt-dlp`**: `home/yt-dlp.nix`, `configs/yt-dlp/config`, the audio commands of `configs/claude/skills/web-archive/references/yt-dlp.md`, the imports or the web-archive skill of `home/claude.nix`, or yt-dlp.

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

- **Skills**: `configs/claude/skills/<name>/` (each skill is a directory with `SKILL.md` plus assets). Claude Code prompts before the Skill tool loads a skill whose `SKILL.md` sets `allowed-tools` or another field outside the safe set of the Skill tool, such as `hooks` or `shell`. hook-router denies that prompt to an unattended agent, such as an `aven-worker` agent. So each skill that `commitSkills` in `home/claude.nix` names and that the model can load, such as `commit`, must have a `Skill(<name>)` entry in `dotfiles.claude.permissions.allow` when it sets such a field. A new skill that covers committing belongs in `commitSkills`. An assertion in `home/claude.nix` fails the evaluation of a host that lacks the entry.
- **Agents**: `configs/claude/agents/<name>.md`.
- **Settings, hooks, slash commands, status line, MCP servers, env**: defined in `home/claude.nix` (the home-manager module that generates `settings.json` and writes files into `~/.claude/`).
- **Global instructions (`~/.claude/CLAUDE.md`)**: also rendered by `home/claude.nix`.
- **Host-specific instructions**: `dotfiles.claude.hostContext` in the host's file under `hosts/`. `home/claude.nix` appends it to that host's `~/.claude/CLAUDE.md` as the `## Host Environment` section. Put guidance that holds on only one host there, so that the other hosts do not render it.
- **Clone directory**: `cloneRoot` in `home/claude.nix`. Agents clone other repositories into `/tmp/git` on a Linux host and into `~/Library/Caches/git-clones` on a Darwin host. In a skill, send agents to the directory that their instructions name, never to a fixed path.
- **Temporary directory**: `claudeTmpDir` in `home/claude.nix`. Claude Code keeps the scratchpad and the other temporary files of each session in `/tmp/claude-<uid>` on a Linux host and in `~/Library/Caches/claude-tmp/claude-<uid>` on a Darwin host. In a skill, name the scratchpad of the session, never a fixed path.
- **Repos directory**: `dotfiles.reposDir` in `home/options.nix`, which defaults to `~/Documents/repos`. A host sets its own path in its file under `hosts/`, and the terrarium VM sets the macOS path that its mount uses. The macOS hosts share one terrarium image. So each macOS host that enables `dotfiles.claude.lima` must set the path that `hosts/nixos/terrarium.nix` sets, and `lib/mkDarwin.nix` fails the evaluation of a macOS host whose path differs. In a skill, write `@reposDir@` for the path, never a fixed path, and set that skill's `source` in `home/claude.nix` to `pkgs.replaceVars` of its `SKILL.md`, as `wm-spawn` does. `replaceVars` renders one file, so use this only for a skill whose only file is `SKILL.md`. In a program of a skill, read the path from the `DOTFILES_REPOS_DIR` variable, which `home/claude.nix` sets in the `env` of the Claude Code settings, as `aven-ultra close` does.
- **Archives directory**: `dotfiles.archivesDir` in `home/options.nix`, which defaults to `~/Documents/archives`. btrix, yt-dlp, and the web-archive skill save each capture there. The terrarium VM sets the macOS path that its mount uses, and `lib/mkDarwin.nix` fails the evaluation of a macOS host that enables `dotfiles.claude.lima` with another path. In a skill, read the path from the `DOTFILES_ARCHIVES_DIR` variable, which `home/claude.nix` sets, and never write a fixed path.

Permission rules, hook-router command rules, and fetch rules steer model behavior, such as pointing Claude at an MCP tool or prompting before a remote write. They are not a security boundary. The sandbox provides security by limiting access to credentials and the filesystem. Write and review these rules for the behavior they produce, and never add a rule or keep a prompt only to close an escape path.

After editing, run `task switch` to re-link. Never edit files under `~/.claude/` directly. The next `home-manager` activation overwrites them.
