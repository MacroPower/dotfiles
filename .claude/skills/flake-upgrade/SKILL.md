---
name: flake-upgrade
description: >-
  Upgrade this repo's Nix flake inputs, the packages in pkgs/, and the vendored Claude
  skills the right way -- bump the lock and the packages, then fan out parallel agents to
  read each upstream changelog, apply the fixes the bump requires (migrate off
  deprecated, renamed, and removed options), file worthwhile new features as aven tasks,
  and port upstream changes into the vendored skills before verifying that the flake
  evaluates and its checks build. Use whenever the user asks to update, upgrade, or bump
  flake inputs or flake.lock (all inputs or a specific one) or a package in pkgs/ like
  clauth or zed, asks to update or sync a vendored skill like frontend-design or
  taskfile, asks what changed upstream in an input like home-manager or stylix, or asks
  to bring the dotfiles up to date. Do not just run `nix flake update` or
  `task nix:pkg:update` on its own for these requests -- that is exactly the blind bump
  this skill exists to avoid.
---

# Flake Upgrade

Running `nix flake update` on its own moves the lock but leaves the config
behind. Deprecated options keep evaluating with warnings until they break,
renamed options fail at the worst time, and new upstream features go unnoticed.
The packages in `pkgs/` pin their own versions, so a lock bump does not move
them at all. This workflow bumps the lock and those packages, then reads what
changed upstream. It applies the fixes that the bump requires, and it files
each new feature worth adopting as an aven task. It also ports upstream changes
into the vendored skills, which otherwise document commands that the installed
tools no longer have.

The main agent spreads the expensive middle step, changelog reading, across
parallel read-only agents, so a full update remains fast. Each changed
input gets one agent, and so does each configured package that a
package-carrying input or `pkgs/` moved. The main agent applies all edits
itself, and research agents never touch the repo. So no two agents make
conflicting edits, and the main agent keeps the final judgment.

## Step 1: Preflight

Confirm that the files that Step 2 and Step 7 write are clean in git:

```bash
git status --porcelain flake.nix flake.lock pkgs configs/claude/vendored-skills.json \
  $(jq -r 'keys[] | "configs/claude/skills/" + .' configs/claude/vendored-skills.json)
```

The `jq` command prints the directory of each vendored skill. If `git status`
prints a file, stop and ask. Otherwise the diff mixes the user's pending changes
with the bump, and reverting becomes destructive. Other dirty files are fine.
Clean files also mean that HEAD is the "before" for diffing, so you do not need
a snapshot.

## Step 2: Bump

The request sets the scope. When it asks for all inputs or for the dotfiles as a
whole, bump all inputs, then the packages in `pkgs/`, and check the pins of
`pkgs/comfyui.nix`. When it names single inputs or packages, bump only those.
For a request that names only vendored skills, bump nothing and continue at
Step 7.

### Inputs

- All inputs: `nix flake update`
- Specific inputs: `nix flake update <name> [<name>...]`
- Inputs whose URL in `flake.nix` carries a `narHash=` pin need
  `task update:pinned -- <name>` instead (it rewrites the pin in `flake.nix` too).

### Packages in pkgs/

Bump the inputs first, because some update scripts build their package with the
nixpkgs of `flake.lock`.

- All packages that have an update script: `task nix:pkg:update`. It downloads
  the release files of each package that is behind, so run it in the background
  and wait for it before Step 3.
- Specific packages: `bash pkgs/<name>-update.sh` for each one.
  `pkgs/radar-update.sh` also updates `radar-desktop`. When the latest radar
  release does not hold the desktop archive, the script prints a warning and
  uses the newest release that holds it. Name `radar-desktop` in the Step 9
  report then, because it remains behind upstream.

Read the whole output. Each script prints the current and the latest version of
its package, and some print work that they leave to you. For example,
`pkgs/clauth-update.sh` writes a placeholder `cargoHash`. Run the build of
Step 8 for that package now, and replace the placeholder with the hash that the
build reports.

When a script fails, the task runs the remaining scripts. Then it exits with an
error, and its last lines name each script that failed. For each of them, fix the
cause that the script prints, then run `bash pkgs/<name>-update.sh --force`.
Pass `--force` because a script can fail after it wrote the new version, and
without the flag it then reports the package as up to date.

`pkgs/playwright-cli-update.sh` also fails when a local edit of its skill files
conflicts with the release. Then run it with `--drop-conflicts`, and make the
edits that it prints again by hand in the updated files.

A release of playwright-cli can also add skill files. A flake reads only the
files that git tracks, so after the script updates the package, run
`git add -N configs/claude/skills/playwright-cli`. Without that command, the
evaluation of Step 8 and a switch leave the new files out.

Some causes are upstream, such as a release that lacks a file that the script
downloads. When you cannot fix the cause, restore the files of that package
from HEAD. Name the package in the Step 9 report with its current and its latest
version. Without that entry, the user does not learn that the package remains
behind.

### Pins of comfyui

`pkgs/comfyui.nix` pins each of its upstream repositories by commit and has no
update script, so `task nix:pkg:update` neither bumps nor names it. In an
upgrade of all inputs, read the newest ComfyUI release and the newest commit on
the default branch of each repository:

```bash
git ls-remote --refs --tags --sort=-v:refname https://github.com/comfyanonymous/ComfyUI 'v*' | head -n 1
grep -oP 'sync_repo \Khttps://\S+' pkgs/comfyui.nix | while read -r url; do
  echo "$url $(git ls-remote "$url" HEAD)"
done
```

Compare the release with the one that the comment of `comfyuiRev` names. Each
`sync_repo` line pairs a repository with its `*Rev` pin, so compare every other
pin with the commit of its repository. The file says to bump the pins
deliberately, so change one only when the user asks for comfyui. Name each pin
that is behind in the Step 9 report, with its current and its latest release or
commit.

### Nothing changed

If `git status --porcelain flake.lock pkgs` prints nothing, the bump moved
nothing. A vendored skill can still be behind its upstream, so skip Steps 3 to 6
and continue at Step 7.

## Step 3: Diff the versions

List the packages in `pkgs/` that moved, with the old and the new version of
each:

```bash
git diff -U0 HEAD -- 'pkgs/*.nix' | grep -E '^(\+\+\+|[-+] *version = )'
```

Step 4 triages each package in that list as a bumped package. For the lock, get
structured per-input changes:

```bash
task nix:lock-diff
```

It diffs HEAD's `flake.lock` against the working tree and prints a JSON array of
changed root inputs. Each entry holds the repo, the old and the new rev, their
dates, and a compare URL. To compare other points, run
`task nix:lock-diff -- <rev-or-file> [new-file]`. It leaves out transitive
nodes (`flake-parts_2`, `systems_3`, ...) on purpose, because they are not
actionable here.

A rev range describes what moved in that input's own tree. For an input that
packages other software, the range hides the bumps that matter, and Step 4
expands them through `task nix:pkg-diff`.

## Step 4: Classify inputs

Two tiers, because changelog reading only pays off where this repo consumes an API:

**Research tier:** fan out an agent per input (Step 5). Everything not listed
below, such as home-manager, nix-darwin, stylix, sops-nix, nix-homebrew,
krewfile, treefmt-nix, flake-parts, dagger, nixos-lima,
nix-index-database. These expose modules, options, and functions this repo
configures directly, so deprecations and new features there are actionable.

**Package tier:** diff versions, and do not read logs. This tier holds
`nixpkgs`, `llm-agents`, the Homebrew taps (`homebrew-core`, `homebrew-cask`,
`homebrew-bundle`, `homebrew-fuse-t`), and the NURs (`rycee-nur`,
`nur-jacobcolvin`). These inputs carry other software. Their commit logs are
version bumps and packaging fixes, never the changelog of anything this repo
configures, whether that log is thousands of nixpkgs commits or a dozen
`claude-code: 2.1.0 -> 2.2.0` commits in llm-agents.nix. Reading such a log and
reporting "package bumps, nothing actionable" is the failure that this skill
prevents. The bump to Claude Code is the finding, and its changelog lives in
Claude Code's own repo.

The surface that matters is what these hosts install, and that is knowable.
Narrow to it:

```bash
task nix:pkg-diff
```

It evaluates the flake's `inventory` output at HEAD and in the working tree. It
then reports the version changes of exactly the packages that the host configs
install, from whichever input provides them, such as nixpkgs, llm-agents, a
NUR, or `pkgs/`. It also reports the version changes of the declared Homebrew
casks and brews between the old and the new tap revs.

The inventory leaves out a package that only a generated config file runs, such
as `claude-powerline` and `mcp-kagi`. So add each package of the Step 3 list
that pkg-diff does not report. When the lock did not change, the Step 3 list is
complete, so skip pkg-diff.

`task nix:pkg-diff` runs two full inventory evals, so it takes a couple of
minutes. Start it in the background first, then spawn Step 5's agents while it
runs. Start `task nix:build-plan` in the background at the same time. It takes
longer still, and Step 8 reads its output.

Triage its output package by package:

- Any bump of a tool whose configuration lives in this repo is research tier,
  whatever its size and whichever input carries it. Configuration means a file
  under `configs/`, options beyond `enable` under `programs.<name>`, or settings
  a `home/` module generates. Add a wave 2 agent (Step 5) per such tool to read
  its own release notes for config-breaking changes and new config options.
  Claude Code is the canonical case, because `home/claude.nix` generates its
  settings, hooks, and MCP config. Its minor and patch releases rename keys and
  add features, so every `claude-code` bump gets an agent that reads Claude
  Code's release notes. The same rule covers fish, neovim, kitty, git, and
  every other tool with config here.
- Minor and patch bumps of leaf tools do not need research. Leaf tools have no
  config here beyond a bare package entry or a lone `enable = true`. Fold their
  bumps into the final report as a one-line version summary.
- Remaining nixpkgs breakage (evaluation failures, removed attributes) still
  surfaces in Step 8, and only then is it worth researching the specific
  failure (search NixOS/nixpkgs PRs and issues, or use the nixos MCP tools).

## Step 5: Fan out research agents

Research runs in two waves, and the upgrade is not researched until both have
run:

- **Wave 1**, from the Step 3 JSON: one agent per research-tier input.
- **Wave 2**, from `task nix:pkg-diff` and the `pkgs/` list of Step 3: one
  agent per package promoted in Step 4. Spawn it as soon as pkg-diff finishes,
  even while wave 1 reports are still arriving. Skipping this wave is the most
  common way this skill fails. The final report then covers what llm-agents.nix
  or nixpkgs did to their packaging and says nothing about what Claude Code or
  neovim changed.

Within a wave, spawn all general-purpose agents in a single message so they run
concurrently. They inherit the session model by default. Changelog triage
needs real judgment, so downgrade only the agents of trivial single-package
inputs.

Prompt template (fill in from the Step 3 JSON):

```
Research what changed in the flake input "<input>" of the dotfiles repo at
<repo-root>, and what this repo should do about it. You are read-only: do NOT
edit any files. Your final message is a report consumed by another agent.

The input was bumped from <old_rev> (<old_date>) to <new_rev> (<new_date>).
Upstream is <repo> (compare view: <compare_url>).

1. Clone upstream with mcp__git__git_clone into the directory that your
   instructions name for clones. Its result names your checkout, and <clone>
   below is the path of that checkout. Then run:
   git -C <clone> log --oneline --no-merges <old_rev>..<new_rev>
   When the clone lacks a revision of the range, such as one on another
   branch, call mcp__git__git_fetch on <clone> with `tags` set.
   If most commits in the range bump versions of other packages, this input is
   a package carrier. Do not summarize those bumps as its changelog. List
   every bumped package this repo installs under CARRIED, with old and new
   version and upstream repo, and cover only the input's own API (modules,
   overlays, functions) in the other sections.
2. Read the detail behind interesting commits: CHANGELOG entries, release notes
   (mcp__github__list_releases), docs changes in the range. For home-manager,
   also check news entries added in the range (modules/misc/news* and
   docs/release-notes) -- that is where deprecations are announced.
3. Find what this dotfiles repo actually uses from this input: grep home/,
   hosts/, lib/, configs/, flake.nix for the input's module options, functions,
   and packages. Judge every upstream change against real usage -- a breaking
   change in a module this repo does not import is not a finding.

Report exactly four sections:
- REQUIRED: deprecations, renames, removals, and behavior changes that affect
  this repo's actual usage. For each: the upstream change, the affected
  file:line here, and the concrete fix.
- OPPORTUNITIES: new options/features/packages in the range that fit how this
  repo already uses the input. For each: the upstream change, the version or
  commit that introduced it, the file:line here that would adopt it, and a
  suggested snippet. Only genuinely relevant ones -- an empty section beats a
  padded one.
- NOTED: one line each for upstream changes you checked and ruled out, so the
  main agent knows what was covered.
- CARRIED: one line per package this repo installs whose version this input
  moved, with old and new version and upstream repo. Write "none" when the
  input carries nothing.
If the range is pure maintenance (CI, docs, its own dependency bumps) and
CARRIED is empty, say so in one line and stop.
```

For wave 2, adapt the template to the tool. Name the tool and its own upstream
repo, which `pkgs/<name>.nix` holds for a package in `pkgs/`. In place of the
flake input revs, give the old and the new version from pkg-diff or from the
Step 3 list. Point the agent at that tool's config in this repo (`home/`,
`configs/`) as the usage to judge against.

Never hand a wave 2 agent the carrying input's repo. A commit titled
`claude-code: 2.1.0 -> 2.2.0` in llm-agents.nix is a pointer to a changelog,
not a changelog. So the agent reads anthropics/claude-code's release notes for
that range.

While agents run, do not busy-wait. End the turn and act on completion
notifications as they arrive.

## Step 6: Act on the reports

Read all reports before you act on any of them. A CARRIED section that names a
package no agent has researched yet means Step 5 is not finished. Spawn the
missing wave 2 agents and wait for their reports before editing anything.

The upgrade change holds only what the bump requires, so it reads as "upgrade
inputs and adapt". Each REQUIRED item becomes an edit, and each OPPORTUNITIES
item becomes an aven task.

### Required fixes

Edit as the main agent:

- Apply every REQUIRED fix. Verify each claim before editing. Grep the cited
  file:line yourself, because research agents can hallucinate option names.
- Keep unrelated refactors out.

### Opportunities

Do not adopt an opportunity in the upgrade change, however small the edit.
Each adopted opportunity grows the change with work that the bump does not
require. A suggestion that lives only in the final summary is lost when the
session ends. File each OPPORTUNITIES item as an aven task in the `dotfiles`
project instead, so a later session can adopt it on its own.

Load the `aven` skill before you run an `aven` command. Pass
`--project dotfiles` to `aven search` and `aven add`. `aven note` does not
take `--project`. Its ref already names the task. File the tasks without
asking the user first. The `aven` skill creates a task only on an
instruction, and this step is that instruction.

Before you file an item, grep the file:line that its report cites, as for a
REQUIRED fix. Leave out an item whose cited usage does not exist, and name it
in the Step 9 report. When two reports name the same opportunity, file it one
time with the detail of both.

Then search for a task that already covers the item, because a repeated
upgrade reports the same opportunity again. Search on the option or feature
name alone. The search returns only the tasks that hold every term of the
query.

```bash
aven search --limit 10 --project dotfiles "<option or feature name>"
```

The command prints the best matches first. Raise the limit only when a close
match is at the end of the list.

The results include done and canceled tasks, and each result prints its
`status`. A task covers the item when it names the same upstream change. The
status of that task decides what you do:

- **Open** (`inbox`, `backlog`, `todo`, or `active`): do not file the item.
  Add what this run found with `aven note <ref> --stdin`. The note gives the
  range of this upgrade and each detail of the report that the task lacks.
- **Done or canceled**: the user adopted or declined the opportunity, so do
  not file the item again.
- **No task covers the item**: file it.

File an item with this command:

```bash
aven add --project dotfiles "Adopt <option or feature> from <input or package>" --label feat --description-stdin <<'EOF'
## Upstream change
<what upstream added and why it fits this repo, with a link to the commit,
pull request, or release note>

## Introduced in
<the version or commit that introduced the change, then the range of this
upgrade: the old and the new rev of the input, or the old and the new version
of the package>

## Affected file
<the file:line here that would change>

## Suggested change
<the snippet from the research report>
EOF
```

Fill every section, so the task stands alone after the session ends. The
title is in plain sentence case, without a Conventional Commits type or scope.
It names the change and opens with a verb, such as
`Adopt sync.mode from atuin`. It keeps the upstream spelling of the option or
feature name, so the search of a later upgrade finds the task. Leave the
status and the priority at their defaults for the user to triage. Keep the ref
that `aven add` prints for the Step 9 report.

The `feat` label names the Conventional Commits type of the change. When
`aven add` fails with `unknown-label`, create the label with
`aven label create feat`, then file the task again.

File each item as one task, which one commit closes. Every task belongs to
one epic. Add the task to an open epic of the work that the item belongs to, or
to the `Miscellaneous` epic of the `dotfiles` project, with
`aven epic add <ref> <epic-ref>`. The Epic section of the `track-issue` skill
says how to find each epic, and how to file the `Miscellaneous` epic when the
project has none.

## Step 7: Sync the vendored skills

`configs/claude/vendored-skills.json` lists each skill in
`configs/claude/skills/` that has an upstream. The section Vendored Skills of
`configs/claude/CLAUDE.md` describes the fields of an entry. The main agent
ports the upstream changes by hand, because most copies hold local edits.

The request sets the scope, as in Step 2:

- All inputs or the dotfiles as a whole: every entry.
- Single inputs or packages: each entry whose `package` they moved.
- Vendored skills by name: the entries of those skills.

Leave out an entry that has an `updateScript`, because `task nix:pkg:update`
runs that script in Step 2. When the request names that skill, run the script as
Step 2 describes. When the script moves the package, continue at Step 3, not
here.

### Upstream changes

Clone each `repo` with `mcp__git__git_clone`. `<clone>` is the path of the
checkout that its result names. The `package` field sets the target commit:

- With `package`: the tag `v<version>` of the version that the flake installs
  after the bump. Upstream might have a later release, but the skill must
  describe the installed tool. Read the version with this command, where
  `<arch>` is the architecture of this machine, `aarch64` or `x86_64`:

  ```bash
  nix eval --raw '.#nixosConfigurations.terrarium-<arch>.pkgs.<package>.version'
  ```

- Without `package`: the newest commit of the default branch that changes the
  path. Read it with `git -C <clone> log -1 --format=%H -- <path>`.

Then read what changed between the synced revision and the target:

```bash
git -C <clone> log --oneline <revision>..<target> -- <path>
git -C <clone> diff <revision> <target> -- <path>
```

When the diff is empty, the skill is up to date, so do not change its entry. When
the diff deletes every file, upstream moved or removed the path. Find the new
path in `git -C <clone> ls-tree -r --name-only <target>`, then read the diff
again with `--find-renames` and with both paths after the `--`. When the path
has no successor, change nothing and name the skill in the Step 9 report.

### Local edits

Before you edit a skill, list its local edits. They are the differences between
its copy and the upstream files at the synced revision:

```bash
mkdir -p <scratchpad>/<skill>
git -C <clone> archive <revision>:<path> | tar -x -C <scratchpad>/<skill>
git diff --no-index <scratchpad>/<skill> configs/claude/skills/<skill>
```

Load the `prose` skill, then port the upstream diff into the copy:

- Port each upstream change that is true for the installed tool and for this
  repo. Add each file that upstream added, and delete each file that it
  removed.
- Keep every local edit, such as the short `description`, the `name`, and the
  commands that depend on the sandbox. When an upstream change contradicts a
  local edit, keep the local edit and name the conflict in the Step 9 report.
- Check each command and each flag that you port against the `--help` output of
  the installed tool. After a bump, the tool on `PATH` is still the version
  before it, so build the package as Step 8 shows and run the result.
- Set `revision` in the entry to the target commit, even when no change of the
  diff fits this repo. The next upgrade then does not read the same diff again.
  When upstream moved the path, set `path` to the new one.
- Run `git add -N configs/claude/skills/<skill>` when you add a file, because a
  flake reads only the files that git tracks.

### Doc snapshots

The `taskfile` and `presenterm` skills hold upstream docs, not an upstream
skill. Their `path` names the source of the docs site. Each file in their
`references/` directories joins or shortens pages of that source, so the command
that lists the local edits does not help here. Read the upstream diff, find the
file that covers each changed page, and refresh the passages that changed.

When upstream adds a page on a feature of the installed release, add the page to
the reference file on the closest topic, or to a file of its own. Do the same
when an experiment becomes a standard feature. When you leave out an added page,
name it in the Step 9 report.

The two skills leave out some pages on purpose:

- **taskfile**: the comment at the top of each reference file lists its pages,
  relative to `path`. Update the list when you add a page to the file, and when
  upstream splits or renames a page. The skill leaves out the pages on
  installation, first steps, editor integrations, the package API, single
  experiments, and deprecations. It leaves out the FAQ, the style guide, and the
  pages on the Task project, such as the changelog. It also leaves out all
  material on versions 1 and 2 of the schema. `SKILL.md` summarizes the
  reference files, so update it with them.
- **presenterm**: the table in `SKILL.md` names the topics of each reference
  file. Leave out the pages on installation and on the internals of presenterm.

### Next step

- When the bump moved an input or a package, run all of Step 8.
- When the bump moved nothing and this step changed a file, run `task check` in
  place of Step 8, then continue at Step 9.
- When neither the bump nor this step changed a file, name each package and
  each comfyui pin that remains behind. Name each vendored skill that you could
  not sync, such as one whose upstream path has no successor, and say why. Report
  that everything else is current, and stop.

## Step 8: Verify

```bash
nix flake check --no-build --all-systems
```

This evaluates every host configuration (darwin, NixOS, and home-manager checks)
without building, which is exactly where removed or renamed options blow up.
Fix evaluation errors and rerun until clean. Watch stderr for deprecation
warnings too, because fixing them now is the point of this skill.

The evaluation does not build a package or check its hashes, so build each
package in `pkgs/` that moved. `<attr>` is its attribute in `localOverlay` of
`lib/default.nix`, such as `zed-bin` for `pkgs/zed.nix`. `<arch>` is the
architecture of this machine, `aarch64` or `x86_64`.

```bash
nix build --no-link --print-out-paths '.#nixosConfigurations.terrarium-<arch>.pkgs.<attr>'
```

On a Mac, take the package from `darwinConfigurations."<host>".pkgs` instead.
When the package installs a command-line program that has a version flag, run
the program with that flag. When a build fails, fix it as part of the bump. For
example, the binary of a new release can link a library that the package file
does not list. For a package that this machine cannot build, such as
`radar-desktop` on Linux, say in the Step 9 report that nothing built it.

If any `.nix` files were edited, run `task format`. Then run `task check`,
which also lints and tests the repository. The integration tests of the
Dagger toolchains (`task toolchains:integration`) are slow, so leave them to
the user unless they asked for them.

Evaluation passing means that the config is valid, not that the switch is
cheap. Read the build plan that Step 4 started, or run it now:

```bash
task nix:build-plan
```

It evaluates every host, runs `nix build --dry-run` against each system
derivation, and lists the derivations the host compiles itself instead of
fetching from the binary cache. The script counts the derivations that a
cache never carries (text files, wrappers, downloads) and lists the rest.
Each listed cache miss carries a `new` flag from a comparison with the same
evaluation at HEAD. The misses the bump introduced therefore stand apart from
the ones this repo's overlays always cause. The dry run skips paths the local
store already holds. The flag is therefore complete only on a machine that has
built neither revision, such as the Lima VM this skill usually runs in.

A binary cache never holds a package in `pkgs/`, so a new miss on one is
expected, whether Step 2 moved it or the new nixpkgs changed its derivation.
Every other new cache miss on anything larger than a script is a finding, not a
build to wait for. Hydra has not built that derivation for the host's platform,
or its build failed. Either way the switch compiles it for hours and might fail
at the end. Trace it to the installed package with
`nix why-depends --derivation <system-drv> <miss-drv>`. Then choose one of
three fixes:

- Wait for the cache.
- Pin the package to a version the cache holds.
- Drop the dependency, usually by taking a binary runtime in place of a
  source build.

When the miss is a language runtime, such as dotnet, look for the fix in how the
installed tool chooses its runtime, not in the runtime.

The same output carries `overlay_drift`. The flake's `overlayTargets` output
names the nixpkgs attributes that this repo's overlays modify in place.
Entries appear for those whose plain nixpkgs derivation changed name, src, or
patches between HEAD and the new lock. pkg-diff cannot see
these, because an overlay that re-sources a package also pins the version it
reports. Treat every entry as a finding. Open the overlay in
`lib/default.nix`, read its comment, and pick one outcome:

- nixpkgs now carries the fix: remove the overlay.
- The overlay's patch no longer applies: rebase it.
- The change is unrelated to the overlay: keep it and say so.

An overlay that carries an upstream patch is the usual case. When nixpkgs adopts
that patch, the replacement src of the overlay makes the patch fail to apply, and
the version diff shows nothing. While there, check
the overlays whose comments state a removal condition ("drop when nixpkgs
ships X") against the new nixpkgs, whether or not they drifted.

The evaluation does not build the flake checks either. They test how the
installed tools behave, such as the queries that Claude Code sends to tmux. So
a bump can break a check that still evaluates. After any bump, build every check
on a Linux system:

```bash
task nix:checks
```

Run it last, because it also builds the host configurations of this system. It
compiles each cache miss of the build plan that you did not resolve. Run it in
the background, and end the turn to wait for it.

A check whose build fails does not stop the builds of the others, so read the
whole output. An evaluation error in any check stops the task before it builds
anything. The Flake Checks section of the root `CLAUDE.md` says where each check
documents its failure cases. Fix each failure as part of the bump, then run
`task check` and `task nix:checks` again. On a Mac, the task fails without
building anything. Say in the Step 9 report then that nothing built the flake
checks.

## Step 9: Report

Summarize the upgrade for the user. Write each task ref as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`:

- **Each input**: what changed upstream and what you migrated, with file
  references.
- **Each wave 2 package**: its own entry under the input that carried it or
  under `pkgs/`, with the same detail as an input.
- **Each package in `pkgs/` that remains behind upstream**: its current and its
  latest version, and why Step 2 did not bump it. This includes each pin of
  `pkgs/comfyui.nix` that is behind.
- **Each opportunity**, under its input or package: the ref and the title of
  the task that you filed. For an opportunity that an existing task covers,
  give the ref of that task and say whether you added a note to it. For an item
  that you left out, say what its report cited and what you found.
- **Each vendored skill whose files or entry you changed**: the upstream range
  that you synced, what you left out, and each upstream change that contradicts
  a local edit. This includes playwright-cli when Step 2 updated its files. Name
  each skill that you did not sync, and say why.
- **The build plan**: each new cache miss and each overlay drift entry, with
  the decision taken on it.
- **The flake checks**: each check that the bump broke, with its cause and its
  fix. When nothing built the checks, such as on a Mac, say so.
- **Pure maintenance**: one line for each input and each package whose range
  held only maintenance.

Offer to commit (the repo's commit skill applies), and do not commit unasked.
Keep task refs out of the commit message and out of the files that you edit,
because they name the user's local tasks.
