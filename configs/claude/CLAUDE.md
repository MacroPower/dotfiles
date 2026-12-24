# configs/claude

Source for Claude Code configuration. `home/claude.nix` symlinks these files
into `~/.claude/`, so edit them here and run `task switch` to apply.

- `skills/<name>/`: skill directories, each with a `SKILL.md` plus assets.
- `agents/<name>.md`: agent definitions.

## Writing

Load the `prose` skill before writing or editing any skill or agent `.md` file.

## Skill Descriptions

Keep skill descriptions as short as possible. Focus on describing when/where/why the
skill should be loaded. You do not need to describe skill contents.

Example:

```yaml
---
name: taskfile
description: >-
  ALWAYS load BEFORE creating or editing Taskfiles (Taskfile.yaml, .taskfiles/*).
---

# ...
```

Note how the contents of `taskfile` are not enumerated. We focus ONLY on giving
info about when/where/why the model should load the skill.

## Vendored Skills

`vendored-skills.json` lists each skill whose content comes from another
repository. The key of an entry is the directory of the skill under `skills/`,
and the entry has these fields:

- `repo`: the URL of the upstream repository.
- `path`: the directory in that repository that holds the skill, or the docs
  that the skill is a snapshot of.
- `revision`: the upstream commit that the copy was last synced with, as a full
  SHA. `path` exists at that commit.
- `package`: the attribute in `pkgs` of the tool that the skill documents.
  Upstream tags each release of the tool as `v<version>`, and the skill follows
  the version that this repo installs. An entry without this field follows the
  default branch of `repo`.
- `updateScript`: the script that updates the skill and its `revision`. Sync
  an entry without this field by hand.

The `flake-upgrade` skill reads the list and ports upstream changes into each
copy. Keep this metadata out of the `SKILL.md` files. When you vendor another
skill, add its entry, and when you delete a vendored skill, delete its entry.
You may edit every vendored skill in place, because a sync keeps the local
edits. `test_vendored_skills.py` checks the list, and `task py:test` runs it.

You may edit the files of `skills/playwright-cli/` in place. They are the skill
files of the playwright-cli release that `pkgs/playwright-cli.nix` names, with
local edits. `pkgs/playwright-cli-update.sh` replaces them with the skill files
of the latest release, and it makes each local edit again in those files. When
a local edit conflicts with that release, the script prints the edit and fails.
The comment at the top of the script describes its options.
