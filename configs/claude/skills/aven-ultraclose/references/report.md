# Report

End with a report. Write each ref in it as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`. The report lists:

- The landed tasks, each with its commit. For a run with a `pr` target,
  list each landed task with each pull request that `state.json` records
  for it, also in its `repos` field.
- The proposed tasks of a run that stops before its end, each with its
  pull request.
- The noted tasks, each with its reason, its branch, the path of the work
  clone that holds the branch, and its pull request. The main checkout does
  not hold the branch. `aven-ultra close set <ref> noted` writes the branch
  and the path to a note on the aven task, which `aven context <ref>`
  prints.
- The tasks that the run filed for follow-ups and for defects, each with
  the task that reported it. They wait in the backlog. A later run takes
  each of them that the user moves to `inbox` or `todo`.
- The tasks that the filters kept from the run, each with its reason. They
  wait for a later run.
- The tasks that `init` moved although the filters leave them out, because
  a moved task waits for each of them.
- The tasks that landed without a full final review, each hand fix, and
  each conflict that you resolved.
- Each limit that you lowered to fit the memory, with the reason.
- The stale artifacts, and each behavior change that the user should know
  about.
- The commits that the run did not push, and each rejected push.

Each `earlier run` line of `aven-ultra close status` names a run that this
batch continues from. Cover each such run in the report as well. Read the
landed tasks in its `state.json` and the entries of its `notes.md` in that
run directory, and do not copy them into the files of this run.
