// Package sleepguard denies foreground Bash `sleep` calls and `tail -f`
// pipelines that would block the session. It steers the agent toward
// the harness's real waiting primitives: background Bash calls with
// completion notifications, poll loops inside those background calls,
// and the Monitor tool. The final response of a Workflow agent stops its
// background commands, and a long foreground call of a subagent moves to
// the background. So the deny reason also says how each of them waits.
//
// The guard never checks a background call. The caller marks a Bash
// call with run_in_background set as background. It marks a Monitor
// command the same way, because Claude Code runs every Monitor script
// in the background. That exemption is the point, not a loophole: a
// poll loop like `until <check>; do sleep 1; done` inside a background
// call is the wait idiom this guard steers toward, so `sleep` there is
// correct rather than a smell.
//
// Durations follow GNU sleep semantics: operands sum (`sleep 5 10` is
// 15s), a trailing `s`/`m`/`h`/`d` suffix scales, fractional values are
// accepted, and `inf`/`infinity` parse to an infinite duration. A call
// whose duration cannot be read -- a parameter expansion, arithmetic,
// command substitution, or an unparseable operand -- is denied rather
// than allowed: a guard that let `sleep $DELAY` through would be
// trivially routed around. Negative operands clamp to zero so they
// cannot arithmetic a call under the ceiling.
//
// The duration ceiling alone is not enough: an agent that has
// internalized "sleep over Ns is denied" waits with `sleep 6` filler
// calls instead, burning foreground turns until a background task's
// notification arrives. So beyond the ceiling, a command whose only
// content is sleeps and no-op filler (`echo`, `printf`, `true`, `:`,
// `jobs`, `wait`) is denied at any duration as a filler wait. The
// ceiling then only governs sleeps embedded in real work -- the settle
// idiom `kill "$pid"; sleep 1; ps -p "$pid"` remains allowed, a
// bare `sleep 6` does not.
//
// The guard also denies a `tail -f` piped to a `grep` with -m or -q.
// Agents write that pipeline to wait for a line in the output of a
// background command. In the Bash tool, `grep` is a shell function that
// Claude Code defines, and it runs ugrep. As of Claude Code 2.1.358,
// ugrep with -m prints its last match but keeps reading until another
// match arrives, and with -q it reads to the end of the input. So the
// pipeline blocks until its timeout, although the line arrived. GNU
// grep and rg exit at the match, and `tail -f` then exits as well, so
// the guard checks only the bare name `grep`. A tail with --pid ends
// with the process, so the guard allows it.
//
// Deliberate non-goals:
//
//   - The ceiling is per sleep call, not per command: `build; sleep 9;
//     probe; sleep 9` remains allowed. Summing across a whole program
//     would misread branches (an if/else runs only one arm).
//   - No loop-context tracking. A foreground `until <check>; do sleep
//     1; done` with a substantive check is allowed; the Bash tool's own
//     120s default timeout bounds it, and the timeout error it produces
//     is itself instructive. (A busy-wait like `while true; do sleep 5;
//     done` still falls to the filler rule -- its only commands are
//     `true` and `sleep`.)
//   - Wrapper forms (`timeout 30 sleep 300`, `sh -c 'sleep 300'`, `env
//     sleep 300`) are out of scope. This is a nudge, not a sandbox.
//     The exception is `timeout 580 tail -f`, because agents bound
//     the pipeline to grep that way.
//   - `sleep 300 &` is denied even though shell backgrounding means it
//     does not block the tool call. Detecting stmt.Background needs
//     parent tracking the walk does not have, and the deny reason
//     points at run_in_background, which is the better answer anyway.
package sleepguard
