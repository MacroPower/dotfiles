// Package launch runs the launch of one task, which is a chain of agents
// that run one after another.
//
// The orchestrator, a Claude Code session, starts each agent with the
// Agent tool. An agent can run for hours, so no process waits for it.
// The file launch.json in the directory of the task holds the input of
// the launch and the result of each finished agent.
//
// # Loops
//
// A [Loop] decides which agent comes next. It calls its [Ask] function
// one time per agent. The function returns the recorded result of that
// agent, or [ErrPending] when the launch does not have a result for the
// call yet. The loop returns that error at once. [Open] replays the loop
// on the recorded results, and the launch waits for the agent of the
// first call without a result. So a loop must depend only on its input
// and on the results that it receives.
//
// # Files
//
// The agents directory of the task holds these files per agent. N is the
// number of the launch, and K is the number of the agent in the launch:
//
//   - N-K.md is the assignment, which ends with the schema of the result.
//   - N-K.schema.json is that schema, for the check of the result.
//   - N-K.json is the result, which the agent writes.
//
// After the last agent, the file result-N.json of the task directory
// holds the result of launch N.
//
// # Results
//
// The Agent tool does not take a schema and returns the last message of
// the agent to the orchestrator. So each agent writes its result to its
// file and checks the file with the command aven-ultra check, which calls
// [Check].
// A result counts only when it passes the check. The orchestrator then
// never holds an assignment or the result of a single agent in its
// context.
//
// # Waits
//
// Claude Code notifies the orchestrator each time that an agent ends a
// turn, also when the agent still waits for its own background command. A
// retry must not start while the first agent can still change the worktree.
// So [Launch.Take] reads in the transcripts whether the agent, or an agent
// that it started, still runs, and the launch then waits on.
package launch
