"""The loop that reviews one aven task, and the prompts of its agents.

ultrareview.py runs review_task() through launch.py. The loop reviews the
task adversarially. Then it loops revision and review until a reviewer
has only minor findings or none, or the task reaches its cap. The agents
run one after another:

- A new adversarial reviewer per round.
- After a review that proposes to close the task, a challenger that tries
  to refute the close.
- A new reviser per round, which answers each finding in the aven task.
- At the cap, a reviser that applies only exact fixes, and one bounded
  review.

The input of the loop is the object that launch_input() of ultrareview.py
builds. Prompts must not state the round cap or say that a round is the
last. Agents that know the cap rush or soften their work near it.
"""

import json

from launch import Call, attempt

# The opening of each note that records a decision of the user.
# `ultrareview.py` writes those notes.
DECISION = "Review decision:"
# The opening of each note that records an answer of the orchestrator. The
# user did not see the question, so the note must not read as a decision of
# the user. `ultrareview.py` writes those notes.
ORCHESTRATOR = "Orchestrator answer:"


class Task:
    """The input of one launch, by the names that the prompts use."""

    def __init__(self, given):
        task = given["task"]
        resume = task.get("resume", {})
        self.run, self.repo, self.base = given["run"], given["repo"], given["base"]
        self.ref, self.title = task["ref"], task["title"]
        # The throwaway checkout of the base branch.
        self.wt = task["wt"]
        self.dir = task["dir"]
        self.history = f"{self.dir}/history.md"
        self.before = f"{self.dir}/before.md"
        self.scratch = f"{self.dir}/scratch"
        # A task that an earlier launch reviewed. The round field holds
        # the number of the next round, so the rounds of history.md
        # continue. The cap of each launch counts from its own first round.
        # `ultrareview.py` sets the rounds of each launch, and it passes 1
        # to a later launch that only applies answers and routed fixes.
        self.first = resume.get("round", 1)
        self.last = self.first + given["rounds"] - 1
        # The answers of the user that no launch has applied yet, each
        # with its question.
        self.answers = resume.get("answers", [])
        # The faults in the text of this task that the reviews of other
        # tasks found and that no launch has applied yet. Each holds the
        # ref of the task whose review found it, the fault, and the change.
        # An agent that reads a routed fix as an answer credits the user
        # with it. Later reviews then quote that claim as a decision of the
        # user, so the fixes come in a list of their own.
        self.routed = resume.get("fixes", [])
        # Whether a review already approved the task and this launch
        # applies only routed fixes to it. The reviser of the fixes then
        # decides whether a reviewer reads the task again.
        self.light = resume.get("light", False)
        # The questions of an earlier launch that the orchestrator answered
        # from the context of its session, each with its answer and its
        # reason. The user did not see them, so they come in a list of
        # their own, and no agent credits the user with one.
        self.orchestrated = resume.get("orchestrated", [])
        # The questions that an earlier launch asked the user, and the
        # titles of the issues that an earlier launch reported. No agent
        # raises one again.
        self.asked = resume.get("asked", [])
        self.reported = resume.get("reported", [])


# One question that only the user can answer. The orchestrator passes it
# to AskUserQuestion, which shows a header of 12 characters at most and
# 2 to 4 options. `ultrareview.py answer` closes each task that the
# closes field of the chosen option names. The kinds of a close are the
# keys of CLOSE_STATUS in ultrareview.py, so update both together.
QUESTION = {
    "type": "object",
    "properties": {
        "header": {
            "type": "string",
            "description": 'A label of 12 characters at most, such as "Scope" or "Retry policy"',
        },
        "question": {
            "type": "string",
            "minLength": 1,
            "description": "The whole question, with the facts that the user needs to decide. It must stand alone for a reader who sees nothing else.",
        },
        "options": {
            "type": "array",
            "description": "2 to 4 options that exclude each other. Put the option that you recommend first.",
            "items": {
                "type": "object",
                "properties": {
                    "label": {
                        "type": "string",
                        "minLength": 1,
                        "description": "1 to 5 words, without a (Recommended) mark, because the orchestrator adds that mark",
                    },
                    "description": {
                        "type": "string",
                        "description": "What the option means for the task, and its trade-off",
                    },
                    "closes": {
                        "type": "array",
                        "description": "One entry per open aven task that closes when the user picks this option. Empty for an option that closes no task.",
                        "items": {
                            "type": "object",
                            "properties": {
                                "ref": {
                                    "type": "string",
                                    "minLength": 1,
                                    "description": "The ref of the task that closes, such as APP-7KQ9",
                                },
                                "kind": {
                                    "type": "string",
                                    "enum": [
                                        "fixed",
                                        "duplicate",
                                        "invalid",
                                        "wontfix",
                                    ],
                                    "description": "fixed: a commit already resolved the fault. duplicate: another open task covers the same work. invalid: the task never described a real fault or gap. wontfix: the fault or the gap is real, and the work costs more than it returns.",
                                },
                                "duplicate_of": {
                                    "type": "string",
                                    "description": "For duplicate: the ref of the open task that survives. Otherwise empty.",
                                },
                            },
                            "required": ["ref", "kind", "duplicate_of"],
                        },
                    },
                },
                "required": ["label", "description", "closes"],
            },
        },
    },
    "required": ["header", "question", "options"],
}

# One issue outside the task. The user decides whether it becomes a task
# of its own, and the orchestrator files that task with the type as its
# label. The type enum holds the same types as TYPES in ultrareview.py,
# so update both together.
ISSUE = {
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
            "description": "Conventional Commits type of the change that closes the issue: fix for a defect, feat for a missing capability",
        },
        "description": {
            "type": "string",
            "minLength": 1,
            "description": "Markdown that follows the description template of rules.md for the type",
        },
        "split": {
            "type": "boolean",
            "description": "true when the issue is a second change that this task holds, false for a fault outside the task",
        },
    },
    "required": ["title", "type", "description", "split"],
}


def issues_field(which):
    return {
        "type": "array",
        "description": f"One entry per issue that {which}. Empty when you found none.",
        "items": ISSUE,
    }


# One fault in the text of another aven task, such as a wrong claim in
# its description, a stale title, or an epic description that misses a
# child. A fix to the text of a task is not a task of its own. So
# `ultrareview.py step` hands each fix to the review of that task, and
# it does not ask the user whether to file the fix.
FIXES = {
    "type": "array",
    "description": "One entry per fault in the text of another aven task. Empty when you found none.",
    "items": {
        "type": "object",
        "properties": {
            "ref": {
                "type": "string",
                "minLength": 1,
                "description": "The ref of the task whose text holds the fault, such as APP-7KQ9",
            },
            "problem": {
                "type": "string",
                "minLength": 1,
                "description": "The fault and its proof, so that a reader of that task alone can check it",
            },
            "fix": {
                "type": "string",
                "minLength": 1,
                "description": "The exact change to that task: the text to replace and its replacement, or the title, link, or epic to set",
            },
        },
        "required": ["ref", "problem", "fix"],
    },
}

FINDINGS = {
    "type": "array",
    "items": {
        "type": "object",
        "properties": {
            "severity": {"type": "string", "enum": ["blocker", "major", "minor"]},
            "location": {
                "type": "string",
                "description": "The part of the task, such as the title, a section of the description, a label, or a dependency",
            },
            "problem": {"type": "string"},
            "evidence": {
                "type": "string",
                "description": "Command output, a failing test, a file and line, or the reading that proves it",
            },
            "fix": {"type": "string", "description": "The exact change to the task"},
        },
        "required": ["severity", "location", "problem", "evidence", "fix"],
    },
}

CLOSE = {
    "type": "object",
    "description": "Only for the verdict close. Otherwise leave kind empty.",
    "properties": {
        "kind": {
            "type": "string",
            "enum": ["", "fixed", "duplicate", "invalid", "wontfix"],
            "description": "fixed: a commit already resolved the fault. duplicate: another open task covers the same work. invalid: the task never described a real fault or gap. wontfix: the fault or the gap is real, and the work costs more than it returns.",
        },
        "evidence": {
            "type": "string",
            "description": "The proof, such as the commit, the passing reproduction, or the reading. For wontfix: who meets the fault or the gap and how often, what happens when nobody does the work, and what the work costs to build and to maintain. The user decides from this text alone.",
        },
        "duplicate_of": {
            "type": "string",
            "description": "For duplicate: the ref of the open task that survives. Otherwise empty.",
        },
    },
    "required": ["kind", "evidence", "duplicate_of"],
}

REVIEW_SCHEMA = {
    "type": "object",
    "properties": {
        "verdict": {"type": "string", "enum": ["approve", "changes", "close"]},
        "findings": FINDINGS,
        "close": CLOSE,
        "issues": issues_field("you found and that the issues so far do not list"),
        "fixes": FIXES,
    },
    "required": ["verdict", "findings", "close", "issues", "fixes"],
}

CHALLENGE_SCHEMA = {
    "type": "object",
    "properties": {
        "upheld": {
            "type": "boolean",
            "description": "true only when you tried to refute the close and could not",
        },
        "evidence": {
            "type": "string",
            "description": "What you checked, and the proof of your answer",
        },
    },
    "required": ["upheld", "evidence"],
}

REVISE_SCHEMA = {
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
                    "action": {
                        "type": "string",
                        "enum": ["fixed", "rebutted", "asked"],
                    },
                    "detail": {
                        "type": "string",
                        "description": "What changed in the task, the evidence that the finding is wrong, or the question that it became",
                    },
                },
                "required": ["finding", "action", "detail"],
            },
        },
        "gave_up": {
            "type": "boolean",
            "description": "true when no edit can make the task sound, such as when its facts need a system that you cannot reach",
        },
        "summary": {
            "type": "string",
            "description": "What the task says as you leave it and what the review verified, in a few sentences",
        },
        "notes": {
            "type": "string",
            "description": "For gave_up: why, and what a later review must know. Otherwise empty.",
        },
        "questions": {
            "type": "array",
            "description": "Every question that is still open for the user as you leave the task: each open question so far that still stands, and each new one. Empty when none is open.",
            "items": QUESTION,
        },
        "proposal": {
            "type": "object",
            "description": "The change of status, priority, or project that the task needs. You never make that change yourself. Leave each field empty when the task needs no change.",
            "properties": {
                "status": {
                    "type": "string",
                    "enum": ["", "inbox", "backlog", "todo", "active"],
                },
                "priority": {
                    "type": "string",
                    "enum": ["", "none", "low", "medium", "high", "urgent"],
                },
                "project": {
                    "type": "string",
                    "description": "The key of the project that the task belongs to, or empty",
                },
                "reason": {"type": "string"},
            },
            "required": ["status", "priority", "project", "reason"],
        },
        "issues": issues_field(
            "you found in this round and that the issues so far do not list"
        ),
        "fixes": FIXES,
    },
    "required": [
        "responses",
        "gave_up",
        "summary",
        "notes",
        "questions",
        "proposal",
        "issues",
        "fixes",
    ],
}

# The result of the reviser of a light launch.
LIGHT_SCHEMA = {
    **REVISE_SCHEMA,
    "properties": {
        **REVISE_SCHEMA["properties"],
        "needs_review": {
            "type": "boolean",
            "description": "true when the listed fixes, with each one that an earlier agent already wrote into the task, make an implementer build or test something else than the approved task said",
        },
    },
    "required": [*REVISE_SCHEMA["required"], "needs_review"],
}


# The rules of every agent.
#
# The rule about the directory of a shell command keeps the main
# checkout clean. The shell of an agent starts each command in the
# directory where the session of the orchestrator started, which is the
# main checkout. A script that an agent runs from there writes its
# relative paths into the main checkout.
#
# The rule about another task names commands that print a part of it.
# Without them, agents read each linked task with --full, which prints
# every note.
#
# The rule about commands that run at the same time keeps the agents of
# a run inside the memory of the machine that they share.
#
# The rule about past sessions names the database that claude-audit
# writes. Without it, agents scan every saved transcript to count a kind
# of call. setup.md has the orchestrator load the database.
def checkout_rule(t):
    return f"- {t.wt} is a throwaway checkout of {t.base}, cut for this review. Build, test, and prototype only there, and use absolute paths under it. Nothing lands from it, so never commit there. Leave it clean: `cd {t.wt} && git status --porcelain` must print nothing when you return. Remove your changes with `git checkout -- .` and `git clean -fd` in that checkout, and in no other one. When a patch proves a claim, save it first with `cd {t.wt} && git diff > {t.scratch}/<name>.patch`, and name the file in your evidence."


def rules(t):
    return f"""
Ground rules:
- You work on the aven task {t.ref} and on no other task. aven is the task tracker of this project. Start each aven command with `cd {t.repo} && `. Read the task with `aven context {t.ref} --full`, which prints the description, the metadata, the links, and every note. The task changes between rounds, so read it again and do not trust an earlier copy. {t.before} holds the task as it was before this review.
- Of another task, read only what a claim depends on. `aven context {t.ref} --full` already prints the ref, the status, and the title of each linked task. Read the description of another task with `aven text get <ref> description`. When it is long, list its headings with `| grep '^## '`, and print one section with `| sed -n '/^## Root cause/,/^## /p'`. Read its notes only when a claim or a fix depends on them, with `aven context <ref>`, which prints the recent notes and lists the earlier ones.
{checkout_rule(t)}
- Never change files or git state in the main checkout {t.repo}. Other agents read it at the same time. Its files can differ from {t.base}, so read the code of {t.base} in the checkout above or with `git show {t.base}:<path>`.
- Your shell does not keep a `cd` from one command to the next. Each command starts in the directory where your session started, which can be the main checkout {t.repo}. So start every shell command with a `cd` to the directory that it works in, and name each script that you run and each file that a command writes with an absolute path.
- {t.run}/rules.md holds the rules of this project: how to build and test, what you must not run, and the conventions of its tasks. Read it before you start. Its rules override your defaults.
- Put probe files and other throwaway output in {t.scratch}/, never in the main checkout.
- Trust a cached result, because the tool already ran on the same inputs. Never pass `-count=1` or `--force`, clear a cache, or point a tool at a cache directory of your own only to get a fresh run. Never repeat a command whose inputs did not change. Run only the commands that can prove or refute a claim of the task, and do not run the whole test suite.
- Run at most two build, test, or probe commands at the same time. The commands of the agents that you start count toward these two. Every agent of this run shares the memory and the CPUs of this machine. Never create load on the machine to reproduce a failure. To reproduce a failure that appears only under load, repeat the test in sequence, or limit it to one CPU.
- To count the tool calls of past sessions, or to find their errors or their run times, query the `tool_calls` table of the SQLite database `$XDG_STATE_HOME/claude-audit/audit.db` with `sqlite3 -readonly`. Its columns include `tool`, `input`, `error`, `seconds`, `started_at`, `project`, `session_id`, and `agent_id`. `input` and `error` hold only the first 500 characters, and `seconds` includes the wait for an approval. Read a transcript only for text that the database does not hold, such as the full result of a call. Find the sessions in the database first, and read only their files, `~/.claude/projects/<project>/<session_id>*`. Never search the whole filesystem for a database or a session.
- Never run `git stash` in any form. All checkouts share one stash list.
- Never change the status, the priority, or the project of a task. Never create a task or a label, and never delete a note. The user decides each of these, and the orchestrator asks them.
- Never write a secret, such as a token or a password, into the task."""


def list_findings(findings):
    return "\n".join(
        f"{n}. [{f['severity']}] {f['location']}\n   Problem: {f['problem']}\n"
        f"   Evidence: {f['evidence']}\n   Fix: {f['fix']}"
        for n, f in enumerate(findings, 1)
    )


def list_closes(option):
    """The closes of an option.

    They belong in the list of questions, because a later reviser returns
    each question that is still open again.
    """
    return "".join(f" (closes {c['ref']} as {close_as(c)})" for c in option["closes"])


def list_questions(questions):
    lines = []
    for n, q in enumerate(questions, 1):
        options = " | ".join(o["label"] + list_closes(o) for o in q["options"])
        lines.append(f"{n}. {q['question']}\n   Options: {options}")
    return "\n".join(lines) or "none"


def listed(items):
    return "\n".join(f"- {x}" for x in items) or "none"


# Whom an agent credits with each change to the task. The routed fixes
# and the texts of earlier agents read like answers. An agent that
# credits the user with one writes a false decision of the user, and
# later reviews quote that claim as settled. An answer that names a new
# task, such as a split, does not leave a note. The launch that applies
# it drops it from the answers of later launches. So the sections of the
# history that list the applied answers also count.
def credit_rule(t, scope):
    return f"""Credit the user only with the notes that start with "{DECISION}", with the answers of the user that this prompt lists, and with the answers of the user that the `## Answers before round` sections of {t.history} list. Never write that the user decided, approved, answered, or supplied anything else, such as a fix from the review of another task, an answer of the orchestrator, or a text that an earlier agent wrote. Credit each answer of the orchestrator to the orchestrator of the review. This rule holds in {scope}."""


# What every agent learns about the decisions of the user and about the
# work of the earlier rounds. A reviewer that does not know an answer
# reports the settled point again, and the task then never converges.
def settled_note(t, current):
    orchestrated = answers = routed = ""
    if t.orchestrated:
        items = "\n".join(
            f"- Question: {a['question']}\n  Answer: {a['answer']}\n  Reason: {a['reason']}"
            for a in t.orchestrated
        )
        orchestrated = f"The orchestrator answered these questions of an earlier launch, and the user did not see them:\n{items}\n"
    if t.answers:
        items = "\n".join(
            f"- Question: {a['question']}\n  Answer: {a['answer']}" for a in t.answers
        )
        answers = f"The user answered these questions of an earlier launch:\n{items}\n"
    if t.routed:
        items = "\n".join(
            f"- From the review of {f['from']}: {f['problem']}\n  Change: {f['fix']}"
            for f in t.routed
        )
        routed = f"""
The reviews of other tasks found these faults in the text of this task, and each names its change:
{items}
These fixes are not decisions of the user. The user never saw them, and an agent found each one.
"""
    credit = credit_rule(
        t,
        f"the task, in {t.history}, in each result field, and in each fix that you return for another task",
    )
    reported = listed([*t.reported, *(i["title"] for i in current["issues"])])
    proposal = (
        json.dumps(current["proposal"], ensure_ascii=False)
        if current["proposal"]
        else "none"
    )
    return f"""
Decisions of the user: each note of the task that starts with "{DECISION}" records a decision of the user. Those decisions are settled. Do not question one, and do not ask for it again. The task must agree with each of them.
Answers of the orchestrator: each note of the task that starts with "{ORCHESTRATOR}" records an answer that the orchestrator of the review gave from the context of its session, such as a fact that the session checked or a decision that the user made elsewhere in the session. The user did not see the question. Treat each such answer as settled, unless a later note that starts with "{DECISION}" overturns it.
{orchestrated}{answers}{routed}
{credit}

Questions that this review asks the user, which are still open:
{list_questions(current["questions"])}

Questions that an earlier launch already asked the user:
{listed(t.asked)}

Issues outside the task that this review already reported:
{reported}

The proposal for the status, the priority, and the project so far: {proposal}
"""


# The rule for each agent whose result carries issues.
def issues_rule(t):
    return f"""
Issues outside the task: you might find a fault that the task does not cover, such as a wrong fact in a doc or a bug in code that you only read. Do not widen the task to cover it. Return it as one entry of issues with split set to false, and the user decides whether it becomes a task. The task can also hold a second change that an implementer cannot land together with the first one. Return that change as one entry of issues with split set to true, and leave its content in the task. Write each entry so that it stands alone for a reader who never saw this task, and follow the description template of rules.md for its type. State in the summary of its description who meets the fault or the gap, how often, and what happens when nobody does the work, so that the user can judge whether it is worth a task. Do not return an issue that the list of reported issues already holds.

Faults in other tasks: an issue is a fault that takes a change to code, config, or documentation in a repository. A fault in the text of another aven task is not an issue, because a task whose only work is to edit another task is never worth filing. Such faults include a wrong claim in its description, a stale title or scope, an epic description that misses a child, and a wrong link. Do not edit that task yourself. Return the fault as one entry of fixes, with the ref of that task, the fault and its proof, and the exact change. Only when you have a fix to return, read the notes of that task and the queued fixes of that task. This command prints the queued fixes, with the ref of that task for `<ref>`: `awk '/^## /{{p = $0 == "## <ref>"}} p' {t.run}/fixes.md`. It prints nothing when no fix is queued for that task. Do not read the rest of the file. The file lists each fix that a review already handed to a task of this run and that the task does not hold yet. Do not return a fix for a fault that the file or a note already names, even in other words."""


# What makes one solution better than another. The reviewer and the
# reviser share the rule, so that a reviser does not write a solution
# that the next reviewer rejects.
SIMPLEST_RULE = "The best solution is the simplest one that removes the root cause or reaches the goal, and that keeps the project easy to change for years. Judge simplicity by what the project maintains afterwards, not by the size of the diff: the concepts, options, special cases, dependencies, and copies of one fact that remain. A small patch that hides the symptom or adds a second way to do one thing is not simple. A general mechanism for a need that nobody has yet is not simple either. Follow the patterns that the project already uses, unless the pattern is the problem."


# What belongs in the description of a task. Every later agent and the
# implementer read the description in full. The reviewer and the reviser
# share the rule, so that no round adds text that the next one reports.
LENGTH_RULE = "The description holds only what an implementer needs to build and check the change. It leaves out how a review checked a fact, the output of a probe past the lines that prove the claim, a fact that another section already states, and the plan of another task. A link or a dependency names that task, and one line says what the order of the two tasks changes."


def review_prompt(t, summary, current, extra):
    return f"""You are an adversarial reviewer of one tracked task. Task {t.ref}: "{t.title}". An implementer will act on this task without you, so each wrong claim in it costs a failed attempt. A task that is not worth doing, or whose solution is more complex than its problem, costs more than a wrong claim, because the project then maintains the result. So judge the worth and the solution of the task before its details. Find what is wrong with the task. Assume that it has faults until you have checked.
{rules(t)}
- You are read-only on the task. Do not edit it, and do not add a note. A reviser applies your findings.
{settled_note(t, current)}
{f"The summary from the reviser that last changed the task: {summary}" if summary else ""}
{extra}
Review steps:
1. Observations. Read the task and each note. Read each linked task as far as a claim or a link of the task depends on it. Check each claim of fact against {t.base} and against the real system: each file and line, each quoted error or output, each version, and each statement about what the code does. Run the reproduction where you can. A claim that you did not check is not verified, so say what you ran or read.
2. Whether the task should stay open. Find out whether a commit already resolved the fault, whether another open task covers the same work (`aven search --limit 10 "<terms>"` finds candidates, prints the best matches first, and covers closed tasks too, so raise the limit only when a close match is at the end of the list), and whether the fault or the gap is real. Then judge whether the work is worth doing. Find out who meets the fault or the gap and how often, and what happens when nobody does the work. Weigh that against the cost to build the change and to maintain each option, dependency, special case, and test that it adds. An input that only a test or a review produces, and a need that nobody has yet, are weak grounds for work. When the task should close, return the verdict "close" with the kind and the proof. When only a part of the task is worth doing, report a finding that removes the rest. A request of the user that the task quotes settles that the user wants the goal. It does not settle that the proposed solution is right.
3. Root cause and solution. The task must name one proposed solution with acceptance criteria, and a task of the type fix must also name the root cause. Report a missing one as a finding. Check each present one: prove that the root cause explains each observation, and that the solution removes the fault or reaches the goal without a regression. Prototype the solution when a prototype is cheap. Read upstream docs and source for each fact about a dependency, and do not answer from memory.
   Then look for a better solution yourself, and do not rely on the Alternatives section of the task. Consider the removal of the code or the feature that causes the problem, the reuse of what the project already has, a fix or an option that upstream already offers, a config change, and a smaller change that gives most of the benefit. {SIMPLEST_RULE} Report a finding when another solution is better, and name it. Report a finding for each part of the solution that its goal does not require, with the removal of that part as the fix. Report a finding when the Alternatives section does not say what it costs to do nothing and why the simplest alternative loses.
4. Form. Check the title against the conventions of rules.md. Check the description against the template that rules.md gives for the type of the task: the summary before the first heading, and each section of the template under its heading and in its order. Report a missing summary, a missing, renamed, or misplaced section, and content under the wrong section. Check that the description stands alone: it must not depend on a session, a scratch path, a branch that no longer exists, or a note that contradicts it. Check the labels against `aven label list`, each dependency in both directions, each related link, and the epic. Check for a secret. {LENGTH_RULE} Report each passage that breaks this rule as a minor finding, with its removal or its shorter form as the fix. Keep the text of each of your fixes inside the rule too. A wrong status, priority, or project is a finding whose fix is a proposal, because the user decides those fields.
5. Open questions. List each decision that the task leaves to its implementer, stated or implied. The code, the docs, or the rules of the project answer most of them, and each such answer belongs in the task. Report a finding for each open question that those sources can answer, including a question that this review asks the user. Report a finding for each decision that only the user can make and that the open questions do not list yet.

Report only findings that require a change to the task, each with its location, the proof, and the exact fix. Leave out praise, restatements, and wording preferences. Severity: blocker for a wrong observation or a solution that does not work, major for a missing root cause, a missing or weaker solution, a solution that is more complex than its goal requires, a part that is not worth doing, an unanswered question, or a wrong link, and minor for a fault of form.
{issues_rule(t)}

Verdict:
- "approve" only when you have zero findings.
- "changes" when a reviser can repair the findings in the task.
- "close" only when the task should close as fixed, as a duplicate, as invalid, or as wontfix. Fill close with the kind and the proof. Still report each finding that you have."""


# What a reviewer after the first round learns about the earlier rounds.
# The afresh flag adds the sentence that asks for a new review of the
# whole task. Each loop round after the first one sets the flag.
# boundedNote limits the final review to the last fixes, so that review
# leaves the flag unset.
def history_note(t, rebutted, afresh):
    listed_rebuttals = "Rebuttals so far:\n" + "\n".join(rebutted) if rebutted else ""
    return f"""
Earlier review rounds already happened, and {t.history} records each finding with the answer of the reviser. Read it. Verify each claimed fix in the task. Do not raise a rebutted finding again unless the rebuttal is wrong, and then say why.{" Then review the whole task afresh, because edits introduce new faults." if afresh else ""}
{listed_rebuttals}
"""


# The scope of the final review: the findings of the last round and
# their exact fixes.
def bounded_note(findings):
    return f"""
This review is narrow. A reviser applied only the exact fixes of the findings below. Do not review the whole task again. In the review steps, check only these findings and what their fixes changed. Report a finding only when it is one of these findings and it is still open, or when one of these fixes introduced it.
{list_findings(findings)}
"""


def challenge_prompt(t, close):
    credit = credit_rule(t, f"{t.history} and in each result field")
    return f"""You defend one tracked task against a proposal to close it. Task {t.ref}: "{t.title}". A reviewer wants to close the task as {close_as(close)}. A wrong close loses the task, so try to refute the proposal. Assume that it is wrong until you have checked.
{rules(t)}
- You are read-only on the task. Do not edit it, and do not add a note.

{credit}

The proof of the reviewer:
{close["evidence"]}

Steps:
1. Read the task and each note.
2. Check the proof yourself. For "fixed", run the reproduction against {t.base}, and read the commit that the proof names. A fix of one case does not close a task that describes several. For "duplicate", read the other task, and check that it is open and that it covers every part of this task. For "invalid", try to reproduce the fault, and check whether the proof misreads the task. For "wontfix", a fault that reproduces does not refute the proposal, because the proposal accepts that the fault is real. Look instead for a benefit that the proof misses or a cost that it overstates, such as a user or a caller that meets the fault, a loss of data, a security risk, or another task that depends on this one.
3. Append a section to {t.history}, creating the file if it does not exist. Head it `## Close proposal`. Give the kind and the proof of the reviewer, then your answer and its proof.

Set upheld to true only when you tried to refute the proposal and could not. When any part of the task still stands, set it to false, and say which part. For "wontfix", a part stands only when you found concrete evidence that it is worth its cost. When the facts of the proof hold and only the judgment is open, set upheld to true, because the user then makes that judgment."""


# The rule for the text that a reviser writes. The rule does not name a
# skill, so a skill that changes, appears, or disappears does not need
# a change to this file.
WRITING_RULE = """
Writing: before you first edit the task, search the skills that your session lists for each skill that covers writing prose or filing a task. Load each skill that you find, and follow it for the text of the task. Where a skill and rules.md disagree, follow rules.md."""


def edit_rule(t):
    return f"""
How to change the task:
- Edit the description through a file. Run `cd {t.repo} && aven text get {t.ref} description --output {t.scratch}/description.md`, which prints the hash of the text. Edit that file. Then run `cd {t.repo} && aven text set {t.ref} description --file {t.scratch}/description.md --if-sha256 <hash>`. When aven refuses the hash, another edit changed the text, so read it again and repeat.
- Set the title with `aven edit {t.ref} --title`. Add a label with `--label` and remove one with `--remove-label`. Use only labels that `aven label list` prints.
- Change links with `aven dep add|remove`, `aven related add|remove`, and `aven epic add|remove`. These commands are the only ones with which you touch another task.
- The description is the source of truth. Give it the summary and the sections of the template that rules.md gives for the type of the task, in that order. When the task changes to another type, rewrite the description for the template of that type. {LENGTH_RULE} When a finding corrects a passage, replace the passage instead of adding text beside it. Under Alternatives, give the option to do nothing, with what it costs, and the simplest solution that you rejected, with the reason that it loses. Write each in one line. Add another rejected solution only when an implementer would otherwise try it. Keep the words of the user, and the lines of an error or an output that identify the fault, unless you prove them wrong.
- You cannot edit a note. When a note states something that is false or out of date, say so in the description, and name the fact that replaces it.
- Never write a path of {t.dir} or of {t.wt} into the task, because those directories do not outlive this review. Put the line that proves a claim into the task, and leave the rest of the evidence in {t.history}."""


ASK_RULE = """
Questions for the user: turn a finding into a question only when the code, the docs, and the rules of the project cannot settle it, such as a preference, a priority between two goals, a behavior of the product, or a risk to accept. Find the answer yourself first. Write the task for the option that you recommend, put that option first, and say in the task which part depends on the answer. Do not ask a question that the user already answered or that an earlier launch already asked.
Closes in an option: an option can close a task, such as another open task that covers a part of this one. List each such task in the closes field of the option, because the script closes only the tasks of that field when the user picks the option. For a duplicate, first check that the surviving task covers every part of the task that closes. Say in the description of the option which task closes and why. Never say that the user or the orchestrator closes a task by hand."""

PROPOSAL_RULE = """
Status, priority, and project: you never change these fields. When a finding shows that one of them is wrong, return the right value in proposal with the reason, and answer that finding as "fixed". Keep the proposal so far when it still holds. Propose a status only out of inbox, backlog, todo, and active, because a close goes through the reviewer."""


def revise_prompt(t, number, findings, exact, current):
    minimal = simplify = ""
    if exact:
        minimal = """
   Keep this pass minimal. Apply only the exact fix of each finding. Do not rewrite other parts of the task."""
    else:
        simplify = """
   Do not let the fixes of findings pile up in the solution. When a finding asks for another special case, option, or step, first check whether a simpler solution or a smaller scope makes the finding disappear."""
    return f"""You repair one tracked task after an adversarial review. Task {t.ref}: "{t.title}". A reviewer reported the findings below. An implementer will act on this task without you, so it must be true, complete, and able to stand alone.
{rules(t)}
{settled_note(t, current)}
The summary of the task so far:
{current["summary"] or "none"}

Findings:
{list_findings(findings)}

Steps:
1. Read the task, each note, and {t.history} when it exists, so that you know the task and the earlier rounds.
2. Check each finding against the code and the real system. Do not take the word of the reviewer. Answer each finding in one of three ways. Fix each finding that is right, in the task. Rebut a finding only when you can prove it wrong, and give that proof in the response detail. Ask the user only as the rule for questions says.{minimal}
3. When a finding asks for a root cause or a solution, do the investigation. Find the root cause in the code, prove it, compare the solutions, and write the best one with its acceptance criteria. {SIMPLEST_RULE} Each acceptance criterion must be a check that an implementer can run.{simplify}
4. Read the whole task again as its implementer. Check that it agrees with itself, with each decision of the user, and with the summary so far.
5. Append a section to {t.history}, creating the file if it does not exist. Head it `## Round {number}`. List each finding by its number, its severity in brackets, and its location, as the list of findings above starts it, such as `1. [minor] Title`. Follow it with the problem and your answer: fixed, rebutted, or asked, and the detail.
6. Return one response per finding.
7. Return the summary of the whole task as you leave it, not of this round alone: what the task now says, and what the review verified.
8. Return in questions every question that is still open for the user. Drop a question that a fix settled.
{WRITING_RULE}
{edit_rule(t)}
{ASK_RULE}
{PROPOSAL_RULE}
{issues_rule(t)}

If no edit can make the task sound, set gave_up to true and explain in notes instead of forcing the review through."""


def answers_prompt(t, current):
    """The prompt of the reviser that works before the first review of a launch.

    It applies the answers and the routed fixes.
    """
    work, origin = [], ""
    if t.answers:
        work.append("the answers of the user")
        origin += "An earlier launch of this review asked the user questions, and the user answered. "
    if t.orchestrated:
        work.append("the answers of the orchestrator")
        origin += "The orchestrator of the review answered questions of an earlier launch from the context of its session. "
    if t.routed:
        work.append("the fixes that the reviews of other tasks found")
        origin += "The reviews of other tasks found faults in the text of this task. "
    applying = " and ".join(work)
    light = ""
    if t.light:
        light = """
7. A review already approved this task, and only the fixes are new. So change only what they require. Then judge the effect of all the listed fixes on the approved task. Include each fix that an earlier agent with your assignment already wrote into the task, because no reviewer has read its change. Set needs_review to true when the fixes make an implementer build or test something else than the approved task said, such as after a change of the root cause, of the proposed solution, or of what an acceptance criterion checks. A reviewer then reviews the task again. Set it to false when the work remains the same, such as after a change of wording, of a reference to another task, or of a detail that the work does not depend on, and when no fix holds."""
    return f"""You apply {applying} to one tracked task. Task {t.ref}: "{t.title}". {origin}An implementer will act on this task without you, so the task must state each decision and carry each fix that holds.
{rules(t)}
{settled_note(t, current)}
Steps:
1. Read the task, each note, and {t.history} when it exists.
2. An earlier agent with your assignment might have stopped in the middle of its work. So check first which decisions and fixes the task already holds, and do not write one twice.
3. Check each fix from the review of another task against the code and the task, as you check a finding. Several fixes can name the same fault in other words, so compare them first, and make one change that settles all of them. Apply each fix that holds. Write each decision of the user and each answer of the orchestrator into the task where it applies, such as in the proposed solution and in the acceptance criteria. Credit each answer of the orchestrator to the orchestrator, never to the user. Remove each sentence that says a part depends on an answer that the user or the orchestrator has now given. When an answer names a new task that took over a part of this task, remove that part, and link the two tasks with `aven related add`.
4. Follow each consequence of the decisions and the fixes through the task: the root cause, the solution, the alternatives, and the links.
5. Append a section to {t.history}, creating the file if it does not exist. Head it `## Answers before round {t.first}`. List each question with the answer of the user and with what you changed. List each answer of the orchestrator under a `### Answers of the orchestrator` heading, with its reason and with what you changed. List each fix with the ref of the review that found it and with what you changed, or with the proof that rebuts the fix.
6. Return an empty list of responses. Return the summary of the whole task as you leave it. Return in questions only the questions that the answers left open or raised.{light}
{WRITING_RULE}
{edit_rule(t)}
{ASK_RULE}
{PROPOSAL_RULE}
{issues_rule(t)}"""


UNPROVEN = "A reviewer proposed to close the task and gave no complete proof."


def closes(review):
    """Whether a review proposes a close with its whole proof.

    A reviewer can return the verdict close and leave the proof out. The
    user cannot decide such a close, so the loop treats it as refuted.
    """
    close = review["close"]
    return bool(
        review["verdict"] == "close"
        and close["kind"]
        and close["evidence"]
        and (close["kind"] != "duplicate" or close["duplicate_of"])
    )


def survivor_of(d):
    """The surviving task of a proposed close, or an empty string.

    An agent can fill duplicate_of for a close of another kind by mistake.
    Such a close has no surviving task.
    """
    return (d.get("duplicate_of") or "") if d["kind"] == "duplicate" else ""


def close_as(d):
    """The kind of a proposed close, with the surviving task of a duplicate."""
    survivor = survivor_of(d)
    return d["kind"] + (f" of {survivor}" if survivor else "")


def serious(findings):
    """The findings that buy another round.

    Minor findings are faults of form, so they do not buy a round of their
    own.
    """
    return [f for f in findings if f["severity"] != "minor"]


def review_task(given):
    """Yield each agent of one launch, and return the result of the launch.

    The result holds the open findings of a task that did not converge, and
    the minor findings of a final review that settled the task. history.md
    holds every other finding. The applied field says whether the reviser
    of the answers and the routed fixes finished. When a later agent then
    ends the launch in an error, ultrareview.py does not pass the answers
    to the relaunch again, and the relaunch runs a reviewer.
    """
    t = Task(given)
    out = {
        "title": t.title,
        "rounds": t.first - 1,
        "applied": False,
        "summary": "",
        "notes": "",
        "questions": [],
        "close": None,
        "proposal": None,
        "issues": [],
        "fixes": [],
        "findings": [],
    }

    def done(status, **extra):
        return {"ref": t.ref, "status": status, **out, **extra}

    def failed(who):
        """End the launch after an agent and its retry returned nothing.

        The result keeps what the earlier agents returned.
        """
        return done("error", notes=f"{who} returned nothing")

    def settled(**extra):
        """End a review whose findings are all minor or none."""
        return done("needs-user" if out["questions"] else "approved", **extra)

    def add_reported(result):
        """Add the issues and the fixes of one agent to the result.

        The prompts ask for new entries only, and the function drops an
        entry that an agent repeats. A fix to this task itself belongs in
        the findings, so the function drops that too.
        """
        for issue in result["issues"]:
            known = {x.lower() for x in t.reported}
            known |= {i["title"].lower() for i in out["issues"]}
            if issue["title"].lower() not in known:
                out["issues"].append(issue)
        for fix in result["fixes"]:
            ref = fix["ref"].upper()
            if ref != t.ref.upper() and not any(
                f["ref"].upper() == ref and f["problem"] == fix["problem"]
                for f in out["fixes"]
            ):
                out["fixes"].append(fix)

    def revised(result):
        """Take what a reviser returns.

        Its questions replace the open questions, because a fix can settle
        one. AskUserQuestion takes 2 to 4 options, so the function drops a
        question with fewer options and the options after the fourth one.
        """
        out["summary"] = result["summary"]
        out["questions"] = [
            {**q, "options": q["options"][:4]}
            for q in result["questions"]
            if len(q["options"]) >= 2
        ]
        proposal = result["proposal"]
        if proposal["status"] or proposal["priority"] or proposal["project"]:
            out["proposal"] = proposal
        add_reported(result)

    def challenge(close, label):
        """Ask a challenger to refute the close that a reviewer proposes."""
        # The challenger runs on the model of the reviewer role.
        prompt = challenge_prompt(t, close)
        return attempt(
            Call(f"challenge {t.ref} {label}", "reviewer", prompt, CHALLENGE_SCHEMA)
        )

    if t.answers or t.orchestrated or t.routed:
        applied = yield from attempt(
            Call(
                f"answers {t.ref}",
                "reviser",
                answers_prompt(t, out),
                LIGHT_SCHEMA if t.light else REVISE_SCHEMA,
            )
        )
        if not applied:
            return failed("the reviser that applies the answers and the fixes")
        revised(applied)
        out["applied"] = True
        # The unreviewed field marks the result of a launch that ends here,
        # before a reviewer runs. ultrareview.py reads the field, so that
        # the note on the task does not claim another review and the open
        # proposal of the earlier review stands.
        if applied["gave_up"]:
            return done("unconverged", notes=applied["notes"], unreviewed=True)
        if t.light and not applied["needs_review"]:
            return settled(unreviewed=True)

    rebutted = []
    number = t.first
    while True:
        out["rounds"] = number
        history = history_note(t, rebutted, True) if number > 1 else ""
        review = yield from attempt(
            Call(
                f"review {t.ref} r{number}",
                "reviewer",
                review_prompt(t, out["summary"], out, history),
                REVIEW_SCHEMA,
            )
        )
        if not review:
            return failed(f"the reviewer of round {number}")
        add_reported(review)
        capped = number >= t.last
        findings, close = review["findings"], review["close"]
        refuted = False
        if review["verdict"] == "close" and not closes(review):
            refuted = True
            rebutted.append(f"- {UNPROVEN}")
        elif review["verdict"] == "close":
            answer = yield from challenge(close, f"r{number}")
            if not answer:
                return failed(f"the challenger of round {number}")
            if answer["upheld"]:
                return done("close", close=close)
            refuted = True
            rebutted.append(
                f"- A reviewer proposed to close the task as {close_as(close)}:"
                f" {close['evidence']}\n  Refutation: {answer['evidence']}"
            )
        if not findings:
            if not refuted:
                return settled()
            # The reviewer wanted a close and did not report a finding. So
            # the task still lacks a review as a task that remains open, and
            # another round gives it one.
            if capped:
                return done(
                    "unconverged",
                    notes="A reviewer proposed to close the task, and the proposal did"
                    " not hold. No reviewer has then reviewed the task as one that"
                    " stays open.",
                )
            number += 1
            continue
        # A round with only minor findings settles after its reviser applies
        # their exact fixes. A refuted close keeps the loop, because the
        # task still lacks a review as a task that remains open.
        minor_only = not refuted and not serious(findings)

        revision = yield from attempt(
            Call(
                f"revise {t.ref} r{number}",
                "reviser",
                revise_prompt(t, number, findings, capped or minor_only, out),
                REVISE_SCHEMA,
            )
        )
        if not revision:
            return failed(f"the reviser of round {number}")
        revised(revision)
        if revision["gave_up"]:
            return done("unconverged", notes=revision["notes"], findings=findings)
        answers = {}
        for answer in revision["responses"]:
            answers.setdefault(answer["finding"], answer)
        for n, f in enumerate(findings, 1):
            if n in answers and answers[n]["action"] == "rebutted":
                rebutted.append(
                    f"- {f['location']}: {f['problem']}\n"
                    f"  Rebuttal: {answers[n]['detail']}"
                )
        if minor_only:
            return settled()
        number += 1
        if not capped:
            continue

        # The cap: one bounded review of the exact fixes, then settle or
        # note.
        out["rounds"] = number
        note = bounded_note(findings) + history_note(t, rebutted, False)
        final = yield from attempt(
            Call(
                f"review {t.ref} final",
                "reviewer",
                review_prompt(t, out["summary"], out, note),
                REVIEW_SCHEMA,
            )
        )
        if not final:
            return done(
                "unconverged",
                notes="The final reviewer returned nothing, so the findings of the last"
                " round stand unverified.",
                findings=findings,
            )
        add_reported(final)
        findings, close = final["findings"], final["close"]
        if final["verdict"] == "close" and not closes(final):
            return done("unconverged", notes=UNPROVEN, findings=findings)
        if final["verdict"] == "close":
            answer = yield from challenge(close, "final")
            if answer and answer["upheld"]:
                return done("close", close=close)
            refutation = (
                f"A challenger refuted the proposal: {answer['evidence']}"
                if answer
                else "The challenger returned nothing."
            )
            return done(
                "unconverged",
                notes="The final reviewer proposed to close the task as"
                f" {close_as(close)}: {close['evidence']} {refutation}",
                findings=findings,
            )
        if not serious(findings):
            return settled(findings=findings)
        return done("unconverged", findings=findings)
