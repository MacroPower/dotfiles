# Landing

The `ACTION` line of a landing gives the action for its result. This file
adds the judgment that the program cannot make. Every failing step has its
full output in `logs/<ref>.<step>.log` of the run directory. A step in
another repository adds the name of that repository, such as
`logs/<ref>.x.check.log`.

To sync a task, relaunch it with the reason, and land it again after its
launch ends `approved` or `landable`:

```sh
aven-ultra close args <ref> --sync '<reason and failing output>'
```

Each sync costs an agent run and a review, so sync a task only when the
change must adapt. Note the task when a second sync fails for the same
reason.

## Conflicts

`CONFLICT` means that the base branch gained a change that git cannot merge
with the change of the task. The landing undid the merge, and the `ACTION`
line gives the commands that repeat it and undo it. Repeat the merge, and
read both sides of each conflict. This command shows the commits of the base
branch that changed a file:

```sh
cd <worktree> && git log -p HEAD..<base> -- <file>
```

| Conflict | Action |
| --- | --- |
| You can keep both sides without a design choice, such as adjacent edits, entries of one list, or imports. | Resolve it yourself. |
| Both sides change the same behavior, or one side removes or redesigns the code that the other side changes. | Undo the merge, and sync the task. |

Sync the task when one of its conflicts requires a sync. Otherwise finish
the merge in these steps, before you end the turn:

1. Edit each file so that it holds both changes, without a conflict marker.
2. Run `git add <file>...` and `git commit --no-verify --no-edit` in the
   worktree.
3. Record the task, the files, and how you resolved each conflict in
   `notes.md`.
4. Land the task again. The landing runs the check on the merged change, and
   the resolution does not get another review.

When git repeats the merge without a conflict, land the task again.

## Failed steps

`CHECKFAIL` and `COMMITFAIL` do not show that the task must change. When
the `ACTION` line names a lack of memory or a full disk, judge whether the
quoted line shows why the step failed. A failed test can print such a line
too. In every other case, find the cause in the failing output:

| Cause | Action |
| --- | --- |
| A failure of the environment stopped the check or the hook, such as a down service or a network failure. | Repair the environment and land again. Do not sync the task. When the same task fails a second time for the same cause, sync the task when the log shows that the change causes the failure. Otherwise, note the task. |
| A failed test covers code that the task did not change. | Land again one time. Sync the task when the same test fails again. |
| The check or the hook reports a fault in the change, such as a broken build, a linter finding, or a failed test of the changed code. | Sync the task. |

## Stopped steps

`CHECKTIMEOUT` and `COMMITTIMEOUT` mean that the step ran longer than the
step timeout of the run. The landing does not run the health command after
it stops a step. The last lines of the log show what the step did. Act on
the cause before you start another landing:

| Cause | Action |
| --- | --- |
| The step waited for a service that did not answer, such as a Dagger call whose engine another client removed. | Confirm that the service answers, and repair it when it does not. Then land again. Do not sync the task. |
| The step still did its work, such as a build that fills an empty cache. | Find why the step was slow. When a healthy step takes that long, raise the step timeout with `aven-ultra close config --step-timeout <seconds>`. Then land again. Do not sync the task. |
| The memory ran short after the step started, because of the commands of another session. The log stops early without an error, such as after the banner of a hook. The `avg300` value of the `some` line in `/proc/pressure/memory` remains high for a few minutes after the stop. | Land again. The landing waits for memory first. Do not sync the task. |
| The step ran a build or a test of the changed code that does not end. | Sync the task. |

## Low memory

On a host that limits the memory of all Claude Code commands together, the
commands of other sessions can stall a landing. So a landing waits for free
memory before the merge and again before the commit. It prints a `WAIT`
line with the amounts, so do not stop a landing that waits.

`LOWMEMORY` means that the memory remained short for 30 minutes. The
landing changed nothing in the main checkout. Find the processes that hold
the most memory with `ps -eo pid,rss,args --sort=-rss | head -20`:

| Cause | Action |
| --- | --- |
| The commands of another session hold the memory. | Land again, because the next landing waits again. After a second `LOWMEMORY` of the task, tell the user which commands hold the memory. Do not stop them. |
| The agents of this run hold the memory. | Lower the limit as the Memory section of `setup.md` says, and land again. |
| The landing requires less memory than the `WAIT` line names. | Lower the floor with `aven-ultra close config --memory-floor-percent <N>`, record it in `notes.md`, and land again. |

## Slow steps

A `SLOW` line names a step that took more than twice its median, and more
than a minute longer. A build cache that evicted its content is a common
cause. Free space as the Disk rule of `SKILL.md` says, and raise the disk
floor of that cache when `watch` did not warn you.

## Failed cleanup

After a landing commits its task or names the branch of the pull request,
it does not stop at a command that fails, such as `git worktree remove`
with a locked worktree. The task still lands or is proposed, the output
gives the error, and the `ACTION` line gives the repair. The command then
exits with a failure status, although its result is `OK` or `PR`.

A failed `git fetch` that updates the base branch of the work clone is the
exception. It does not need a repair, because the next `args` or `land`
command updates that branch. So the `ACTION` line does not name it, and it
does not change the exit status.

## Refused landings

`aven-ultra close land` takes only an inflight or an approved task. For a
task in another state, it prints an error without a `RESULT` line and
changes nothing. Do not act on that error for a landed, closed, or proposed
task, because another landing already took the task. A noted task needs a
relaunch with `aven-ultra close args <ref>` first.

A relaunch during a landing stops that landing before it commits or
proposes the task. The landing then also prints an error without a `RESULT`
line. Do not act on that error, because the new launch covers the task. Land
the task after that launch ends `approved` or `landable`. After the landing
starts its commit or its proposal, `args` and `set` refuse the task until
the landing ends.
