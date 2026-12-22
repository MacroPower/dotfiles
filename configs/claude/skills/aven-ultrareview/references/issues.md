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
fix, and the user never gets a question about it. `result` hands each fix
to the task that it names and prints a `FIX` line:

- Tasks of the run get the fix in their next launch, and its reviser
  applies it. The input of the launch lists each fix apart from the
  answers of the user, with the ref of the review that found it. So the
  agents credit the user only with what the user answered, never with a
  fix.
  Settled tasks go back to pending for that launch.
  When the task settles before that launch, such as after `defer`, the
  script writes the fix into the task as a note.
- Closed tasks, tasks that moved to another project, and tasks outside
  the run get the fix as a note.

When a task passed its review and then gets only fixes, its next launch
is light. One reviser checks and applies the fixes, and a reviewer reads
the task again only when a fix changes the work that the task describes.
`next` starts the light launches after every other task that can start,
so that one launch applies the fixes of several reviews. Until its light
launch starts, the task does not hold back the tasks that depend on it.

`fixes.md` in the run directory lists each fix that no launch has applied.
The script writes it, and the agents read it so that they do not report
the same fault twice. Do not edit it.

When a question about an issue still names a fault in the text of another
task, do not file a task for it. Apply the fix to that task yourself when
no Workflow runs for it, or pass that task to `add --issue` so that its
next reviser applies the fix.

After the answer `Create and review`, the `ACTION` line gives the title
of the issue, its type, and the file that holds its description. Take
these steps:

1. Search the skills that your session lists for each skill that covers
   filing a task, and load each one that you find. Search the open tasks
   for a duplicate before you file.
2. File the task in the project of the run, with the title, the type as
   its label, and the description file of the `ACTION` line, such as with
   `aven add --project <key> "<title>" --label <type> --description-file <file>`.
   When the line names several description files, merge them into one
   file in your scratchpad first. Leave the status and the priority of
   the task at their defaults.
3. Link the new task to each reviewed task with the `aven related add`
   commands of the `ACTION` line.
4. Run `ultrareview.py add <new-ref> --issue <id>...` with the id of each
   issue ask that the answer accepted. The run then reviews the new task.
   When an open task already covers the issue, pass the ref of that task
   in place of a new one.

For a second change that a task holds, `add --issue` also sends the first
task through the review again, and its agents remove the moved content.
When the first task moved to another project after its review, this run
does not review it again. `add --issue` then writes the instruction to
remove the content into that task as a note.
When you pass a task that the run already holds, `add --issue` gives its
next reviser the description of the issue, because no new task carries it.

The run does not end while an issue waits for its task, and `status`
lists each such issue as `accepted`.
