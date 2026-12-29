# Pull requests

`aven-ultra close` does not contact a remote. So after each landing with the
result `PR`, you push the branch and open its pull request. The `RESULT`
line names the branch as `head`, the base branch as `base`, and the work
clone that holds the branch as `path`:

```text
RESULT APP-7KQ9 PR head=fix/retry-a-timeout base=main path=/state/aven-ultraclose/work/repo-0123456789abcdef/repo.git
```

When the landing also prints `REPO` lines, read `repositories.md` first.

## Proposals

Take these steps for each `PR` result:

1. If the `RESULT` line ends with `pr=<url>`, the task records a pull
   request from an earlier landing. Read it with
   `mcp__github__pull_request_read` before the push, and act on its state
   as the Recorded pull requests section says.
2. Push the `head` branch with `mcp__git__git_push`. Pass the work clone
   that `path` names as `repo` and the branch as `ref`, and set
   `set_upstream`.
3. Open the pull request with `mcp__github__create_pull_request`. Set
   `draft` to true, `head` to the `head` branch, and `base` to the `base`
   branch. Take `owner` and `repo` from the URL of the remote. In the run
   directory, the first line of `tasks/<ref>/msg.txt` is the title, and
   the text after the first blank line of that file is the body.
4. Record the push and the pull request with
   `aven-ultra close opened <ref> <url>`.

Hosts with permission rules for branches named `<type>/<slug>` run both
calls without a prompt, so do not rename the branch.

When the remote rejects the push, or the pull request does not open,
record the failure in `notes.md` for the report. The task remains
`proposed`, and `status` names the branch that waits for its push.

## Recorded pull requests

Act on the state of the pull request that the `RESULT` line names:

- **Open:** push the branch, so that the push updates the pull request.
  Then set its title and its body from `tasks/<ref>/msg.txt` with
  `mcp__github__update_pull_request`, and run `opened` with the same
  address.
- **Closed without a merge:** take steps 2 to 4. They open a new pull
  request, and `opened` replaces the recorded address.
- **Merged:** push nothing, and take the merge steps. If
  `aven-ultra close merged <ref>` still fails after step 2 of those steps,
  the branch holds commits of the relaunch that the merge lacks. Ask the
  user whether to propose those commits in a new pull request.

## Merges

A proposed task keeps its files and holds back each task that comes after
it, until its pull request merges. When a pull request has merged, land its
task:

1. Confirm the merge with `mcp__github__pull_request_read`.
2. Bring the merge into the local base branch. When the main checkout has
   the base branch checked out, pull with `mcp__git__git_pull`. Otherwise
   fetch with `mcp__git__git_fetch`, and move the base branch forward
   with
   `git merge-base --is-ancestor <base> <remote>/<base> && git branch -f <base> <remote>/<base>`.
3. Run `aven-ultra close merged <ref>`. The command deletes the local branch
   of the task, sets the aven task to `done`, and sets the task to `landed`.
4. Run `aven-ultra close next`.

When `merged` fails, it changes nothing, and its error gives the repair.
Two cases need more:

- **The base branch lacks the change of the branch:** take step 2 again.
  Pass `--force` only when the pull request merged with commits that the
  local branch lacks, such as commits that the user pushed during the
  review.
- **git cannot remove the worktree of the task:** repair the cause that git
  names, and run the git command again. Delete the directory with
  `rm -rf <worktree>` only after git answers, in the work clone that the
  error names, that the path is not a working tree.

## Other ends

| Event | Action |
| --- | --- |
| The pull request has a conflict with the base branch | Bring the base branch up to date as step 2 of the merge steps says. Sync the task with `aven-ultra close args <ref> --sync '<reason>'`. Land it again after its launch ends `approved` or `landable`. |
| The user closes the pull request without a merge | Note the task with `aven-ultra close set <ref> noted --note '<reason>'`. When the user asks for the task again, relaunch it with `aven-ultra close args <ref>`. |
| A relaunch of the task ends without a landing | Take the action of the result, which says what to do with the pull request. |

When only `proposed` tasks remain unfinished, the run waits for the user to
merge pull requests. Give the user the `proposed` lines of
`aven-ultra close status`, and end the turn.
