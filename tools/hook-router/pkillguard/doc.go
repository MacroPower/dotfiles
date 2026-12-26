// Package pkillguard denies `pkill -f` calls that also signal the shell
// that runs them, and tells the agent how to stop the process instead.
//
// Claude Code runs each command of the Bash and Monitor tools as `bash
// -c '<whole command>'`. So the command line of that shell holds the
// text of the command, and the text holds the pattern of `pkill -f`.
// With -f, the pkill of procps matches its pattern against the whole
// command line of each process. It leaves out itself but not the shell
// that started it. The shell then ends in the middle of the command,
// and the Bash tool reports a bare `Exit code 144`. The pkill of macOS
// leaves out its own ancestors, so it does not need this guard.
//
// The guard builds the command line of the shell from the command text
// and matches the pattern against it. It allows a pattern that the text
// does not match, such as `[s]cratch/srv` in a command that does not
// name scratch/srv elsewhere.
//
// It reads a variable in the pattern when an earlier assignment or `for`
// loop in the same command gives the variable a literal value, because
// the text then holds that value. A `for` loop gives its variable the
// first literal word of its list. The guard allows a pattern with any
// other expansion, such as `$HOME/bin/srv` or `~/bin/srv`, because the
// text does not hold the value of the expansion.
//
// The guard allows these calls, which do not end the shell:
//
//   - A call with -A (--ignore-ancestors), which leaves out the shell.
//   - A call whose signal does not end or stop the shell, such as `pkill
//     -0 -f` or `pkill -QUIT -f`. The shell also survives `pkill -INT -f`
//     when it waits for pkill in the foreground.
//   - A call with an option that selects processes by something the
//     shell does not share with the target, such as -P (--parent) or -t
//     (--terminal). The guard does not check the value of the option.
//
// The guard also checks a call with run_in_background, because the
// shell of that call ends the same way.
//
// Deliberate non-goals:
//
//   - `pgrep -f`, which also lists the shell. The extra PID does not end
//     the command, unless the command passes it to kill.
//   - `pkill -INT -f` in a command substitution or in the background. The
//     signal then ends the shell, but the guard allows the call.
//   - Wrapper forms such as `sudo pkill -f` and `bash -c 'pkill -f x'`.
//   - The text that Claude Code adds around the command. A pattern that
//     matches only that text, such as `[c]laude`, passes.
package pkillguard
