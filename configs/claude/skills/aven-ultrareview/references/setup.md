# Setup

Do these steps when `aven-ultra review status` does not print an unfinished
run.

## Queue

The queue is each open task of the project that meets all of these
conditions:

- It is not an epic. The review of each child covers its epic membership.
- Its status is `inbox`, `backlog`, or `todo`. An `active` task has an
  implementer, so the queue leaves it out.
- It passes the filters of the run.
- It has passed fewer reviews than the pass of the run.

The review marker is the metadata key `review`. Its value counts the
reviews that the task has passed, such as `review=1`. Each run adds at
most one review per task. So after a first run, `--pass 2` reviews every
task a second time. A task whose latest review did not end in an approval
loses the marker. So `aven-ultraclose` can take only reviewed tasks with
`--has-metadata review`.

## Steps

1. Find how the project builds and tests itself. Read CLAUDE.md and the
   task runner config. Read the `Local Conventions` of the session-start
   aven context, and run `aven label list`.
2. Run
   `aven-ultra review init --run <scratchpad>/ultrareview --project <key>`.
   `init --help` lists the flags. Map the arguments to them:
   - **A number:** `--limit <N>`.
   - **A later round:** `--pass <N>`.
   - **Refs:** `--manual`. Such a run holds only the tasks that you add
     with `aven-ultra review add`, whatever their count, their status, and
     the filters.
   - **The ref of an epic:** `--epic <ref>`, one flag per epic.
     `aven show <ref>` prints `epic=yes` for an epic. When the arguments
     describe an epic without its ref, find the ref with
     `aven list --epics --open --project <key>`. When the arguments name
     both tasks and epics, use `--manual`, and in step 5 also add each open
     child that `aven epic list <ref>` prints.
   - **A status, a priority, or a label:** the flag of that name, which
     takes one value. `--status active` reviews the `active` tasks in
     place of the other statuses.
   - **A model for a role:** `--model <role>=<model>` with the model
     alias, which is `fable`, `haiku`, `opus`, or `sonnet`, because the
     Agent tool does not take a model id. When the arguments name a
     version, such as `opus-5-5`, tell the user that the run uses the
     version that the alias selects. The `reviewer` role also covers each
     agent that challenges a proposed close.

   Pass `--base <branch>` when the tasks describe another branch than the
   one that the main checkout has checked out.

   `--project` takes the key of the aven project, not the prefix of its
   refs. The `Project:` line of the session-start aven context gives the
   key. `aven project list` prints one line per project, with the key
   first and the prefix after it.

   `init` refuses while the earlier run holds an unfinished task or an
   open question. Continue that run, or end it first as the error says.
3. Write `rules.md` in the run directory. Every agent reads it, so state
   each rule as an instruction:
   - The commands that build and test the project.
   - Commands that agents must not run, such as a command that changes
     the main checkout from a linked worktree.
   - What the project is for, who uses it, and what it leaves out on
     purpose. Take these from the README, CLAUDE.md, and the words of the
     user. The reviewers judge against them whether a task is worth doing.
   - Whether breaking changes are free. The reviewers judge each proposed
     solution against that policy.
   - The conventions of the tasks: the form of a title, the scope of a
     task, and the epic that each task belongs to. Also state what each
     label means and which project holds which kind of task. The
     `Local Conventions` of the session-start aven context and the
     `track-issue` skill state the form of a title, the scope, and the
     epic.
   - The type of a task: the label that names its Conventional Commits
     type. A task without such a label takes the type that opens its
     title.
   - The old form of a task. State that a task with a Conventional
     Commits title and no type label keeps its old form, and that the
     review accepts that form. Reviewers do not report its title or its
     missing type label as a finding, and revisers do not retitle or
     relabel it. Only a task that carries a type label, or that the run
     files, takes the plain title of the conventions.
   - The template of the description for each type of task. Copy the
     templates of the Filing section of the `track-issue` skill, and add
     the sections that the review fills. Every `fix` template gets Root
     cause, Proposed solution, Alternatives, and Acceptance criteria
     after its last section. Every other template gets Proposed
     solution, Alternatives, and Acceptance criteria before its Open
     questions section. The reviewers report each task that drifts from
     its template, and the revisers rewrite it to the template. Give the
     Alternatives section only its heading, because the assignments of
     the agents say what it holds.
   - A limit of one build or test command per agent, when the memory of
     the machine cannot hold two of them for each task that the limit
     allows. Lower the limit with `aven-ultra review config --limit <N>`
     when one command per agent is still too many, and tell the user.

   Do not state the round cap in `rules.md`.
4. Run `aven list --epics --project <key>`. When the project has no
   `Miscellaneous` epic, file it as the `track-issue` skill says. A
   reviser can add a task to an epic but cannot file one, so the epic
   must exist before the first launch.
5. For a run with `--manual`, run `aven-ultra review add <ref>...` with the
   refs of the arguments.
6. Run `claude-audit` in a Bash call with `run_in_background: true`, and
   wait for its completion notification before the first
   `aven-ultra review next`. It adds the tool calls of past sessions to the
   database that the assignments name. The agents query that database to
   check how often a problem occurred. The first load on a host reads
   every saved transcript, so it can exceed the timeout of a foreground
   call.
