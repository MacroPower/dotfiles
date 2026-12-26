#!/usr/bin/env python3
"""Print a git diff for the context of a commit skill.

The commit, commit-push-pr, and wm-merge skills run this script when
Claude Code loads them, and Claude Code puts the output into the
context. The script passes its arguments to git diff, such as --cached
or HEAD. It prints the summary of git diff --stat, then the largest of
these diffs that holds at most MAX_CHARS characters:

- The full diff.
- The diff without the lockfiles that LOCKFILES matches and without the
  files that have the linguist-generated attribute. A note tells the
  agent that the script left files out.

When neither diff fits, or every changed file is a lockfile or a
generated file, a note tells the agent to read the changes that it did
not make itself.

An empty diff prints nothing. When git fails, the script exits with the
status of git, and Claude Code does not load the skill.
"""

import shlex
import subprocess
import sys

MAX_CHARS = 20_000

LOCKFILES = (
    "*.lock",
    "*.lockb",
    ".terraform.lock.hcl",
    "go.sum",
    "go.work.sum",
    "npm-shrinkwrap.json",
    "package-lock.json",
    "pnpm-lock.yaml",
)

# The two ways to set the attribute in a .gitattributes file. The pathspec
# of the first one does not match the second one.
GENERATED = ("linguist-generated", "linguist-generated=true")

# The width and the name width keep long paths whole. Without them, git
# shortens each line to 80 columns.
STAT = ("--stat=240,200", "--stat-graph-width=20")


def git_diff(*args):
    # By default, git escapes each non-ASCII character of a path, and no
    # pathspec matches the escaped path.
    command = ["git", "-c", "core.quotePath=false", "diff", *args]
    result = subprocess.run(command, stdout=subprocess.PIPE, check=False)
    if result.returncode != 0:
        sys.exit(result.returncode)
    return result.stdout.decode(errors="replace")


def main(args):
    diff = git_diff(*args)
    if not diff:
        return
    summary = git_diff(*STAT, *args)
    print(summary)
    if len(diff) <= MAX_CHARS:
        print(diff, end="")
        return

    size = f"The full diff holds {len(diff)} characters, more than the limit of {MAX_CHARS}"
    # The summary names each path from the root of the repository, and :/
    # makes git read the path from there in every directory.
    prefix = shlex.join(["git", "diff", *args, "--"])
    command = f"{prefix} ':/<path>'"
    rename_note = ""
    if " => " in summary:
        # Git detects a rename only when the pathspecs match both paths.
        # With only the new path, it prints the whole file as an addition.
        rename_note = (
            " The summary shows a rename of dir/a to dir/b as `dir/{a => b}`. For such a "
            f"file, name both paths in the command: `{prefix} ':/<old path>' ':/<new path>'`."
        )
    excludes = [f":(top,exclude,glob)**/{name}" for name in LOCKFILES]
    excludes += [f":(top,exclude,attr:{attribute})" for attribute in GENERATED]
    rest = git_diff(*args, "--", ":/", *excludes)
    if rest and len(rest) <= MAX_CHARS:
        print(
            f"{size}, so the diff below leaves out the lockfiles and the generated files. "
            f"To read the diff of one of them, run `{command}`.{rename_note}\n"
        )
        print(rest, end="")
        return
    print(
        f"{size}, so only the summary is shown. Before you commit, run "
        f"`{command}` for each file of the summary that you did not change yourself in this "
        "session. For a lockfile or a generated file, the summary is enough."
        f"{rename_note}"
    )


if __name__ == "__main__":
    main(sys.argv[1:])
