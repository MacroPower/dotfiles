// Aven-ultra holds the commands of the aven-ultraclose and
// aven-ultrareview skills.
//
// The check command checks the result that an agent wrote to a file:
//
//	aven-ultra check FILE
//
// The schema of the result lies beside FILE, in a file that has the
// extension .schema.json in place of the extension of FILE. The command
// prints OK for a result that matches its schema. For another result, it
// prints one line per fault to stderr and exits with status 1. A missing
// file and a text that is not JSON are faults too.
//
// The assignment of each agent names this command, and the agent repairs
// its result until the command prints OK.
//
// The review command group holds the commands of the aven-ultrareview
// skill. The orchestrator of the skill runs them from inside a repository
// to review its open aven tasks:
//
//	aven-ultra review COMMAND
//
// The close command group holds the commands of the aven-ultraclose skill.
// The orchestrator of that skill runs them from inside a repository to close
// its open aven tasks:
//
//	aven-ultra close COMMAND
package main
