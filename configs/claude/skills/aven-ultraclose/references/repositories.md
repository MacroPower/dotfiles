# Other repositories

A run with a `pr` target can also change other repositories. Each task
that needs a change in another repository gets a worktree and a branch
there too. Its agents implement and review the change in every worktree
as one change, and its landing proposes one pull request in each
repository that the task changes.

Runs with a branch target do not take another repository, because a
landing cannot commit a task on two base branches at once. Leave the row of each task
that needs another repository out of each triage of such a run, and record
the task with that reason in `notes.md`. Tell the user that a run with a
`pr` target can close the task.

## Setup

The aven description of a task names each other repository that the task
changes, such as by its GitHub name `MacroPower/x`. Add each such
repository with these flags of `init` or `config`:

- **`--repo <name>=<base>`:** `<name>` is the directory of the main
  checkout in the repos directory, which the `DOTFILES_REPOS_DIR` variable
  names, such as `x` for `MacroPower/x`. `<base>` is the default branch of
  the repository.
- **`--repo-check <name>='<command>'`:** the full check of the repository.

Before you add a repository with `config`, check its golangci-lint pin as
step 2 of `setup.md` says.

Add a section for the repository to `rules.md`.

In the triage row of the task, the `repos` field maps the name of each
other repository to the files that the task edits there, relative to that
repository:

```json
{"ref": "APP-7KQ9", "title": "...", "priority": "high",
 "files": ["flake.nix"], "repos": {"x": ["cmd/main.go"]}}
```

## Merge order

The pull request of the repository of the run merges last, because its
change can depend on the change of another repository, such as with a pin to
a commit there. A commit of the task branch in another repository reaches a
remote only through the merge of its pull request. So the agents keep each
such pin at its old value and name it in their notes. After the last other
pull request merges, `aven-ultra close merged` prints the command that syncs
the task to the merged commits.

## Pull requests

A landing prints one `REPO` line per other repository in which it proposed
the task:

```text
REPO x head=fix/retry-a-timeout base=main path=/state/aven-ultraclose/work/x-0123456789abcdef/repo.git
```

Take the steps of `pull-requests.md` for each `REPO` line first, and for
the `RESULT` line last. The `RESULT` line lacks the `head` when the task
does not change the repository of the run. For a `REPO` line, change
the steps in these ways:

- Pass the work clone that `path` names as the `repo` of the push, and
  take `owner` and `repo` of the pull request from the URL of its remote.
- Take the title and the body from `tasks/<ref>/msg-<name>.txt`.
- Record the pull request with
  `aven-ultra close opened <ref> <url> --repo <name>`.

End the body of the pull request of the repository of the run with a line
that names each other pull request, such as `Depends on <url>.`, and tell
the user to merge those first.

## Merges

When the pull request of another repository has merged, take the merge
steps of `pull-requests.md` with these changes:

- Bring the merge into the local base branch of that repository, in its
  main checkout.
- Run `aven-ultra close merged <ref> --repo <name>`, and act on what it
  prints. The task lands when every pull request of the task has merged.
- When the command fails, run each git command of the repair in the work
  clone that the error names. In another clone, git answers that the
  worktree is not a working tree, although the worktree still exists.

## Lost changes

A branch of the task can lose its change, such as when its pull request
merged before the run recorded the merge, or when a fix reverted the
change there. The landing then ends with `EMPTY`, or it proposes only the
other repositories. Its `ACTION` line names the repository, the pull
request, and the commands. Follow these rules:

- Read the pull request, and close it when it is open. Push nothing to its
  branch.
- Record a merge there with `aven-ultra close merged <ref> --repo <name>`,
  which also takes an `approved` task while no landing runs.
- Set the task to `landed` or `closed` only when the `ACTION` line says so.
