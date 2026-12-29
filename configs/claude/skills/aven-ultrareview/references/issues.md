# Issues

The agents report each fault that they find outside their task, and each
second change that a task holds. They do not file a task. Each issue
reaches the user as a question, and the user decides whether it becomes a
task.

Issues are faults that take a change to code, config, or documentation in
a repository. Faults in the text of another aven task are not issues.
Such faults include a wrong claim in its description, a stale title, and
an epic description that misses a child. A task whose only work is to edit
another task is never worth filing. So the agents report such a fault as a
fix, and the user never gets a question about it. `step` hands each fix
to the task that it names and prints a `FIX` line:

- Tasks of the run get the fix in their next launch, and its reviser
  applies it. The input of the launch lists each fix apart from the
  answers of the user, with the ref of the review that found it. So the
  agents credit the user only with what the user answered, never with a
  fix.
  Settled tasks go back to pending for that launch.
  When the task settles before that launch, such as after `defer`, the
  program writes the fix into the task as a note.
- Closed tasks, tasks that moved to another project, and tasks outside
  the run get the fix as a note.

When a task passed its review and then gets only fixes, its next launch
is light. One reviser checks and applies the fixes, and a reviewer reads
the task again only when a fix changes the work that the task describes.
`next` starts the light launches after every other task that can start,
so that one launch applies the fixes of several reviews. Until its light
launch starts, the task does not hold back the tasks that depend on it.

`fixes.md` in the run directory lists each fix that no launch has applied.
The program writes it, and the agents read it so that they do not report
the same fault twice. Do not edit it.

When a question about an issue still names a fault in the text of another
task, do not file a task for it. Apply the fix to that task yourself when
no agent of it runs, or pass that task to `add --issue` so that its
next reviser applies the fix.

After the answer `Create and review`, the `ACTION` line gives the title
and the id of each accepted issue. Take these steps:

1. Search the open tasks for a duplicate of each issue. For more than three
   issues, print the open tasks one time with
   `aven list --open --project <key>`, and compare the titles. `file` does
   not look for duplicates, because two reports of one issue can use
   different words. When an open task already covers an issue, run
   `aven-ultra review add <ref> --issue <id>` with the ref of that task and
   one `--issue` flag per id, and leave the issue out of the next steps. The
   `track-issue` skill says what to do when a closed task covers the issue.
2. For each group of asks that report one issue, run
   `aven-ultra review file <id>... --merge`. It files one task for the group.
   The first id gives the title and the start of the description, so
   name the most complete report first. The reports of the other asks
   follow under the heading `Additional reports`.
3. File the other issues with one `aven-ultra review file <id>...`. It files
   one task per id.

`file` creates each task from the stored description, with the type of the
issue as its label. It puts the task in its epic, links it to each task
that reported the issue, adds it to the run, and writes its line to
`notes.md`. The status and the priority of the task keep their defaults.
These flags change the result:

- `--epic <ref>` names the epic of each new task, which must be an open
  epic of the project of the run. Without the flag, a second change of a
  task takes the epic of that task, and every other issue takes the
  `Miscellaneous` epic of the project. A second change also takes that
  epic when the epic of its task is closed or in another project. With
  `--merge`, the first second change of the group that gives an epic
  decides. Pass the flag when an open epic covers the work of the issue.
- `--type <type>` gives the label of each issue whose agent did not give a
  type.

When `file` ends with an error, fix the cause and run the same command
again. It continues with a task that it created before the error, and it
does not file an issue twice. The task keeps the type and the epic of the
first call, and `--epic` replaces an epic that aven did not link yet.
Until `file` finishes that task, these commands refuse its issues, and each
error names the `file` command that finishes the task:

- `defer`
- `add --issue` with another task, or with only some of the issues of the
  task
- `file` with another grouping of the issues

To undo a call that stopped, such as one with a wrong `--merge`, delete its
task with `aven delete <ref>`. Then file the issues of that task again, and
pass each flag that they need, because `file` does not reuse the type and
the epic of a deleted task. To drop an issue instead, run
`aven-ultra review defer <id>`.

For a second change that a task holds, `file` and `add --issue` also send
the first task through the review again, and its agents remove the moved
content. When the first task moved to another project after its review,
this run does not review it again. Both commands then write the
instruction to remove the content into that task as a note.

`add --issue` gives the next reviser of the task the description of each
issue, because the task does not carry it.

The run does not end while an issue waits for its task, and `status`
lists each such issue as `accepted`.
