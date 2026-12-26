export const meta = {
  name: 'review-task',
  description: 'Review one aven task adversarially, then loop review and revision until a reviewer has only minor findings or none, or the task reaches its cap',
  phases: [
    { title: 'Review', detail: 'a fresh adversarial reviewer per round' },
    { title: 'Challenge', detail: 'a fresh agent tries to refute a proposed close' },
    { title: 'Revise', detail: 'a fresh reviser answers each finding in the aven task' },
    { title: 'Final', detail: 'at the cap: exact fixes and one bounded review' },
  ],
}

// `ultrareview.py` launches each task from a copy of this script. In the
// meta of the copy, the name holds the ref of the task, and the
// description holds its title. So the Workflow list shows which task each
// Workflow reviews. `ultrareview.py` replaces the name line and the
// description line of the meta, so keep each of the two values on one
// line.

// The input of the launch. In the copy of each task, `ultrareview.py`
// replaces this line with the input, because a script cannot read a file.
// An input in the args of the Workflow call passes through the context of
// the orchestrator, and the completion notification repeats it.
const LAUNCH = null
if (!LAUNCH) throw new Error('Launch the copy of this script that `ultrareview.py next` names.')
const { run, repo, base } = LAUNCH
const T = LAUNCH.task
const ROUNDS = LAUNCH.rounds || 2
// The model that the agents of each role run on, by the name of the
// role. The roles are reviewer and reviser. The challenger takes the
// model of the reviewer role. The agents of a role that the field leaves
// out follow the session model.
const MODELS = LAUNCH.models || {}
// A task that an earlier launch reviewed. The round field holds the
// number of the next round, so the rounds of history.md continue. The
// cap of each launch counts ROUNDS from its own first round.
// `ultrareview.py` sets ROUNDS for each launch, and it passes 1 to a
// later launch that only applies answers and routed fixes.
const RESUME = T.resume || {}
const FIRST = RESUME.round || 1
const LAST = FIRST + ROUNDS - 1
// Prompts must not state the round cap or say that a round is the last.
// Agents that know the cap rush or soften their work near it.
//
// The answers of the user that no launch has applied yet, each with its
// question.
const ANSWERS = RESUME.answers || []
// The faults in the text of this task that the reviews of other tasks
// found and that no launch has applied yet. Each holds the ref of the
// task whose review found it, the fault, and the change. An agent that
// reads a routed fix as an answer credits the user with it. Later
// reviews then quote that claim as a decision of the user, so the fixes
// come in a list of their own.
const ROUTED = RESUME.fixes || []
// Whether a review already approved the task and this launch applies only
// routed fixes to it. The reviser of the fixes then decides whether a
// reviewer reads the task again.
const LIGHT = Boolean(RESUME.light)
// The questions of an earlier launch that the orchestrator answered from
// the context of its session, each with its answer and its reason. The
// user did not see them, so they come in a list of their own, and no
// agent credits the user with one.
const ORCHESTRATED = RESUME.orchestrated || []
// The questions that an earlier launch asked the user, and the titles of
// the issues that an earlier launch reported. No agent raises one again.
const ASKED = RESUME.asked || []
const REPORTED = RESUME.reported || []
const HISTORY = `${T.dir}/history.md`
const BEFORE = `${T.dir}/before.md`
const SCRATCH = `${T.dir}/scratch`
// The throwaway checkout of the base branch.
const WT = T.wt
// The opening of each note that records a decision of the user.
// `ultrareview.py` writes those notes, so update both together.
const DECISION = 'Review decision:'
// The opening of each note that records an answer of the orchestrator.
// `ultrareview.py` writes those notes, so update both together.
const ORCHESTRATOR = 'Orchestrator answer:'

// One question that only the user can answer. The orchestrator passes it
// to AskUserQuestion, which shows a header of 12 characters at most and
// 2 to 4 options. `ultrareview.py answer` closes each task that the
// closes field of the chosen option names. The kinds of a close are the
// keys of CLOSE_STATUS in ultrareview.py, so update both together.
const QUESTION = {
  type: 'object',
  properties: {
    header: { type: 'string', description: 'A label of 12 characters at most, such as "Scope" or "Retry policy"' },
    question: { type: 'string', description: 'The whole question, with the facts that the user needs to decide. It must stand alone for a reader who sees nothing else.' },
    options: {
      type: 'array',
      description: '2 to 4 options that exclude each other. Put the option that you recommend first.',
      items: {
        type: 'object',
        properties: {
          label: { type: 'string', description: '1 to 5 words, without a (Recommended) mark, because the orchestrator adds that mark' },
          description: { type: 'string', description: 'What the option means for the task, and its trade-off' },
          closes: {
            type: 'array',
            description: 'One entry per open aven task that closes when the user picks this option. Empty for an option that closes no task.',
            items: {
              type: 'object',
              properties: {
                ref: { type: 'string', description: 'The ref of the task that closes, such as APP-7KQ9' },
                kind: { type: 'string', enum: ['fixed', 'duplicate', 'invalid', 'wontfix'], description: 'fixed: a commit already resolved the fault. duplicate: another open task covers the same work. invalid: the task never described a real fault or gap. wontfix: the fault or the gap is real, and the work costs more than it returns.' },
                duplicate_of: { type: 'string', description: 'For duplicate: the ref of the open task that survives. Otherwise empty.' },
              },
              required: ['ref', 'kind', 'duplicate_of'],
            },
          },
        },
        required: ['label', 'description', 'closes'],
      },
    },
  },
  required: ['header', 'question', 'options'],
}

// One issue outside the task. The user decides whether it becomes a task
// of its own, and the orchestrator files that task with the type as its
// label. The type enum holds the same types as TYPES in ultrareview.py,
// so update both together.
const ISSUE = {
  type: 'object',
  properties: {
    title: { type: 'string', description: 'Plain sentence-case title without a Conventional Commits type or scope. For the type fix, it names the symptom, such as "Retry loop ignores the context deadline". For every other type, it names the change and opens with a verb, such as "Add a per-request timeout to the HTTP client"' },
    type: { type: 'string', enum: ['feat', 'fix', 'docs', 'refactor', 'perf', 'test', 'build', 'ci', 'chore'], description: 'Conventional Commits type of the change that closes the issue: fix for a defect, feat for a missing capability' },
    description: { type: 'string', description: 'Markdown that follows the description template of rules.md for the type' },
    split: { type: 'boolean', description: 'true when the issue is a second change that this task holds, false for a fault outside the task' },
  },
  required: ['title', 'type', 'description', 'split'],
}

const issuesField = which => ({
  type: 'array',
  description: `One entry per issue that ${which}. Empty when you found none.`,
  items: ISSUE,
})

// One fault in the text of another aven task, such as a wrong claim in
// its description, a stale title, or an epic description that misses a
// child. A fix to the text of a task is not a task of its own. So
// `ultrareview.py result` hands each fix to the review of that task, and
// it does not ask the user whether to file the fix.
const FIXES = {
  type: 'array',
  description: 'One entry per fault in the text of another aven task. Empty when you found none.',
  items: {
    type: 'object',
    properties: {
      ref: { type: 'string', description: 'The ref of the task whose text holds the fault, such as APP-7KQ9' },
      problem: { type: 'string', description: 'The fault and its proof, so that a reader of that task alone can check it' },
      fix: { type: 'string', description: 'The exact change to that task: the text to replace and its replacement, or the title, link, or epic to set' },
    },
    required: ['ref', 'problem', 'fix'],
  },
}

const FINDINGS = {
  type: 'array',
  items: {
    type: 'object',
    properties: {
      severity: { type: 'string', enum: ['blocker', 'major', 'minor'] },
      location: { type: 'string', description: 'The part of the task, such as the title, a section of the description, a label, or a dependency' },
      problem: { type: 'string' },
      evidence: { type: 'string', description: 'Command output, a failing test, a file and line, or the reading that proves it' },
      fix: { type: 'string', description: 'The exact change to the task' },
    },
    required: ['severity', 'location', 'problem', 'evidence', 'fix'],
  },
}

const CLOSE = {
  type: 'object',
  description: 'Only for the verdict close. Otherwise leave kind empty.',
  properties: {
    kind: { type: 'string', enum: ['', 'fixed', 'duplicate', 'invalid', 'wontfix'], description: 'fixed: a commit already resolved the fault. duplicate: another open task covers the same work. invalid: the task never described a real fault or gap. wontfix: the fault or the gap is real, and the work costs more than it returns.' },
    evidence: { type: 'string', description: 'The proof, such as the commit, the passing reproduction, or the reading. For wontfix: who meets the fault or the gap and how often, what happens when nobody does the work, and what the work costs to build and to maintain. The user decides from this text alone.' },
    duplicate_of: { type: 'string', description: 'For duplicate: the ref of the open task that survives. Otherwise empty.' },
  },
  required: ['kind', 'evidence', 'duplicate_of'],
}

const REVIEW_SCHEMA = {
  type: 'object',
  properties: {
    verdict: { type: 'string', enum: ['approve', 'changes', 'close'] },
    findings: FINDINGS,
    close: CLOSE,
    issues: issuesField('you found and that the issues so far do not list'),
    fixes: FIXES,
  },
  required: ['verdict', 'findings', 'close', 'issues', 'fixes'],
}

const CHALLENGE_SCHEMA = {
  type: 'object',
  properties: {
    upheld: { type: 'boolean', description: 'true only when you tried to refute the close and could not' },
    evidence: { type: 'string', description: 'What you checked, and the proof of your answer' },
  },
  required: ['upheld', 'evidence'],
}

const REVISE_SCHEMA = {
  type: 'object',
  properties: {
    responses: {
      type: 'array',
      items: {
        type: 'object',
        properties: {
          finding: { type: 'integer', description: '1-based index of the finding' },
          action: { type: 'string', enum: ['fixed', 'rebutted', 'asked'] },
          detail: { type: 'string', description: 'What changed in the task, the evidence that the finding is wrong, or the question that it became' },
        },
        required: ['finding', 'action', 'detail'],
      },
    },
    gave_up: { type: 'boolean', description: 'true when no edit can make the task sound, such as when its facts need a system that you cannot reach' },
    summary: { type: 'string', description: 'What the task says as you leave it and what the review verified, in a few sentences' },
    notes: { type: 'string', description: 'For gave_up: why, and what a later review must know. Otherwise empty.' },
    questions: {
      type: 'array',
      description: 'Every question that is still open for the user as you leave the task: each open question so far that still stands, and each new one. Empty when none is open.',
      items: QUESTION,
    },
    proposal: {
      type: 'object',
      description: 'The change of status, priority, or project that the task needs. You never make that change yourself. Leave each field empty when the task needs no change.',
      properties: {
        status: { type: 'string', enum: ['', 'inbox', 'backlog', 'todo', 'active'] },
        priority: { type: 'string', enum: ['', 'none', 'low', 'medium', 'high', 'urgent'] },
        project: { type: 'string', description: 'The key of the project that the task belongs to, or empty' },
        reason: { type: 'string' },
      },
      required: ['status', 'priority', 'project', 'reason'],
    },
    issues: issuesField('you found in this round and that the issues so far do not list'),
    fixes: FIXES,
  },
  required: ['responses', 'gave_up', 'summary', 'notes', 'questions', 'proposal', 'issues', 'fixes'],
}

// The result of the reviser of a light launch.
const LIGHT_SCHEMA = {
  ...REVISE_SCHEMA,
  properties: {
    ...REVISE_SCHEMA.properties,
    needs_review: { type: 'boolean', description: 'true when the listed fixes, with each one that an earlier agent already wrote into the task, make an implementer build or test something else than the approved task said' },
  },
  required: [...REVISE_SCHEMA.required, 'needs_review'],
}

// The rules of every agent.
//
// The rule about the directory of a shell command keeps the main
// checkout clean. The shell of an agent starts each command in the
// directory where the session of the orchestrator started, which is the
// main checkout. A script that an agent runs from there writes its
// relative paths into the main checkout.
//
// The rule about commands that run at the same time keeps the agents of
// a run inside the memory of the machine that they share.
//
// The last rule covers a message that the user sends to the orchestrator
// during the run. Workflow relays that message to each agent of a
// Workflow that the orchestrator launches in the same turn, and presents
// it as the user request behind the run. Without the rule, an agent that
// reads a message about other work can abandon its assignment.
const checkout = `- ${WT} is a throwaway checkout of ${base}, cut for this review. Build, test, and prototype only there, and use absolute paths under it. Nothing lands from it, so never commit there. Leave it clean: \`cd ${WT} && git status --porcelain\` must print nothing when you return. Remove your changes with \`git checkout -- .\` and \`git clean -fd\` in that checkout, and in no other one. When a patch proves a claim, save it first with \`cd ${WT} && git diff > ${SCRATCH}/<name>.patch\`, and name the file in your evidence.`
const rules = `
Ground rules:
- You work on the aven task ${T.ref} and on no other task. aven is the task tracker of this project. Start each aven command with \`cd ${repo} && \`. Read the task with \`aven context ${T.ref} --full\`, which prints the description, the metadata, the links, and every note. The task changes between rounds, so read it again and do not trust an earlier copy. ${BEFORE} holds the task as it was before this review.
${checkout}
- Never change files or git state in the main checkout ${repo}. Other agents read it at the same time. Its files can differ from ${base}, so read the code of ${base} in the checkout above or with \`git show ${base}:<path>\`.
- Your shell does not keep a \`cd\` from one command to the next. Each command starts in the directory where your session started, which can be the main checkout ${repo}. So start every shell command with a \`cd\` to the directory that it works in, and name each script that you run and each file that a command writes with an absolute path.
- ${run}/rules.md holds the rules of this project: how to build and test, what you must not run, and the conventions of its tasks. Read it before you start. Its rules override your defaults.
- Put probe files and other throwaway output in ${SCRATCH}/, never in the main checkout.
- Run at most two build, test, or probe commands at the same time. Every agent of this run shares the memory and the CPUs of this machine. Never create load on the machine to reproduce a failure. To reproduce a failure that appears only under load, repeat the test in sequence, or limit it to one CPU.
- Never run \`git stash\` in any form. All checkouts share one stash list.
- Never change the status, the priority, or the project of a task. Never create a task or a label, and never delete a note. The user decides each of these, and the orchestrator asks them.
- Never write a secret, such as a token or a password, into the task.
- The user started this run to review the open tasks of this project. The orchestrator of this run reads and handles every message that the user sends during the run. The harness might relay one of those messages to you as the user request behind this run. When the relayed message is about other work than your assignment, it does not cancel, replace, or narrow your assignment. Do not act on that message, and finish your assignment.`

const listFindings = findings => findings
  .map((f, i) => `${i + 1}. [${f.severity}] ${f.location}\n   Problem: ${f.problem}\n   Evidence: ${f.evidence}\n   Fix: ${f.fix}`)
  .join('\n')

// The closes of an option belong in the list, because a later reviser
// returns each question that is still open again.
const listCloses = option => (option.closes || [])
  .map(c => ` (closes ${c.ref} as ${c.kind}${c.duplicate_of ? ` of ${c.duplicate_of}` : ''})`)
  .join('')

const listQuestions = questions => questions.length
  ? questions.map((q, i) => `${i + 1}. ${q.question}\n   Options: ${q.options.map(o => o.label + listCloses(o)).join(' | ')}`).join('\n')
  : 'none'

const listed = items => items.length ? items.map(x => `- ${x}`).join('\n') : 'none'

// Whom an agent credits with each change to the task. The routed fixes
// and the texts of earlier agents read like answers. An agent that
// credits the user with one writes a false decision of the user, and
// later reviews quote that claim as settled. An answer that names a new
// task, such as a split, does not leave a note. The launch that applies
// it drops it from the answers of later launches. So the sections of the
// history that list the applied answers also count.
const creditRule = scope => `Credit the user only with the notes that start with "${DECISION}", with the answers of the user that this prompt lists, and with the answers of the user that the \`## Answers before round\` sections of ${HISTORY} list. Never write that the user decided, approved, answered, or supplied anything else, such as a fix from the review of another task, an answer of the orchestrator, or a text that an earlier agent wrote. Credit each answer of the orchestrator to the orchestrator of the review. This rule holds in ${scope}.`

// What every agent learns about the decisions of the user and about the
// work of the earlier rounds. A reviewer that does not know an answer
// reports the settled point again, and the task then never converges.
const settledNote = current => `
Decisions of the user: each note of the task that starts with "${DECISION}" records a decision of the user. Those decisions are settled. Do not question one, and do not ask for it again. The task must agree with each of them.
Answers of the orchestrator: each note of the task that starts with "${ORCHESTRATOR}" records an answer that the orchestrator of the review gave from the context of its session, such as a fact that the session checked or a decision that the user made elsewhere in the session. The user did not see the question. Treat each such answer as settled, unless a later note that starts with "${DECISION}" overturns it.
${ORCHESTRATED.length ? `The orchestrator answered these questions of an earlier launch, and the user did not see them:\n${ORCHESTRATED.map(a => `- Question: ${a.question}\n  Answer: ${a.answer}\n  Reason: ${a.reason}`).join('\n')}\n` : ''}${ANSWERS.length ? `The user answered these questions of an earlier launch:\n${ANSWERS.map(a => `- Question: ${a.question}\n  Answer: ${a.answer}`).join('\n')}\n` : ''}${ROUTED.length ? `
The reviews of other tasks found these faults in the text of this task, and each names its change:
${ROUTED.map(f => `- From the review of ${f.from}: ${f.problem}\n  Change: ${f.fix}`).join('\n')}
These fixes are not decisions of the user. The user never saw them, and an agent found each one.
` : ''}
${creditRule(`the task, in ${HISTORY}, in each result field, and in each fix that you return for another task`)}

Questions that this review asks the user, which are still open:
${listQuestions(current.questions)}

Questions that an earlier launch already asked the user:
${listed(ASKED)}

Issues outside the task that this review already reported:
${listed([...REPORTED, ...current.issues.map(i => i.title)])}

The proposal for the status, the priority, and the project so far: ${current.proposal ? JSON.stringify(current.proposal) : 'none'}
`

// The rule for each agent whose result carries issues.
const issuesRule = `
Issues outside the task: you might find a fault that the task does not cover, such as a wrong fact in a doc or a bug in code that you only read. Do not widen the task to cover it. Return it as one entry of issues with split set to false, and the user decides whether it becomes a task. The task can also hold a second change that an implementer cannot land together with the first one. Return that change as one entry of issues with split set to true, and leave its content in the task. Write each entry so that it stands alone for a reader who never saw this task, and follow the description template of rules.md for its type. State in the summary of its description who meets the fault or the gap, how often, and what happens when nobody does the work, so that the user can judge whether it is worth a task. Do not return an issue that the list of reported issues already holds.

Faults in other tasks: an issue is a fault that takes a change to code, config, or documentation in a repository. A fault in the text of another aven task is not an issue, because a task whose only work is to edit another task is never worth filing. Such faults include a wrong claim in its description, a stale title or scope, an epic description that misses a child, and a wrong link. Do not edit that task yourself. Return the fault as one entry of fixes, with the ref of that task, the fault and its proof, and the exact change. Before you return a fix, read ${run}/fixes.md and the notes of that task. That file lists each fix that a review already handed to a task of this run and that the task does not hold yet. Do not return a fix for a fault that the file or a note already names, even in other words.`

const reviewPrompt = (summary, current, extra) => `You are an adversarial reviewer of one tracked task. Task ${T.ref}: "${T.title}". An implementer will act on this task without you, so each wrong claim in it costs a failed attempt. A task that is not worth doing, or whose solution is more complex than its problem, costs more than a wrong claim, because the project then maintains the result. So judge the worth and the solution of the task before its details. Find what is wrong with the task. Assume that it has faults until you have checked.
${rules}
- You are read-only on the task. Do not edit it, and do not add a note. A reviser applies your findings.
${settledNote(current)}
${summary ? `The summary from the reviser that last changed the task: ${summary}` : ''}
${extra}
Review steps:
1. Observations. Read the task, each note, and each task that it links to. Check each claim of fact against ${base} and against the real system: each file and line, each quoted error or output, each version, and each statement about what the code does. Run the reproduction where you can. A claim that you did not check is not verified, so say what you ran or read.
2. Whether the task should stay open. Find out whether a commit already resolved the fault, whether another open task covers the same work (\`aven search --limit 10 "<terms>"\` finds candidates, prints the best matches first, and covers closed tasks too, so raise the limit only when a close match is at the end of the list), and whether the fault or the gap is real. Then judge whether the work is worth doing. Find out who meets the fault or the gap and how often, and what happens when nobody does the work. Weigh that against the cost to build the change and to maintain each option, dependency, special case, and test that it adds. An input that only a test or a review produces, and a need that nobody has yet, are weak grounds for work. When the task should close, return the verdict "close" with the kind and the proof. When only a part of the task is worth doing, report a finding that removes the rest. A request of the user that the task quotes settles that the user wants the goal. It does not settle that the proposed solution is right.
3. Root cause and solution. The task must name one proposed solution with acceptance criteria, and a task of the type fix must also name the root cause. Report a missing one as a finding. Check each present one: prove that the root cause explains each observation, and that the solution removes the fault or reaches the goal without a regression. Prototype the solution when a prototype is cheap. Read upstream docs and source for each fact about a dependency, and do not answer from memory.
   Then look for a better solution yourself, and do not rely on the Alternatives section of the task. Consider the removal of the code or the feature that causes the problem, the reuse of what the project already has, a fix or an option that upstream already offers, a config change, and a smaller change that gives most of the benefit. ${simplestRule} Report a finding when another solution is better, and name it. Report a finding for each part of the solution that its goal does not require, with the removal of that part as the fix. Report a finding when the Alternatives section does not say what it costs to do nothing and why the simplest alternative loses.
4. Form. Check the title against the conventions of rules.md. Check the description against the template that rules.md gives for the type of the task: the summary before the first heading, and each section of the template under its heading and in its order. Report a missing summary, a missing, renamed, or misplaced section, and content under the wrong section. Check that the description stands alone: it must not depend on a session, a scratch path, a branch that no longer exists, or a note that contradicts it. Check the labels against \`aven label list\`, each dependency in both directions, each related link, and the epic. Check for a secret. A wrong status, priority, or project is a finding whose fix is a proposal, because the user decides those fields.
5. Open questions. List each decision that the task leaves to its implementer, stated or implied. The code, the docs, or the rules of the project answer most of them, and each such answer belongs in the task. Report a finding for each open question that those sources can answer, including a question that this review asks the user. Report a finding for each decision that only the user can make and that the open questions do not list yet.

Report only findings that require a change to the task, each with its location, the proof, and the exact fix. Leave out praise, restatements, and wording preferences. Severity: blocker for a wrong observation or a solution that does not work, major for a missing root cause, a missing or weaker solution, a solution that is more complex than its goal requires, a part that is not worth doing, an unanswered question, or a wrong link, and minor for a fault of form.
${issuesRule}

Verdict:
- "approve" only when you have zero findings.
- "changes" when a reviser can repair the findings in the task.
- "close" only when the task should close as fixed, as a duplicate, as invalid, or as wontfix. Fill close with the kind and the proof. Still report each finding that you have.`

// What a reviewer after the first round learns about the earlier rounds.
// The afresh flag adds the sentence that asks for a new review of the
// whole task. Each loop round after the first one sets the flag.
// boundedNote limits the final review to the last fixes, so that review
// leaves the flag unset.
const historyNote = (rebutted, afresh) => `
Earlier review rounds already happened, and ${HISTORY} records each finding with the answer of the reviser. Read it. Verify each claimed fix in the task. Do not raise a rebutted finding again unless the rebuttal is wrong, and then say why.${afresh ? ' Then review the whole task afresh, because edits introduce new faults.' : ''}
${rebutted.length ? 'Rebuttals so far:\n' + rebutted.join('\n') : ''}
`

// The scope of the final review: the findings of the last round and
// their exact fixes.
const boundedNote = open => `
This review is narrow. A reviser applied only the exact fixes of the findings below. Do not review the whole task again. In the review steps, check only these findings and what their fixes changed. Report a finding only when it is one of these findings and it is still open, or when one of these fixes introduced it.
${listFindings(open)}
`

const challengePrompt = close => `You defend one tracked task against a proposal to close it. Task ${T.ref}: "${T.title}". A reviewer wants to close the task as "${close.kind}"${close.duplicate_of ? `, as a duplicate of ${close.duplicate_of}` : ''}. A wrong close loses the task, so try to refute the proposal. Assume that it is wrong until you have checked.
${rules}
- You are read-only on the task. Do not edit it, and do not add a note.

${creditRule(`${HISTORY} and in each result field`)}

The proof of the reviewer:
${close.evidence}

Steps:
1. Read the task and each note.
2. Check the proof yourself. For "fixed", run the reproduction against ${base}, and read the commit that the proof names. A fix of one case does not close a task that describes several. For "duplicate", read the other task, and check that it is open and that it covers every part of this task. For "invalid", try to reproduce the fault, and check whether the proof misreads the task. For "wontfix", a fault that reproduces does not refute the proposal, because the proposal accepts that the fault is real. Look instead for a benefit that the proof misses or a cost that it overstates, such as a user or a caller that meets the fault, a loss of data, a security risk, or another task that depends on this one.
3. Append a section to ${HISTORY}, creating the file if it does not exist. Head it \`## Close proposal\`. Give the kind and the proof of the reviewer, then your answer and its proof.

Set upheld to true only when you tried to refute the proposal and could not. When any part of the task still stands, set it to false, and say which part. For "wontfix", a part stands only when you found concrete evidence that it is worth its cost. When the facts of the proof hold and only the judgment is open, set upheld to true, because the user then makes that judgment.`

// What makes one solution better than another. The reviewer and the
// reviser share the rule, so that a reviser does not write a solution
// that the next reviewer rejects.
const simplestRule = `The best solution is the simplest one that removes the root cause or reaches the goal, and that keeps the project easy to change for years. Judge simplicity by what the project maintains afterwards, not by the size of the diff: the concepts, options, special cases, dependencies, and copies of one fact that remain. A small patch that hides the symptom or adds a second way to do one thing is not simple. A general mechanism for a need that nobody has yet is not simple either. Follow the patterns that the project already uses, unless the pattern is the problem.`

// The rule for the text that a reviser writes. The rule does not name a
// skill, so a skill that changes, appears, or disappears does not need
// a change to this script.
const writingRule = `
Writing: before you first edit the task, search the skills that your session lists for each skill that covers writing prose or filing a task. Load each skill that you find, and follow it for the text of the task. Where a skill and rules.md disagree, follow rules.md.`

const editRule = `
How to change the task:
- Edit the description through a file. Run \`cd ${repo} && aven text get ${T.ref} description --output ${SCRATCH}/description.md\`, which prints the hash of the text. Edit that file. Then run \`cd ${repo} && aven text set ${T.ref} description --file ${SCRATCH}/description.md --if-sha256 <hash>\`. When aven refuses the hash, another edit changed the text, so read it again and repeat.
- Set the title with \`aven edit ${T.ref} --title\`. Add a label with \`--label\` and remove one with \`--remove-label\`. Use only labels that \`aven label list\` prints.
- Change links with \`aven dep add|remove\`, \`aven related add|remove\`, and \`aven epic add|remove\`. These commands are the only ones with which you touch another task.
- The description is the source of truth. Give it the summary and the sections of the template that rules.md gives for the type of the task, in that order. When the task changes to another type, rewrite the description for the template of that type. Under Alternatives, name each solution that you rejected and why it loses. Always include the option to do nothing, with what it costs, and the simplest solution that you rejected. Keep verbatim evidence, such as an error, an output, or the words of the user, unless you prove it wrong.
- You cannot edit a note. When a note states something that is false or out of date, say so in the description, and name the fact that replaces it.
- Never write a path of ${T.dir} or of ${WT} into the task, because those directories do not outlive this review. Put the evidence itself into the task.`

const askRule = `
Questions for the user: turn a finding into a question only when the code, the docs, and the rules of the project cannot settle it, such as a preference, a priority between two goals, a behavior of the product, or a risk to accept. Find the answer yourself first. Write the task for the option that you recommend, put that option first, and say in the task which part depends on the answer. Do not ask a question that the user already answered or that an earlier launch already asked.
Closes in an option: an option can close a task, such as another open task that covers a part of this one. List each such task in the closes field of the option, because the script closes only the tasks of that field when the user picks the option. For a duplicate, first check that the surviving task covers every part of the task that closes. Say in the description of the option which task closes and why. Never say that the user or the orchestrator closes a task by hand.`

const proposalRule = `
Status, priority, and project: you never change these fields. When a finding shows that one of them is wrong, return the right value in proposal with the reason, and answer that finding as "fixed". Keep the proposal so far when it still holds. Propose a status only out of inbox, backlog, todo, and active, because a close goes through the reviewer.`

const revisePrompt = (round, findings, exact, current) => `You repair one tracked task after an adversarial review. Task ${T.ref}: "${T.title}". A reviewer reported the findings below. An implementer will act on this task without you, so it must be true, complete, and able to stand alone.
${rules}
${settledNote(current)}
The summary of the task so far:
${current.summary || 'none'}

Findings:
${listFindings(findings)}

Steps:
1. Read the task, each note, and ${HISTORY} when it exists, so that you know the task and the earlier rounds.
2. Check each finding against the code and the real system. Do not take the word of the reviewer. Answer each finding in one of three ways. Fix each finding that is right, in the task. Rebut a finding only when you can prove it wrong, and give that proof in the response detail. Ask the user only as the rule for questions says.${exact ? `
   Keep this pass minimal. Apply only the exact fix of each finding. Do not rewrite other parts of the task.` : ''}
3. When a finding asks for a root cause or a solution, do the investigation. Find the root cause in the code, prove it, compare the solutions, and write the best one with its acceptance criteria. ${simplestRule} Each acceptance criterion must be a check that an implementer can run.${exact ? '' : `
   Do not let the fixes of findings pile up in the solution. When a finding asks for another special case, option, or step, first check whether a simpler solution or a smaller scope makes the finding disappear.`}
4. Read the whole task again as its implementer. Check that it agrees with itself, with each decision of the user, and with the summary so far.
5. Append a section to ${HISTORY}, creating the file if it does not exist. Head it \`## Round ${round}\`. List each finding by its number, its severity in brackets, and its location, as the list of findings above starts it, such as \`1. [minor] Title\`. Follow it with the problem and your answer: fixed, rebutted, or asked, and the detail.
6. Return one response per finding.
7. Return the summary of the whole task as you leave it, not of this round alone: what the task now says, and what the review verified.
8. Return in questions every question that is still open for the user. Drop a question that a fix settled.
${writingRule}
${editRule}
${askRule}
${proposalRule}
${issuesRule}

If no edit can make the task sound, set gave_up to true and explain in notes instead of forcing the review through.`

// The work of the agent that applies the answers and the routed fixes
// before the first review of a launch.
const applying = [
  ANSWERS.length && 'the answers of the user',
  ORCHESTRATED.length && 'the answers of the orchestrator',
  ROUTED.length && 'the fixes that the reviews of other tasks found',
].filter(Boolean).join(' and ')

const answersPrompt = current => `You apply ${applying} to one tracked task. Task ${T.ref}: "${T.title}". ${ANSWERS.length ? 'An earlier launch of this review asked the user questions, and the user answered. ' : ''}${ORCHESTRATED.length ? 'The orchestrator of the review answered questions of an earlier launch from the context of its session. ' : ''}${ROUTED.length ? 'The reviews of other tasks found faults in the text of this task. ' : ''}An implementer will act on this task without you, so the task must state each decision and carry each fix that holds.
${rules}
${settledNote(current)}
Steps:
1. Read the task, each note, and ${HISTORY} when it exists.
2. An earlier agent with your assignment might have stopped in the middle of its work. So check first which decisions and fixes the task already holds, and do not write one twice.
3. Check each fix from the review of another task against the code and the task, as you check a finding. Several fixes can name the same fault in other words, so compare them first, and make one change that settles all of them. Apply each fix that holds. Write each decision of the user and each answer of the orchestrator into the task where it applies, such as in the proposed solution and in the acceptance criteria. Credit each answer of the orchestrator to the orchestrator, never to the user. Remove each sentence that says a part depends on an answer that the user or the orchestrator has now given. When an answer names a new task that took over a part of this task, remove that part, and link the two tasks with \`aven related add\`.
4. Follow each consequence of the decisions and the fixes through the task: the root cause, the solution, the alternatives, and the links.
5. Append a section to ${HISTORY}, creating the file if it does not exist. Head it \`## Answers before round ${FIRST}\`. List each question with the answer of the user and with what you changed. List each answer of the orchestrator under a \`### Answers of the orchestrator\` heading, with its reason and with what you changed. List each fix with the ref of the review that found it and with what you changed, or with the proof that rebuts the fix.
6. Return an empty list of responses. Return the summary of the whole task as you leave it. Return in questions only the questions that the answers left open or raised.${LIGHT ? `
7. A review already approved this task, and only the fixes are new. So change only what they require. Then judge the effect of all the listed fixes on the approved task. Include each fix that an earlier agent with your assignment already wrote into the task, because no reviewer has read its change. Set needs_review to true when the fixes make an implementer build or test something else than the approved task said, such as after a change of the root cause, of the proposed solution, or of what an acceptance criterion checks. A reviewer then reviews the task again. Set it to false when the work remains the same, such as after a change of wording, of a reference to another task, or of a detail that the work does not depend on, and when no fix holds.` : ''}
${writingRule}
${editRule}
${askRule}
${proposalRule}
${issuesRule}`

// An agent that dies, or that ends without its structured result, returns
// null here, and each caller retries it one time.
//
// The role option names the role of the agent. The agent and its retry
// run on the model that MODELS holds for that role. An agent call
// without a model option follows the session model, so the call of a
// role without a model does not carry that option.
const attempt = async (prompt, { role, ...opts }) => {
  const model = MODELS[role] ? { model: MODELS[role] } : {}
  for (const suffix of ['', ' retry']) {
    try {
      const result = await agent(prompt, { ...opts, ...model, label: opts.label + suffix })
      if (result) return result
    } catch (err) {
      log(`${opts.label}${suffix} failed: ${err && err.message ? err.message : err}`)
    }
  }
  return null
}

// The fields of the result after ref and status. The result holds the
// open findings of a task that did not converge, and the minor findings
// of a final review that settled the task. history.md holds every other
// finding. The applied field says whether the reviser of the answers and
// the routed fixes finished. When a later agent then ends the launch in
// an error, `ultrareview.py result` does not pass the answers to the
// relaunch again, and the relaunch runs a reviewer.
const out = { title: T.title, rounds: FIRST - 1, applied: false, summary: '', notes: '', questions: [], close: null, proposal: null, issues: [], fixes: [], findings: [] }

// The action of every result. `ultrareview.py result` maps the status to
// the state of the task and to the aven writes, and it prints what the
// orchestrator does next. So the orchestrator does not map a status to
// its commands from the text of the skill. A long run can drop that text
// from its context.
//
// The script does not know the path of its output file, so the action
// names the tag of the notification that holds the path.
const ACTION = `Run \`ultrareview.py result ${T.ref} <output-file>\`, with the path that the <output-file> tag of the Workflow notification names, and take the action that it prints.`
const modelCheck = role => MODELS[role]
  ? ` The run names the model ${MODELS[role]} for the ${role} role. When the next launch ends in error as well, check that Workflow can run that model, and correct it with the --model flag of \`ultrareview.py config\`.`
  : ''
// The start of each log line that holds a part of the result.
// `ultrareview.py result` joins those lines, so update both together.
const RESULT_LOG = 'RESULT '
// Claude Code stores a log line of 10,000 characters whole.
const PART = 8000
// The text that explains the status of a result. Each status keeps its
// explanation in a field of its own, and the notes hold what an agent or
// this script adds to it.
const reasonOf = r => [r.notes, ...({
  approved: [r.summary],
  close: [r.close && r.close.evidence],
  'needs-user': r.questions.map(q => q.question),
  unconverged: r.findings.map(f => f.problem),
}[r.status] || [])].filter(Boolean).join(' ')
// How many characters of the reason the notification shows. The
// orchestrator checks there whether an agent stopped for a message of the
// user about other work.
const REASON = 300
// End the review. The completion notification shows only the first 8000
// characters of the value that a script returns, and it does not show the
// log. The output file of the Workflow holds both. So the script writes
// the whole result to the log, and it returns only what the orchestrator
// acts on. The returned value must not hold a findings field, because
// `ultrareview.py result` takes a value with that field as the whole
// result.
// The log text is ASCII, so no display rule for a character changes it.
const done = (status, { action = ACTION, ...extra } = {}) => {
  const result = { ref: T.ref, status, ...out, ...extra }
  const text = JSON.stringify(result).replace(/[^\x20-\x7e]/g, c => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`)
  for (let i = 0; i < text.length; i += PART) log(RESULT_LOG + text.slice(i, i + PART))
  return { action, ref: T.ref, status, reason: reasonOf(result).slice(0, REASON), characters: text.length }
}
// End the review after an agent and its retry returned nothing. The
// result keeps what the earlier agents returned. The script does not learn
// why an agent failed. So `ultrareview.py result` finds a usage limit or an
// expired login in the errors of the agents that the output file lists.
const failed = (who, role) => done('error', { notes: `${who} returned nothing`, action: ACTION + modelCheck(role) })

// Add the issues of one agent to the result. The prompts ask for new
// issues only, and this check drops an entry that an agent repeats.
const addIssues = issues => {
  for (const issue of issues || []) {
    const known = [...REPORTED, ...out.issues.map(i => i.title)].map(t => t.toLowerCase())
    if (!known.includes(issue.title.toLowerCase())) out.issues.push(issue)
  }
}

// Add the fixes of one agent to other tasks. A later agent can report the
// same fault again, and this check drops the repeat. A fix to this task
// itself belongs in the findings, so the check drops that too.
const addFixes = fixes => {
  for (const fix of fixes || []) {
    const ref = fix.ref.toUpperCase()
    if (ref === T.ref.toUpperCase()) continue
    if (!out.fixes.some(f => f.ref.toUpperCase() === ref && f.problem === fix.problem)) out.fixes.push(fix)
  }
}
const addReported = r => {
  addIssues(r.issues)
  addFixes(r.fixes)
}

// Take what a reviser returns. Its questions replace the open questions,
// because a fix can settle one.
const revised = r => {
  out.summary = r.summary
  // AskUserQuestion takes 2 to 4 options, and `ultrareview.py result`
  // refuses a question outside those limits.
  const askable = r.questions.filter(q => q.options.length >= 2)
  if (askable.length < r.questions.length) log(`${T.ref}: dropped ${r.questions.length - askable.length} questions that have fewer than 2 options`)
  out.questions = askable.map(q => ({ ...q, options: q.options.slice(0, 4) }))
  const p = r.proposal
  if (p.status || p.priority || p.project) out.proposal = p
  addReported(r)
}

// Whether a review proposes a close with its whole proof. A reviewer can
// return the verdict close and leave the proof out. `ultrareview.py
// result` refuses such a close, so the script treats it as refuted.
const closes = r => r.verdict === 'close' && Boolean(r.close && r.close.kind && r.close.evidence && (r.close.kind !== 'duplicate' || r.close.duplicate_of))
const UNPROVEN = 'A reviewer proposed to close the task and gave no complete proof.'

// The end of a review whose findings are all minor or none.
const settled = extra => done(out.questions.length ? 'needs-user' : 'approved', extra)

// The findings that buy another round. Minor findings are faults of
// form, so they do not buy a round of their own.
const serious = findings => findings.filter(f => f.severity !== 'minor')

// Ask a challenger to refute the close that a reviewer proposes. The
// result is null when the challenger returned nothing.
const challenge = (close, label) => attempt(challengePrompt(close), { role: 'reviewer', label, phase: 'Challenge', schema: CHALLENGE_SCHEMA })

if (ANSWERS.length || ORCHESTRATED.length || ROUTED.length) {
  const applied = await attempt(answersPrompt(out), { role: 'reviser', label: `answers ${T.ref}`, phase: 'Revise', schema: LIGHT ? LIGHT_SCHEMA : REVISE_SCHEMA })
  if (!applied) return failed('the reviser that applies the answers and the fixes', 'reviser')
  revised(applied)
  out.applied = true
  // The unreviewed field marks the result of a launch that ends here,
  // before a reviewer runs. `ultrareview.py result` reads the field, so
  // that the note on the task does not claim another review and the open
  // proposal of the earlier review stands.
  if (applied.gave_up) return done('unconverged', { notes: applied.notes, unreviewed: true })
  if (LIGHT && !applied.needs_review) return settled({ unreviewed: true })
}

const rebutted = []
for (let round = FIRST; ; round++) {
  out.rounds = round
  const history = round > 1 ? historyNote(rebutted, true) : ''
  const rev = await attempt(reviewPrompt(out.summary, out, history), { role: 'reviewer', label: `review ${T.ref} r${round}`, phase: 'Review', schema: REVIEW_SCHEMA })
  if (!rev) return failed(`the reviewer of round ${round}`, 'reviewer')
  addReported(rev)
  const capped = round >= LAST
  let refuted = false
  if (rev.verdict === 'close' && !closes(rev)) {
    refuted = true
    rebutted.push(`- ${UNPROVEN}`)
  } else if (rev.verdict === 'close') {
    const ch = await challenge(rev.close, `challenge ${T.ref} r${round}`)
    if (!ch) return failed(`the challenger of round ${round}`, 'reviewer')
    if (ch.upheld) return done('close', { close: rev.close })
    refuted = true
    rebutted.push(`- A reviewer proposed to close the task as ${rev.close.kind}: ${rev.close.evidence}\n  Refutation: ${ch.evidence}`)
    log(`${T.ref}: a challenger refuted the close of round ${round}`)
  }
  if (rev.findings.length === 0) {
    if (!refuted) return settled()
    // The reviewer wanted a close and did not report a finding. So the
    // task still lacks a review as a task that remains open, and
    // another round gives it one.
    if (capped) return done('unconverged', { notes: 'A reviewer proposed to close the task, and the proposal did not hold. No reviewer has then reviewed the task as one that stays open.' })
    continue
  }
  log(`${T.ref}: round ${round} has ${rev.findings.length} findings`)
  // A round with only minor findings settles after its reviser applies
  // their exact fixes. A refuted close keeps the loop, because the task
  // still lacks a review as a task that remains open.
  const minorOnly = !refuted && serious(rev.findings).length === 0

  const rvs = await attempt(revisePrompt(round, rev.findings, capped || minorOnly, out), { role: 'reviser', label: `revise ${T.ref} r${round}`, phase: capped ? 'Final' : 'Revise', schema: REVISE_SCHEMA })
  if (!rvs) return failed(`the reviser of round ${round}`, 'reviser')
  revised(rvs)
  if (rvs.gave_up) return done('unconverged', { notes: rvs.notes, findings: rev.findings })
  rev.findings.forEach((f, i) => {
    const r = rvs.responses.find(x => x.finding === i + 1)
    if (r && r.action === 'rebutted') rebutted.push(`- ${f.location}: ${f.problem}\n  Rebuttal: ${r.detail}`)
  })
  if (minorOnly) return settled()
  if (!capped) continue

  // The cap: one bounded review of the exact fixes, then settle or note.
  log(`${T.ref}: reached the cap at round ${round}`)
  out.rounds = round + 1
  const fin = await attempt(reviewPrompt(out.summary, out, boundedNote(rev.findings) + historyNote(rebutted, false)), { role: 'reviewer', label: `review ${T.ref} final`, phase: 'Final', schema: REVIEW_SCHEMA })
  if (!fin) return done('unconverged', { notes: 'The final reviewer returned nothing, so the findings of the last round stand unverified.', findings: rev.findings })
  addReported(fin)
  if (fin.verdict === 'close' && !closes(fin)) return done('unconverged', { notes: UNPROVEN, findings: fin.findings })
  if (fin.verdict === 'close') {
    const ch = await challenge(fin.close, `challenge ${T.ref} final`)
    if (ch && ch.upheld) return done('close', { close: fin.close })
    return done('unconverged', { notes: `The final reviewer proposed to close the task as ${fin.close.kind}: ${fin.close.evidence} ${ch ? `A challenger refuted the proposal: ${ch.evidence}` : 'The challenger returned nothing.'}`, findings: fin.findings })
  }
  if (serious(fin.findings).length === 0) return settled({ findings: fin.findings })
  return done('unconverged', { findings: fin.findings })
}
