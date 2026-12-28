// Package promptguard finds the tool calls whose prompt no one answers.
// A hook whose rule forces a prompt denies such a call instead.
//
// Claude Code shows the permission prompt of an agent's tool call in
// the session that started the agent. The call waits until a person
// answers. The agents of the Workflow tool and the agents of the
// aven-ultraclose and aven-ultrareview skills run for hours with no
// person at that session. One prompt then holds its agent, and the
// work that waits for the agent, until someone stops the run.
// [Unattended] reports whether a call comes from such an agent, and
// [Reason] gives the reason of the deny that takes the place of the
// prompt.
//
// # Worker Agents
//
// The aven-ultraclose and aven-ultrareview skills start each agent
// through the Agent tool with the type [WorkerAgentType]. The type
// alone marks such an agent.
//
// # Nested Agents
//
// An unattended agent can start agents of any type. Claude Code writes
// a metadata file beside the transcript of each agent, and its
// parentAgentId field names the agent that started the agent.
// [Unattended] follows that field from the agent of the call up to the
// main conversation, and one unattended agent on the way is enough. An
// agent without such an ancestor keeps its prompts.
//
// # Workflow Agents
//
// [Unattended] reads two marks of a Workflow agent from the hook
// payload of a call. Either mark is enough.
//
//   - The agent type is [WorkflowAgentType]. Claude Code gives that
//     type to each agent that a Workflow script starts without an
//     agent type of its own.
//   - The transcript of the agent sits in the workflows directory
//     under the subagents directory of the session. Claude Code writes
//     the transcript of every Workflow agent there, whatever the type
//     of the agent.
//
// Claude Code does not document these marks or the metadata file. This
// package follows Claude Code 2.1.358.
package promptguard
