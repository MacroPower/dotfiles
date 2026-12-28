"""The loop that closes one aven task, and the prompts of its agents.

ultraclose.py runs close_task() through launch.py. The loop implements
the task in its worktree. Then it loops adversarial review and fixes
until a reviewer has no findings, has only minor findings, or the task
reaches its cap. The agents run one after another:

- One implementer, or one sync agent, which merges the base branch into a
  branch that no longer lands.
- A new adversarial reviewer per round.
- A new fixer per round, which answers each finding and merges the base
  branch.
- At the cap or after a round of minor findings, a bounded cycle. A fixer
  applies only exact fixes, one bounded review follows, and then an agent
  narrows the claims of the change.

The input of the loop is the object that workflow_input() of
ultraclose.py builds. Prompts must not state the round cap or say that a
cycle is the last. Agents that know the cap rush or soften their work
near it.
"""

import re
import shlex

from launch import Call, attempt


class Task:
    """The input of one launch, by the names that the prompts use."""

    def __init__(self, given):
        task = given["task"]
        self.run, self.repo, self.base = given["run"], given["repo"], given["base"]
        self.ref, self.title = task["ref"], task["title"]
        self.wt, self.dir = task["wt"], task["dir"]
        # The file that keeps the result of the launch, for the file command
        # of ultraclose.py.
        self.result = given["result"]
        # The branch of the task. A landing that proposes a pull request
        # renames the branch.
        self.branch = task["branch"]
        self.msg = f"{self.dir}/msg.txt"
        self.history = f"{self.dir}/history.md"
        # The files that keep the summary and the notes of the change from
        # one launch to the next. Each agent that returns a summary and
        # notes also writes them to these files. For a relaunch,
        # `ultraclose.py args` reads the files into the resume field of
        # the input.
        self.summary = f"{self.dir}/summary.txt"
        self.notes = f"{self.dir}/notes.txt"
        # Whether the landings of the run propose pull requests. The
        # landing of such a run records no commit on the base branch.
        self.proposes = given["pr"]
        # The other repositories that the task changes. Each entry holds
        # the name of a repository and its main checkout as repo. It also
        # holds the base branch, the worktree and the branch of the task
        # there, and its message file as msg. Its pr value holds the pull
        # request that the task records there. The field leaves out each
        # repository whose pull request merged. A task of one repository
        # has none, and its prompts hold no text about other repositories.
        self.others = task.get("repos", [])
        self.several = bool(self.others)
        # The pull requests that the task records, in the repository of
        # the run first. Only the relaunch of a proposed task has one.
        found = [task.get("pr"), *(o.get("pr") for o in self.others)]
        self.prs = [pr for pr in found if pr]
        # The messages and the diffs, as the prompts name them.
        self.messages = ", ".join([self.msg, *(o["msg"] for o in self.others)])
        self.other_diffs = "".join(
            f", `cd {o['wt']} && git diff {o['base']}...HEAD`" for o in self.others
        )


def landing(t):
    """What the orchestrator does with the finished change.

    A task of several repositories gets one pull request per repository.
    The change of the repository of the run can depend on the change of
    another repository, such as with a pin to a commit. A commit of the
    task branch there reaches a remote only through the merge of its pull
    request, because no agent pushes. So the agents keep each such pin at
    its old value, and the pull request of the repository of the run
    merges last. The orchestrator syncs the task after the other merges to
    move each pin.
    """
    if t.several:
        messages = "".join(
            f", and the message of {o['repo']} goes in {o['msg']}" for o in t.others
        )
        return f"The orchestrator later opens one pull request in each repository whose worktree holds a change, against the base branch of that repository. The first line of the message of a repository becomes the title of its pull request, and the rest of the message becomes its body. The message of {t.repo} goes in {t.msg}{messages}. Write the message of each repository whose worktree the change touches, and of no other repository. The pull request of {t.repo} merges after the pull requests of the other repositories. A commit of the branch of the task in another repository reaches a remote only through the merge of its pull request, so no pin can name that commit before the merge. Keep each pin in {t.repo} to a commit of another repository of the task at its old value, and name each such pin in the notes. The orchestrator syncs the task after the pull request of that repository merges, so that the pin then names the commit of the merge."
    if t.proposes:
        return f"The orchestrator opens a pull request against {t.base} later. The first line of the message in {t.msg} becomes its title, and the rest of the message becomes its body."
    return f"The orchestrator squashes {t.branch} into one commit on {t.base} later, and that commit takes the message in {t.msg}."


def others_rule(t):
    """The ground rule about the worktrees in the other repositories."""
    if not t.several:
        return ""
    listed = "".join(
        f"\n  - {o['wt']}, on branch {o['branch']}, which was cut from {o['base']} of"
        f" {o['repo']}."
        for o in t.others
    )
    return f"""
- The task also changes other repositories, and it has a worktree in each of them:{listed}
  Each rule about the worktree {t.wt} holds for these worktrees too, and the base branch of a repository takes the place of {t.base} in its worktree. Work only in the worktrees of the task, use absolute paths under them, and start every shell command that acts on one of them with a `cd` to that worktree. Never change files or git state in the main checkout of any of these repositories. The task is one change across the worktrees, so implement, test, and commit it in each worktree that it touches. rules.md gives the rules of each repository."""


# One task that the orchestrator files, with the type as its label.
NEW_TASK = {
    "type": "object",
    "properties": {
        "title": {
            "type": "string",
            "minLength": 1,
            "description": 'Plain sentence-case title without a Conventional Commits type or scope. For the type fix, it names the symptom, such as "Retry loop ignores the context deadline". For every other type, it names the change and opens with a verb, such as "Add a per-request timeout to the HTTP client"',
        },
        "type": {
            "type": "string",
            "enum": [
                "feat",
                "fix",
                "docs",
                "refactor",
                "perf",
                "test",
                "build",
                "ci",
                "chore",
            ],
            "description": "Conventional Commits type of the change that closes the task: fix for a defect, feat for a missing capability",
        },
        "description": {
            "type": "string",
            "minLength": 1,
            "description": "Markdown that opens with a summary of one to four plain lines before the first heading. For the type fix, the summary names the symptom and where it shows, and the sections Observed, Expected, Reproduction, and Evidence follow. For every other type, the summary names the change and what it enables, and the sections Goal, Current state, Motivation, and References follow",
        },
    },
    "required": ["title", "type", "description"],
}


# A defect is a fault outside the task that an agent found and left
# unfixed. The implementer and the sync agent return each defect that
# they found. A fixer and the narrowing agent return only the defects
# that the result does not list yet.
def defects_field(which):
    return {
        "type": "array",
        "description": f"One task per defect outside the task that {which}. Empty when you found none. Never put a caveat of the change here.",
        "items": NEW_TASK,
    }


IMPL_SCHEMA = {
    "type": "object",
    "properties": {
        "status": {"type": "string", "enum": ["implemented", "abandoned", "obsolete"]},
        "summary": {
            "type": "string",
            "description": "What changed, in a few sentences",
        },
        "notes": {
            "type": "string",
            "description": "For abandoned or obsolete: the evidence, and what a later attempt must know. Otherwise caveats, or empty.",
        },
        "defects": defects_field("you found and left unfixed"),
    },
    "required": ["status", "summary", "notes", "defects"],
}


# What a reviewer reports as a regression. At the cap, one open
# regression keeps the change from landing. The task then remains open,
# and so does each task that waits for it. So the rule covers only a fault
# in behavior. A missing test or a comment fault leaves the base branch no
# worse, even in code that the change added. So the change lands, and a
# follow-up task tracks the fault. An agent acts on the text of a skill or
# a prompt, so a wrong instruction there counts as a fault in behavior.
# The rule does not say what a regression decides, so the consequence
# does not sway the reviewer.
def regression(t):
    return f"A finding is a regression only when it reports a fault in behavior that the change introduced, such as a wrong result, a crash, a broken build, a broken caller, a failing test, or slower code. A fault that {t.base} also has is not a regression. A missing or weak test leaves the behavior as it is, and so does a doc, comment, or convention fault. None of these faults is a regression, even in code that the change added. Text that an agent acts on is behavior, so a wrong instruction in a prompt, a skill, an agent definition, a CLAUDE.md file, or other such text is a fault in behavior."


def review_schema(t):
    return {
        "type": "object",
        "properties": {
            "verdict": {"type": "string", "enum": ["approve", "changes", "reject"]},
            "findings": {
                "type": "array",
                "items": {
                    "type": "object",
                    "properties": {
                        "severity": {
                            "type": "string",
                            "enum": ["blocker", "major", "minor"],
                        },
                        "location": {
                            "type": "string",
                            "description": "file:line in the worktree",
                        },
                        "problem": {"type": "string"},
                        "evidence": {
                            "type": "string",
                            "description": "Command output, a failing test, or the code reading that proves it",
                        },
                        "fix": {
                            "type": "string",
                            "description": "The exact change the fixer makes",
                        },
                        "regression": {"type": "boolean", "description": regression(t)},
                    },
                    "required": [
                        "severity",
                        "location",
                        "problem",
                        "evidence",
                        "fix",
                        "regression",
                    ],
                },
            },
            "improves_base": {
                "type": "boolean",
                "description": f"true when the change as it stands leaves {t.base} strictly better: it resolves part of the task and makes nothing worse",
            },
            "reject_reason": {
                "type": "string",
                "description": "Only for reject: why no fix inside the task scope repairs the approach",
            },
        },
        "required": ["verdict", "findings", "improves_base", "reject_reason"],
    }


def fix_schema(t):
    return {
        "type": "object",
        "properties": {
            "responses": {
                "type": "array",
                "items": {
                    "type": "object",
                    "properties": {
                        "finding": {
                            "type": "integer",
                            "description": "1-based index of the finding",
                        },
                        "action": {"type": "string", "enum": ["fixed", "rebutted"]},
                        "detail": {
                            "type": "string",
                            "description": "What changed, or the evidence that the finding is wrong",
                        },
                    },
                    "required": ["finding", "action", "detail"],
                },
            },
            "gave_up": {
                "type": "boolean",
                "description": f"true when the findings or the commits that {t.base} gained show that the task cannot land without massive scope creep or significant regressions, or when those commits make the task obsolete",
            },
            "summary": {
                "type": "string",
                "description": "What the whole change does as you leave it, in a few sentences",
            },
            "notes": {
                "type": "string",
                "description": "For gave_up: why the task cannot land, and what a later attempt must know. Otherwise the caveats of the whole change as you leave it, or empty.",
            },
            "merge": {
                "type": "string",
                "description": f"The ID of each merge commit that brought {t.base} into the branch, with what the merge required: each conflict and each adaptation. Empty when the report that the steps of the prompt ask for is empty.",
            },
            "defects": defects_field(
                "you found in this round, left unfixed, and do not see in the defects so far"
            ),
            "withdrawn_defects": {
                "type": "array",
                "description": "The number of each defect so far that you withdraw, because this change fixes it or because it is not a fault. Empty when every defect so far still holds.",
                "items": {
                    "type": "integer",
                    "description": "1-based index in the defects so far",
                },
            },
        },
        "required": [
            "responses",
            "gave_up",
            "summary",
            "notes",
            "merge",
            "defects",
            "withdrawn_defects",
        ],
    }


SYNC_SCHEMA = {
    "type": "object",
    "properties": {
        "status": {"type": "string", "enum": ["synced", "abandoned"]},
        "report": {
            "type": "string",
            "description": "What the merge required: each conflict and each adaptation",
        },
        "summary": {
            "type": "string",
            "description": "What the whole change does as you leave it, in a few sentences",
        },
        "notes": {
            "type": "string",
            "description": "For abandoned: the evidence, and what a later attempt must know. Otherwise the caveats of the whole change as you leave it, or empty.",
        },
        "defects": defects_field("you found and left unfixed"),
    },
    "required": ["status", "report", "summary", "notes", "defects"],
}

NARROW_SCHEMA = {
    "type": "object",
    "properties": {
        "followups": {
            "type": "array",
            "description": "One task per open finding",
            "items": NEW_TASK,
        },
        "summary": {
            "type": "string",
            "description": "What the whole change does as it lands, in a few sentences",
        },
        "notes": {
            "type": "string",
            "description": "Each claim that you removed or reworded, and each earlier caveat that still holds",
        },
        "defects": defects_field(
            "you found, left unfixed, and do not see in the defects so far"
        ),
    },
    "required": ["followups", "summary", "notes", "defects"],
}


# The rules about cached results. Without them, agents distrust a cached
# pass and repeat it with a flag that skips the cache, such as -count=1.
# Tools ran for two thirds of the time of the agents in one large run, so
# each repeat makes a run longer.
CACHE_RULE = """- Trust a cached result. A build tool, a test runner, or a linter that prints a result from its cache, such as `(cached)`, already ran on the same inputs, so that result is proof. Never repeat a command to get a fresh run. Do not pass `-count=1` or `--force`, do not clear a cache, and do not point a tool at a cache directory of your own. Skip the cache only when the result depends on something that the tool does not track, such as the clock, the network, or a random seed, or when you look for a flaky failure.
- Never repeat a command whose inputs did not change since its last run. To read more of an output, write it to a file in the scratch directory on the first run, and search that file. Keep the flags of a build or a test the same from run to run, because other flags, such as `-race`, build everything again."""


# The rules of every agent.
#
# The rule about the directory of a shell command keeps the main checkout
# clean for the landing. The shell of an agent starts each command in the
# directory where the session of the orchestrator started, which is the
# main checkout. One agent ran a script of the scratch directory from
# there, and the script wrote its output files by relative paths into the
# main checkout. Another agent named its script and the file of a redirect
# by relative paths, so the redirect left a file in the main checkout.
# Each time, the next landing stopped with the result DIRTY. An absolute
# path in a command leaves a script to write its relative paths into the
# directory where the command starts. So the example command of the rule
# starts with a `cd` too.
#
# The rule about commands that run at the same time keeps the agents of a
# run inside the memory of the machine that they share. A task about a
# test that fails under load invites its agent to create that load. One
# agent ran twelve copies of a race test at the same time, and the kernel
# killed the services of the user to free memory.
def rules(t):
    return f"""
Ground rules:
- The worktree is {t.wt}, on branch {t.branch}, which was cut from {t.base}. Work only there. Use absolute paths under it for every file you read or edit. Never change files or git state in the main checkout {t.repo} or in another worktree. Other agents work in sibling worktrees at the same time.{others_rule(t)}
- Your shell does not keep a `cd` from one command to the next. Each command starts in the directory where your session started, which can be the main checkout {t.repo}. A relative path in a command, such as the script that it runs or the file that a redirect writes, then names a file there, and so does each relative path that a script writes to. So start every shell command with a `cd` to the directory that it works in, such as `cd {t.wt} && ` or `cd {t.dir}/scratch && `. Name each script that you run and each file that a command writes with an absolute path, such as `cd {t.dir}/scratch && python3 {t.dir}/scratch/probe.py > {t.dir}/scratch/probe.out`.
- The task description is {t.dir}/task.md. Read it in full. Its line numbers come from an older commit, so they might have drifted. Other task refs that it names are separate work for other agents, so do not implement them.
- {t.run}/rules.md holds the rules of this project: how to build and test, the full check, the commit message format, and what you must not run. Read it before you start. Its rules override your defaults.
- Never write a task ref such as {t.ref} in code, comments, docs, or commit messages, including {f"the messages in {t.messages}" if t.several else f"the message in {t.msg}"}.
- Never run `git stash` in any form. All worktrees share one stash list, so a pop takes the entry of another agent. To see the old code, run `git show {t.base}:path` or `git diff {t.base}`. Never run `git checkout`, `git restore`, `git reset`, or `git clean` on a file that you did not change.
- {landing(t)}
- Other builds share this machine. Iterate with the smallest command that can show a fault, such as the one test that covers your edit, and run the full check one time, when the work is otherwise finished. The landing runs the check of the project on the whole change again, so do not run anything a second time to be safe.
{CACHE_RULE}
- Run at most two build, test, or probe commands at the same time. The commands of the agents that you start count toward these two. Every agent of this run shares the memory and the CPUs of this machine. When the memory runs out, the kernel kills the commands of other agents and the services of the user. Never create load on the machine to reproduce a failure. For example, do not run copies of a test at the same time with `rust-parallel`, `xargs -P`, or background jobs, and do not run a stress tool. To reproduce a failure that appears only under load, repeat the test in sequence, or limit the test to one CPU, such as with `GOMAXPROCS=1` or `taskset -c 0`. When the failure still does not appear, find its cause in the code.
- If the worktree holds uncommitted changes when you start, an earlier agent with your assignment stopped in the middle of its work. Read those changes first, keep what is right, and finish the assignment.
- Put probe files and other throwaway output in {t.dir}/scratch/, never in the worktree or in the main checkout {t.repo}. `git status` in the worktree must print nothing when you return."""


# The rule for each agent whose result carries the summary and the notes
# of the change. The files outlive a launch that returns no result, so a
# relaunch after an interrupted run still starts from them. Each agent
# takes storeStep right before it commits the work in progress, the way
# it writes msg.txt before that commit. So an agent that stops after its
# commit leaves text that describes the commit. A fixer that merges the
# base branch first commits its fixes and the merge without a change to
# the two files, and its last commit takes the step.
def store_step(t):
    return f"Store the summary in {t.summary} and the notes in {t.notes}."


def stored_rule(t):
    return f"""
Stored summary and notes: a relaunch of this task starts from the summary in {t.summary} and the notes in {t.notes}. Write both files in the step right before you commit the work in progress, so that the files describe each commit that you leave. Before you return, write both files again when your summary or notes changed after that commit, or when you return a result without that commit. Overwrite each file, so that it holds only the text that you return, and write an empty file for empty notes."""


# The rule for each agent that commits: the implementer, each fixer, the
# sync agent, and the narrowing agent. Each of these agents follows the
# skills of its session that cover committing, for each commit and for
# msg.txt. So each commit of the branch carries a message that the
# project expects, and a pull request carries each of those commits. The
# rule does not name a skill, and git is the only tool that it names. So
# a skill that changes, appears, or disappears does not need a change to
# this file. An agent whose session lists no such skill uses its own
# judgment.
#
# In a run that proposes pull requests, the agent also follows a skill
# that covers writing a pull request. It follows that skill only for the
# title and the body in msg.txt. The landing names the branch. The
# orchestrator then pushes the branch and opens the pull request.
#
# The rules after the search override each skill. Each rule names the
# effect to avoid, so that it holds whatever a skill says. A skill can
# show the git state of the directory where the session started, and
# that directory is the main checkout. On every commit, the commit hooks
# of a project can run the full check, or a command that rules.md
# forbids in a worktree, such as Dagger. The landing runs the check on
# the whole change instead. So no commit of an agent runs the hooks. A
# skill can commit through a tool that has no option to skip the hooks,
# so an agent uses such a tool only to stage changes.
#
# The landing of a run that proposes pull requests renames the branch,
# and the remote can hold the branch of a relaunched task. So an agent
# adds commits and never rewrites the branch. The push publishes each
# commit message, and the landing rejects a message that holds a task
# ref.
def commit_rule(t):
    if t.proposes:
        work = "committing or writing a pull request"
        message = f"Follow a skill that covers committing for each commit on {t.branch}. Write {t.msg} the way a skill that covers writing a pull request writes its title and its body, and skip each other step of that skill."
    else:
        work = "committing"
        message = f"Follow a skill that covers committing for each commit on {t.branch}, and write {t.msg} the way that skill writes the message of one commit that holds the whole change."
    if t.several:
        message += " Commit in each other worktree and write the message of each other repository in the same way."
    return f"""
Commits: before you first commit or write {t.msg}, search the skills that your session lists for each skill that covers {work}. Load each skill that you find, and follow it where it applies. {message} Where your session lists no such skill for a part of this work, use your own judgment for that part, such as to write a commit message that says what the commit changes. When a step of this prompt gives the command of a commit, such as a merge, run that command for that commit. These rules override each skill that you load:
- Run each git command in the worktree, and start it with `cd {t.wt} && `.{" Run each git command of another repository in the worktree of the task there, and start it with a `cd` to that worktree." if t.several else ""} A skill can show the git state of the directory where your session started, which is not the worktree. Read the state of the worktree with `cd {t.wt} && git status` and `cd {t.wt} && git diff HEAD`.
- Never let a commit run the commit hooks of the project. Create each commit with git, and pass `--no-verify` to each git command that creates one. When a skill commits through another tool that cannot skip the hooks, use that tool only to stage changes. On every commit, the commit hooks of a project can run the full check, or a command that rules.md forbids in a worktree. The landing runs the check on the whole change.
- Commit on {t.branch}.{" In each other worktree, commit on the branch that the ground rules name for it." if t.several else ""} Never create, switch, or rename a branch. Never rewrite a commit that the branch holds. Do not change the content or the message of such a commit, and do not combine, split, reorder, or drop one. Add new commits instead.
- Never push, and never open a pull request, even where a skill says to.{" The orchestrator pushes the branch and opens the pull request." if t.proposes else ""}
- Never write a task ref in a commit message, even where a skill asks for an issue or a ticket.{f" The push publishes each commit of {t.branch} with its message." if t.proposes else ""}
- Where a skill disagrees with rules.md, follow rules.md."""


# The rule for each agent whose result carries defects.
DEFECTS_RULE = """
Defects outside the task: you might find a fault that the task does not cover, such as a wrong fact in a doc or a bug in code that you only read. Do not widen the task to fix it, and do not file a task for it. Return it as one entry of defects, and the orchestrator files it as a task of its own. Write each entry so that it stands alone for a reader who never saw this task: what happens, what should happen, the minimal reproduction, and the evidence. Keep notes for the caveats of your own change."""


def impl_prompt(t):
    return f"""You implement one tracked task.

Task {t.ref}: "{t.title}"
{rules(t)}

Steps:
1. Read the task file, then the code that it points at, as the worktree has it.
2. Confirm that the problem still exists. If an earlier commit resolved it, change nothing and return status "obsolete" with the evidence.
3. Implement the task. Stay inside its scope.
4. Add or adjust tests. Each new behavior needs a test that fails without the change.
5. Update each doc comment, doc, and example that describes a behavior or an interface that you changed.
6. Make the full check pass in the worktree.
7. {"Write the message of the change in each repository that it touches to the file of that repository, as the ground rules and the Commits rule say." if t.several else f"Write the commit message for the whole change to {t.msg}, as the Commits rule says."}
8. Write the summary and the notes that you return. {store_step(t)}
9. Commit the work in progress.
{commit_rule(t)}
{stored_rule(t)}
{DEFECTS_RULE}

Stop instead of forcing the task through. If the task requires massive scope beyond its description, or it causes significant regressions that you cannot reconcile, return status "abandoned". Put the evidence in notes: what you tried, what breaks, and what a later attempt must know. Leave the partial work committed in the worktree."""


def review_prompt(t, summary, extra):
    return f"""You are an adversarial code reviewer. A different agent implemented task {t.ref}: "{t.title}". Find what is wrong with the change. Assume that it has defects until you have checked.
{rules(t)}
- You are read-only on {"the worktrees of the task" if t.several else "the worktree"}. Do not edit or commit there. Run experiments in {t.dir}/scratch/. If an experiment requires a file inside the worktree, delete that file before you return.
- Do not run the full check, and do not run the tests or the linters of the project only to confirm that they pass. The agent that made the change ran them, and the landing runs them again. Run a command only when it can show a fault that you suspect, such as a probe, or a new test against the code without the change.

{f"The summary from the agent that last changed the work: {summary}" if summary else ""}
{f"The proposed messages are in {t.messages}, one file per repository." if t.several else f"The proposed commit message is in {t.msg}."}
{extra}
Review steps:
1. Read the task file. Then read `cd {t.wt} && git diff {t.base}...HEAD`{t.other_diffs} and the changed code in its full context.
2. Check that the change resolves the task. Run the examples of the task as real code where you can. Probe the edge cases that the implementer might have skipped, such as empty input, zero values, error paths, and concurrent use.
3. Hunt regressions: callers in other packages, behavior that the tests stopped pinning, and performance cliffs.
4. Check the tests. Each test must fail without the change, and each new branch that a public call reaches needs a test.
5. Check docs and conventions: doc comments and docs that the change made false, the rules of rules.md and CLAUDE.md, leftover shims, changes outside the task scope, and task refs in the tree. Search the repository for the old names and the old behavior.
6. {"Check that the message of each repository describes the diff of that repository and claims nothing more." if t.several else "Check that the commit message describes the diff and claims nothing more."}

Report only findings that require a change, each with a location, the proof, and the exact fix. Leave out praise, restatements, and style preferences that the linters accept. Severity: blocker for wrong behavior or a broken build, major for a missing part of the task, a regression, or a missing test, and minor for a doc or convention fault. Set regression on each finding. {regression(t)} Set improves_base for the change as a whole.

Verdict:
- "approve" only when you have zero findings.
- "changes" when a fixer can repair the findings inside the task scope.
- "reject" only when the approach itself forces massive scope creep or significant regressions. Give the reason in reject_reason."""


# What a reviewer after the first round learns about the earlier rounds.
# The afresh flag adds the sentence that asks for a new review of the
# whole diff. Each full review after the first round sets the flag.
# boundedNote limits the bounded review of a bounded cycle to the last
# fixes and the merge of the base branch that came with them, so that
# review leaves the flag unset.
def history_note(t, rebutted, afresh):
    listed = "Rebuttals so far:\n" + "\n".join(rebutted) if rebutted else ""
    return f"""
Earlier review rounds already happened, and {t.history} records each finding with the fixer's answer. Read it. Verify each claimed fix in the code. Do not raise a rebutted finding again unless the rebuttal is wrong, and then say why.{" Then review the whole diff afresh, because fixes introduce new faults." if afresh else ""}
{listed}
"""


def list_findings(findings):
    return "\n".join(
        f"{n}. [{f['severity']}] {f['location']}\n   Problem: {f['problem']}\n"
        f"   Evidence: {f['evidence']}\n   Fix: {f['fix']}"
        for n, f in enumerate(findings, 1)
    )


def merge_faults(t):
    """The faults that a merge of the base branch causes."""
    return f"lost or duplicated hunks, code of this task that ignores what {t.base} gained, and docs that are false beside the new commits"


# What the reviewer after a fixer learns about the merge of that fixer.
# The argument is the merge field of the result of the fixer. The note is
# empty when the fixer did not report a merge.
def merge_note(t, merge):
    if not merge:
        return ""
    return f"""
The fixer of the last round also merged {t.base} into the branch. Its report: {merge}
Review that merge for these faults: {merge_faults(t)}. In the worktree that holds the merge commit, `git show --remerge-diff <commit>` shows how the fixer resolved each conflict, and `git log --stat <commit>^1..<commit>^2` lists the commits that the branch gained.
"""


# The scope of the bounded review of a bounded cycle: the findings of
# the last round, their exact fixes, and the merge of the base branch
# when the fixer made one. The review steps of reviewPrompt follow this
# note in the prompt, and they describe a review of the whole change. So
# the note limits what the reviewer checks in those steps, and what the
# reviewer reports. The bounded review covers the merge, because the
# reviewer of the last round read the branch before the fixer merged.
def bounded_note(t, findings, merge):
    return f"""
This review is narrow. A fixer applied only the exact fixes of the findings below{f", and it merged {t.base} into the branch" if merge else ""}. Do not review the whole diff again. In the review steps, check only these findings and what their fixes{" and the merge" if merge else ""} changed. Report a finding only when it is one of these findings and it is still open, or when one of these fixes{" or the merge" if merge else ""} introduced it.
{list_findings(findings)}
{merge_note(t, merge)}"""


# The steps that merge the base branch into the branch of the task and
# adapt the change to it, for the prompts of a fixer and the sync agent.
def merge_step(t):
    others = "".join(
        f" Merge {o['base']} into the branch of {o['wt']} in the same way:"
        f' `cd {o["wt"]} && git merge --no-verify -m "Merge {o["base"]}" {o["base"]}`.'
        for o in t.others
    )
    return f"""Merge {t.base} into the branch: `cd {t.wt} && git merge --no-verify -m "Merge {t.base}" {t.base}`. Keep the `-m` option, because the default message of a merge names the branch of this task. Resolve each conflict so that both changes keep their intent. Before you resolve a conflicted file, read the commits of {t.base} that changed it (`git log -p HEAD..{t.base} -- path`). Finish the merge with `git commit --no-verify --no-edit`.{others}"""


def adapt_step(t):
    return f"Adapt the code, tests, and docs of this task to the interfaces and the behavior that {t.base} has. Never revert or weaken what {t.base} gained. Check that the docs of this task are still true beside the new commits."


# The merge commits that the section of the sync agent and the section of
# a fixer in history.md must name. A fixer also reads the names there. A
# merge without a name comes from an attempt that stopped, so the fixer
# adapts the change to that merge and reports it.
def base_merges(t):
    if t.several:
        return "each merge commit that brought a base branch into a branch of the task"
    return f"each merge commit that brought {t.base} into the branch"


# The summary and the notes that the result carries so far, for the
# prompt of an agent that changes the work and returns both revised.
def summary_note(current):
    return f"""
The orchestrator of this run acts on the summary and the notes of the change, and it does not read the diff.

The summary of the change so far:
{current["summary"] or "none"}

The notes of the change so far:
{current["notes"] or "none"}
"""


# The defects that the result carries so far, for the prompt of a fixer
# or the narrowing agent. A fixer withdraws a defect by its number in this
# list.
def defects_note(defects):
    listed = "\n".join(
        f"{n}. {d['title']} ({d['type']})\n"
        + re.sub("^", "   ", d["description"], flags=re.M)
        for n, d in enumerate(defects, 1)
    )
    return f"""
The defects outside the task that the change reports so far:
{listed or "none"}
"""


def fix_prompt(t, number, findings, exact, current):
    minimal = (
        "\n   Keep this pass minimal. Apply only the exact fix of each finding. Do not"
        " refactor, and do not widen the change."
        if exact
        else ""
    )
    others = "".join(
        f", and the commits of {o['base']} with"
        f" `cd {o['wt']} && git log --stat HEAD..{o['base']}`"
        for o in t.others
    )
    return f"""You repair a change after an adversarial review. A different agent implemented task {t.ref}: "{t.title}", and a reviewer reported the findings below.
{rules(t)}

{f"The current messages are in {t.messages}, one file per repository." if t.several else f"The current commit message is in {t.msg}."}
{summary_note(current)}{defects_note(current["defects"])}
Findings:
{list_findings(findings)}

Steps:
1. Read the task file and `cd {t.wt} && git diff {t.base}...HEAD`{t.other_diffs}, so that you know the change.
2. Check each finding against the code. Fix each finding that is right, with a test where the finding shows a behavior gap. Rebut a finding only when you can prove it wrong, and give that proof in the response detail.{minimal}
3. Find the commits of {t.base} that the branch lacks with `cd {t.wt} && git log --stat HEAD..{t.base}`{others}. When you find none, skip the merge. Otherwise, commit your fixes first, so that the worktree is clean. {merge_step(t)}
   An earlier attempt at this assignment might have made a merge and then stopped before step 4. So also find {base_merges(t)} and that no `## Sync` section and no section of an earlier round in {t.history} names. `git log --stat <commit>^1..<commit>^2` lists the commits that such a merge brought. Take step 4 for your merge and for each merge that you find here. When you have neither, continue with step 5.
4. {adapt_step(t)}
5. Make the full check pass in the worktree.
6. {"Update the message of each repository so that it describes the whole diff of that repository against its base branch." if t.several else f"Update {t.msg} so that it describes the whole diff against {t.base}."}
7. Write the report on the merge for the merge field: the ID of the merge commit, each conflict, and each adaptation. Also cover each merge of an earlier attempt that you found in step 3. Leave the report empty when you have neither.
8. Append a section to {t.history}, creating the file if it does not exist. Head it `## Round {number}`. List each finding by its number, its severity in brackets, and its location, as the list of findings above starts it, such as `1. [minor] a.py:1`. Follow it with the problem and your answer: fixed or rebutted, and the detail. After the findings, add the report on the merge, unless it is empty.
9. Write summary and notes that describe the whole change as you leave it, not this round alone. Start from the summary and the notes so far, and check each of their statements against the worktree and the findings. Keep each statement that still holds. Correct each statement that a finding or a fix made false, and remove each caveat that a fix resolved. Do the same for the merge. Add each caveat that this round found. When the summary so far is "none", write it from the diff. {store_step(t)}
10. Commit the work in progress.
11. Return one response per finding.
12. Return the report on the merge, the summary, and the notes that you stored.
13. Check each defect so far against the worktree and the findings. Return in withdrawn_defects the number of each defect that this change fixes, and of each defect that you can prove is not a fault. The result keeps every defect that you do not withdraw, so do not return it again in defects.
{commit_rule(t)}
{stored_rule(t)}
{DEFECTS_RULE}

If the findings or the commits that {t.base} gained show that the task cannot land without massive scope creep or significant regressions, or if those commits make the task obsolete, set gave_up to true and explain in notes instead of forcing the task through."""


def sync_prompt(t, reason, current):
    return f"""You bring one finished change up to date with {t.base}. A different agent implemented task {t.ref}: "{t.title}" on a branch cut from an older {t.base}, and adversarial review accepted it. {t.base} has gained commits from other tasks, and the branch stopped landing.

Why the branch does not land:
{reason}
{rules(t)}

{f"The current messages are in {t.messages}, one file per repository." if t.several else f"The current commit message is in {t.msg}."}
{summary_note(current)}
Steps:
1. Read the task file and `cd {t.wt} && git diff {t.base}...HEAD`{t.other_diffs}, so that you know the change. Read `git log --stat HEAD..{t.base}`, so that you know what {t.base} gained.
2. {merge_step(t)}
3. {adapt_step(t)}
4. Make the full check pass in the worktree.
5. {"Update the message of each repository only where the merge changed what the diff of that repository against its base branch does." if t.several else f"Update {t.msg} only where the merge changed what the diff against {t.base} does."}
6. Append a section to {t.history}, creating the file if it does not exist. Head it `## Sync`. Give the ID of {base_merges(t)}, and what the merge required: each conflict and each adaptation.
7. Write summary and notes that describe the whole change as you leave it, not the merge alone. Start from the summary and the notes so far, and check each of their statements against the worktree. Keep each statement that still holds. Correct each statement that the merge made false, and remove each caveat that the merge resolved. Add each caveat that the merge brought. When the summary so far is "none", write it from the diff. {store_step(t)}
8. Commit the work in progress.
9. Return in report what the merge required: each conflict and each adaptation.
10. Return the summary and the notes that you stored.
{commit_rule(t)}
{stored_rule(t)}
{DEFECTS_RULE}

If the commits on {t.base} make this task obsolete or force a redesign, return status "abandoned" with the evidence in notes."""


def narrow_prompt(t, findings, current):
    return f"""You prepare one change to land with known gaps. A different agent implemented task {t.ref}: "{t.title}". A review left the findings below open. A reviewer judged that the change is a strict improvement over {t.base} and that no open finding is a regression, so the change lands as it stands, and a follow-up task tracks each open finding.
{rules(t)}

Open findings:
{list_findings(findings)}
{summary_note(current)}{defects_note(current["defects"])}
Steps:
1. Do not fix the findings, and do not change behavior.
2. Narrow the claims to what the code does. Edit each doc comment, doc, and example of this change, and {f"the messages in {t.messages}" if t.several else f"the commit message in {t.msg}"}, so that none promises a behavior that an open finding contradicts. State a known limit where a reader would otherwise expect the full behavior.
3. Make the full check pass in the worktree.
4. Write summary and notes that describe the whole change as it lands. Start from the summary and the notes so far. Remove or reword each statement that an open finding contradicts. In notes, list each claim that you removed or reworded, and keep each caveat that still holds. When the summary so far is "none", write it from the diff. {store_step(t)}
5. Commit the work in progress.
6. Return the summary and the notes that you stored.
7. Return one follow-up task per open finding. Each task must stand alone for a reader who never saw this review: write what happens, what should happen, the minimal reproduction, and the evidence.
8. Return in defects only the faults that the defects so far do not list. The result keeps every defect so far.
{commit_rule(t)}
{stored_rule(t)}
{DEFECTS_RULE}"""


# What the orchestrator does with a result. Each result carries its
# action in the action field, with the `ultraclose.py` command that the
# orchestrator runs. So the orchestrator does not map a status to its
# commands from the text of the skill. A long run can drop that text
# from its context.
#
# The set command of `ultraclose.py` runs the aven commands of a noted
# task and of a closed task. It adds the note, and it sets the status of
# the aven task. For a noted task, it also adds each branch of the task
# to the note, with its work clone and its pull request.
def sentence(text):
    return text[0].upper() + text[1:]


def land_action(t):
    return (
        f"land the task: run `ultraclose.py land {t.ref} --next` in a background Bash"
        " call."
    )


def note_command(t):
    return (
        f"ultraclose.py set {t.ref} noted --note '<the reason and the open findings>'"
    )


def pull_requests(t):
    """How an action names the pull requests of the task, and its pronoun."""
    if len(t.prs) > 1:
        return f"pull requests {' and '.join(t.prs)}", "them"
    return f"pull request {t.prs[0]}", "it"


def note_action(t):
    text = (
        f"Note the task: run `{note_command(t)}`. The command adds the note to the aven"
        " task, with each branch of the task and the work clone that holds it, sets the"
        " aven task to todo, and keeps the branch. Describe the findings in the note,"
        " and do not count the review rounds there. Do not force the task through."
    )
    # The script contacts no remote, so the orchestrator closes a pull
    # request or leaves it open.
    if t.prs:
        named, it = pull_requests(t)
        text += f" Leave the {named} open for the user, and record {it} in notes.md."
    return text


def close_action(t):
    close = (
        f"close the task: run `ultraclose.py set {t.ref} closed --note '<the evidence>'`"
        " with the evidence that the notes give. The command adds the note to the aven"
        " task and sets the aven task to done."
    )
    if not t.prs:
        return sentence(close)
    named, it = pull_requests(t)
    state = "each is" if len(t.prs) > 1 else "it is"
    return (
        f"Close the {named} with mcp__github__update_pull_request when {state} open, and"
        f" record {it} in notes.md. Then {close}"
    )


def landable_action(t, followups):
    """The action of a landable result.

    The command names the id of each follow-up, and it reads the entries
    from the file of the result.
    """
    if not followups:
        return sentence(land_action(t))
    ids = " ".join(f"F{n}" for n in range(1, len(followups) + 1))
    command = f"ultraclose.py file {t.ref} {shlex.quote(t.result)} {ids}"
    return (
        f"File each entry of followups as an aven task: run `{command}`. When the command"
        " fails, repair the cause that its error names, and run it again. Then"
        f" {land_action(t)}"
    )


def error_action(t, relaunch):
    """The action after an agent and its retry returned nothing."""
    return (
        f"Relaunch the task one time: run `{relaunch}`, and start the agent that it"
        " prints. If that relaunch ends in error as well, note the task with"
        f" `{note_command(t)}`."
    )


# A review that covered only the final fixes and the merge of the base
# branch that came with them. The orchestrator reports each task that
# landed after such a review.
BOUNDED = (
    " The last review covered only the final fixes and any merge of the base branch that"
    " came with them, so record the task in notes.md."
)


def settles(findings):
    """Whether every finding is minor and none is a regression.

    A blocker, a major finding, or a regression of any severity keeps the
    task in the loop of full reviews.
    """
    return all(f["severity"] == "minor" and not f["regression"] for f in findings)


def close_task(given):
    """Yield each agent of one launch, and return the result of the launch.

    The implementer writes the summary and the notes of the result. Each
    fixer, the sync agent, and the narrowing agent receive both in the
    prompt and return them revised for the whole change. So a fix that
    overturns a statement also corrects it. A task that resumes starts
    with the summary and the notes that `ultraclose.py args` read from the
    files of the task. `ultraclose.py` removes both files when it starts a
    task at the implementer, so each one is empty when no agent wrote its
    file after that start. The error, rejected, and unconverged results
    replace the notes with their reason.

    The defects of the result start as the list of the implementer. A task
    that resumes at a review round starts with an empty list, or with the
    list of its sync agent. Each fixer receives the list in the prompt,
    adds the defects that it found, and withdraws entries by number. On a
    landable result, the narrowing agent receives the list and adds its
    defects last. No agent copies the list, so no entry changes on the way
    to the orchestrator. Every result carries the list, whatever its
    status.
    """
    t = Task(given)
    resume = given["task"].get("resume")
    first = resume["round"] if resume else 1
    cap = resume["lastRound"] if resume else max(given["rounds"], first)
    out = {
        "title": t.title,
        "rounds": 0,
        "summary": resume["summary"] if resume else "",
        "notes": resume["notes"] if resume else "",
        "defects": [],
        "findings": [],
        "followups": [],
        "boundedReview": False,
    }
    relaunch = f"ultraclose.py args {t.ref}"
    if resume and first == cap:
        # A launch with --final ends with its first round. Its relaunch
        # takes the flag too, because a plain relaunch gives the task each
        # round up to the cap of the run.
        relaunch += " --final"

    def done(status, action=None, **extra):
        """End the launch. The action, the status, and the ref come first."""
        result = {"status": status, "ref": t.ref, **out, **extra}
        if action is None:
            if status == "approved":
                action = sentence(land_action(t))
            elif status == "landable":
                action = landable_action(t, result["followups"])
            elif status == "obsolete":
                action = close_action(t)
            else:
                action = note_action(t)
        if result["boundedReview"] and status in ("approved", "landable"):
            action += BOUNDED
        return {"action": action, **result}

    def failed(notes, command, **extra):
        """End a launch whose agent and its retry returned nothing."""
        return done("error", error_action(t, command), notes=notes, **extra)

    extra = ""
    if resume and resume.get("sync"):
        reason = resume["sync"]
        sync = yield from attempt(
            Call(f"sync {t.ref}", "sync", sync_prompt(t, reason, out), SYNC_SCHEMA)
        )
        if not sync:
            # The relaunch can wait for days, such as for the end of an outage,
            # so its command holds the reason itself.
            return failed(
                "the sync agent returned nothing",
                f"{relaunch} --sync {shlex.quote(reason)}",
            )
        out.update(
            summary=sync["summary"], notes=sync["notes"], defects=sync["defects"]
        )
        if sync["status"] != "synced":
            return done("abandoned")
        extra = f"""
This change passed adversarial review on an older {t.base}. {t.base} then gained commits from other tasks, and the branch stopped landing: {reason}
A sync agent merged {t.base} into the branch and adapted the change. Its report: {sync["report"]}
Review the whole diff against {t.base} again. Give the merge the most attention: {merge_faults(t)}.
"""
    elif not resume:
        impl = yield from attempt(
            Call(f"impl {t.ref}", "implementer", impl_prompt(t), IMPL_SCHEMA)
        )
        if not impl:
            return failed("the implementer returned nothing", relaunch)
        out.update(
            summary=impl["summary"], notes=impl["notes"], defects=impl["defects"]
        )
        if impl["status"] != "implemented":
            return done(impl["status"])

    rebutted = []
    # The bounded review before the cap that becomes the review of the next
    # round, in place of a new reviewer.
    carried = None
    # The merge field of the last fixer, for the review that follows it.
    merge = ""
    number = first
    while True:
        out["rounds"] = number
        review, carried = carried, None
        if not review:
            history = history_note(t, rebutted, True) if number > 1 else ""
            prompt = review_prompt(
                t, out["summary"], extra + history + merge_note(t, merge)
            )
            review = yield from attempt(
                Call(f"review {t.ref} r{number}", "reviewer", prompt, review_schema(t))
            )
            if not review:
                return failed(
                    f"the reviewer of round {number} returned nothing", relaunch
                )
        findings = review["findings"]
        if review["verdict"] == "reject":
            return done("rejected", notes=review["reject_reason"], findings=findings)
        if not findings:
            return done("approved")

        # The bounded cycle starts at the cap, and before the cap after a
        # round whose findings are all minor and none a regression.
        capped = number >= cap
        bounded = capped or settles(findings)
        fix = yield from attempt(
            Call(
                f"fix {t.ref} r{number}",
                "fixer",
                fix_prompt(t, number, findings, bounded, out),
                fix_schema(t),
            )
        )
        if not fix:
            return failed(
                f"the fixer of round {number} returned nothing",
                relaunch,
                findings=findings,
            )
        merge = fix["merge"]
        withdrawn = fix["withdrawn_defects"]
        kept = [d for n, d in enumerate(out["defects"], 1) if n not in withdrawn]
        out.update(
            summary=fix["summary"], notes=fix["notes"], defects=kept + fix["defects"]
        )
        if fix["gave_up"]:
            return done("abandoned", findings=findings)
        answers = {}
        for answer in fix["responses"]:
            answers.setdefault(answer["finding"], answer)
        for n, f in enumerate(findings, 1):
            if n in answers and answers[n]["action"] == "rebutted":
                rebutted.append(
                    f"- {f['location']}: {f['problem']}\n"
                    f"  Rebuttal: {answers[n]['detail']}"
                )
        number += 1
        if not bounded:
            continue

        # The bounded cycle: one bounded review of the exact fixes and of
        # the merge of the base branch that came with them, then land or
        # note. The bounded cycle at the cap is the final cycle, and there
        # the task lands when no open finding is a regression. Before the
        # cap, the task lands only when every open finding is minor and
        # none is a regression. Every other result before the cap becomes
        # the review of the next round.
        out.update(rounds=number, boundedReview=True)
        label = "final" if capped else f"r{number - 1} bounded"
        prompt = review_prompt(
            t,
            out["summary"],
            bounded_note(t, findings, merge) + history_note(t, rebutted, False),
        )
        final = yield from attempt(
            Call(f"review {t.ref} {label}", "reviewer", prompt, review_schema(t))
        )
        if not final and capped:
            return done(
                "unconverged",
                notes="the final reviewer returned nothing, so the findings of the last"
                " round stand unverified",
                findings=findings,
            )
        accepted = final and final["verdict"] != "reject"
        if accepted and not final["findings"]:
            return done("approved")
        landable = (
            accepted
            and final["improves_base"]
            and (
                not any(f["regression"] for f in final["findings"])
                if capped
                else settles(final["findings"])
            )
        )
        if landable:
            narrow = yield from attempt(
                Call(
                    f"narrow {t.ref}",
                    "narrow",
                    narrow_prompt(t, final["findings"], out),
                    NARROW_SCHEMA,
                )
            )
            if not narrow:
                return done(
                    "unconverged",
                    notes="the change is a strict improvement, but the narrowing agent"
                    " returned nothing",
                    findings=final["findings"],
                )
            out.update(
                summary=narrow["summary"],
                notes=narrow["notes"],
                defects=out["defects"] + narrow["defects"],
            )
            return done(
                "landable", findings=final["findings"], followups=narrow["followups"]
            )
        if capped:
            return done(
                "unconverged", notes=final["reject_reason"], findings=final["findings"]
            )
        # A bounded review that returned nothing leaves carried empty, so
        # the next round runs a full review.
        out["boundedReview"] = False
        carried = final
