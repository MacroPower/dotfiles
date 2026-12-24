// Package transcript decodes the lines of a Claude Code transcript into
// the records that an audit of past sessions needs.
//
// Claude Code writes one JSON object per line. An assistant line holds
// the tool calls, and a later user line holds the result of a call. A
// [Result] names its call by the tool use ID, because the two can lie
// far apart in the file.
//
// Claude Code also writes user lines that the user did not type, such as
// task notifications and messages of other sessions. A [Prompt] comes only
// from a line that Claude Code marks as typed by the user. A slash
// command that Claude Code runs itself, such as /clear, has no such
// mark, so it does not become a prompt.
//
// Lines of every other kind decode without a record.
package transcript
