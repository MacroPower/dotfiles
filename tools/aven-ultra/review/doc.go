// Package review holds the commands of the aven-ultrareview skill, which
// reviews the open aven tasks of a repository with agents.
//
// The caller is the orchestrator of the skill, a Claude Code session. It
// runs every command from inside the repository, and [Run] finds the run
// of that repository. A run changes only aven tasks. The agents edit the
// description, the title, the labels, and the links of a task. The
// commands write the rest: the review marker, the notes, and each field
// that the user decides.
//
// # Run Directory
//
// The run directory holds state.json, rules.md, notes.md, fixes.md, and
// one directory per task. The records of tools/aven-ultra/runs name it, so
// a later session of the host continues the run.
//
// # Marker
//
// The marker is the metadata key review. Its value counts the reviews that
// the task has passed. A run with --pass N reviews each open task whose
// count is less than N. Filters of the init command narrow the queue by
// status, by priority, by label, and by epic. Each run adds at most one
// review per task, so each approval of a task in one run writes the same
// count. A task whose latest review did not end in an approval loses the
// marker.
//
// # Launches
//
// Each task runs in launches of package launch. [reviewTask] decides which
// agent comes next, and the templates in the prompts directory give the
// assignments. The next and relaunch commands begin a launch, and they
// print one AGENT line per task. The line holds the input of the Agent
// tool for the first agent. The caller starts that agent, and Claude Code
// notifies the caller when it ends. The step command then records the
// result of the agent and prints the AGENT line of the next one. After the
// last agent of a launch, it applies the result of the launch.
//
// A launch ends in an error when an agent and its retry both end without a
// valid result. The step command still stores the questions, the proposal, the
// issues, and the fixes of the agents that finished, and the task gets one
// relaunch.
//
// An agent that a usage limit or an expired login stops does not count.
// The launch then waits for the same agent, and the task remains inflight.
// The next command starts an agent again only with --usage-reset or with
// --signed-in, and the action of the run says when to pass each flag.
//
// A launch outlives its session. In a new session, the step command
// without an output file prints the agent that the launch waits for again,
// unless that agent wrote its result before the earlier session ended.
//
// # Asks
//
// Each decision that belongs to the user becomes an ask. The asks command
// prints the open asks as data, and the caller writes the questions of one
// AskUserQuestion call from them. The answer command applies each answer.
// The defer command ends asks without an answer and writes each one into
// its task as a note. After the asks command prints a batch, the user is
// answering until no ask is open, and each action leads back to the asks
// command.
//
// An option of a question can name tasks to close, such as a duplicate of
// the task under review. The answer command closes those tasks when the
// user picks the option. A close ends the other open questions of the
// closed task. The command writes each of them into the task as a note and
// prints it, so that the caller can tell the user. The program does the
// same for the open questions of a task that moves to another project or
// that the set command settles. Such a task remains open, so the program
// also reports its Close ask in this way.
//
// The file command turns accepted issues into tasks. It records each task
// that it creates at once, with the type and the epic. So a second call
// after an error finishes that task and does not create another one.
//
// # Changelog
//
// Each reviser returns the list of what the whole review changed in the
// task. When the review of the task settles, the program writes the list
// into the task as one note. No note holds a copy of the description from
// before the review. A task that settled can return for another launch of
// the run, such as a light launch. The program then replaces the note with
// one that lists the changes of every launch.
//
// # Fixes
//
// The review of a task can find a fault in the text of another task. The
// step command hands such a fix to that task. A task that passed its
// review and then gets only fixes takes a light launch. One reviser checks
// and applies the fixes, and no reviewer reads the task again unless the
// reviser asks for one. The next command starts the light launches after
// every other task that can start, so one launch collects the fixes of
// several reviews.
//
// Each command that settles a task without a launch writes into the task
// each answer and each fix that no launch applied. A run does not launch a
// task that moved to another project. Such a task gets each later answer
// and each later fix as a note.
//
// # Actions
//
// Each command that changes the run ends with an ACTION line, which names
// what the caller does next. The line of a step that takes a longer
// procedure names the file of the references directory that holds it.
// While the run is paused, each line names the pause. It also names a low
// disk, because the build caches of the agents can fill the disk of the
// home directory. After a home-manager switch replaced the skill, it tells
// the session to read SKILL.md again.
package review
