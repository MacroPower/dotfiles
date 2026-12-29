// Package cli runs the commands of a command group, such as the commands
// of one skill.
//
// A [Program] holds the commands of a group. [Program.Run] parses the
// flags of the command that the first argument names, and it runs the
// command. The flags can follow the positional arguments, as [Parse]
// says. Each command and the group print their help for --help.
//
// A command writes to an [Output], which holds the text until the command
// ends or calls [Output.Flush]. A command can end the program with a
// status of its own when it returns a [StatusError].
package cli
