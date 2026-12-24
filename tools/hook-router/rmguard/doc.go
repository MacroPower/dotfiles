// Package rmguard denies `rm` and `rmdir` calls that Claude Code would
// stop on a permission prompt, and tells the agent how to rewrite the
// target.
//
// Claude Code has built-in checks for removal targets it cannot prove
// safe before the command runs. Each one forces a permission prompt
// that no allow rule skips, not even in bypassPermissions mode. The
// prompt holds the agent that made the call. A PreToolUse deny arrives
// ahead of that prompt, so the agent rewrites the command in the same
// turn.
//
// # Prompt Timeout
//
// The permission mode sets how long the prompt holds the agent:
//
//   - In the default and acceptEdits modes, and in plan mode while auto
//     mode is off, the prompt has no time limit. The call waits until a
//     person answers the prompt or someone stops the session.
//   - In bypassPermissions mode, Claude Code 2.1.281 and later wait two
//     minutes for an answer in the terminal. Then they deny the call
//     and tell the agent how to rewrite it. A key press while the
//     prompt is open stops the countdown. After three of these prompts
//     run out in a session, Claude Code denies such calls at once,
//     until the user sends a new message. The prompt of a subagent that
//     runs in the background has no countdown, so the call waits as in
//     the default mode.
//   - In auto mode, the classifier of Claude Code 2.1.340 and later can
//     approve or block these calls without a prompt. When it does not
//     decide, the prompt has the same countdown, and Claude Code denies
//     the call of a background subagent at once.
//
// CLAUDE_CODE_DISABLE_DANGEROUS_RM_TIMEOUT=1 in the environment that
// starts Claude Code turns the countdown off.
//
// # Variable Paths
//
// An operand matches when it starts with a parameter expansion that
// cannot fail on empty (`$X`, `${X}`, `$1`, `${X:-}`) followed by a
// `/`. The text after that slash must also leave the path at the root
// or one level below it. That text is nothing, a glob, another slash,
// another expansion, or a top-level directory name. `rm -rf
// "$TMPDIR/build"` does not match, and neither does a target guarded
// with `${X:?}`.
//
// The deny reason carries the rewrite. When every unguarded variable
// in the operand is a plain name, the reason shows the operand with
// each one changed to `${NAME:?}` and every other byte kept, so
// quoting and globs keep their meaning. Otherwise it gives the generic
// advice. The guard accepts the rewritten target.
//
// # Unresolvable Targets
//
// Four more patterns match, each with its own advice:
//
//   - A target made only of command substitutions, such as `rm -rf
//     $(find . -name x)`.
//   - A relative target with a trailing `/*` after the command changes
//     directory, such as `cd build && rm -rf ./*`.
//   - A trailing `/*` in a directory that is not a literal path: one
//     under `~`, a variable, a substitution, or `..`, a `*/` target,
//     or an `rmdir -p` target.
//   - A glob that spans more than one directory level, such as `rm -rf
//     build/*/*`.
//
// A quoted or escaped glob character is literal and never matches.
//
// A target that also starts with a possibly-empty variable, such as
// `rm -rf $X/*`, gets the glob advice. A `:?` guard on the variable
// would leave the glob in place.
//
// # Inline Scripts
//
// The same rules apply to a script that a call passes to `sh`, `bash`,
// `zsh`, `dash`, `ksh`, or `ash` with `-c`. The shell can be the
// command or an argument of a wrapper, as in `find -exec sh -c` and
// `xargs bash -c`.
//
// The guard reads the script as the inner shell receives it. An
// expansion that the outer shell performs in a double-quoted script
// counts as an expansion in the script. A positional parameter that
// the call binds to a non-empty literal word is never empty, so `$1`
// in `sh -c 'rm -rf "$1"/' _ /data` does not match the variable rule.
//
// Deliberate non-goals:
//
//   - Parity with Claude Code. The rules follow the patterns in its
//     binary but do not reproduce them. Claude Code resolves targets
//     against the working directory and this package reads only the
//     command text. A miss falls back to the built-in prompt, and an
//     extra deny costs one rewrite.
//   - Claude Code's checks for a variable assigned in the same command
//     to a dangerous directory, for a critical system path, and for
//     the working directory or its ancestors.
//   - Wrapper forms that take the removal as arguments (`sudo rm`,
//     `xargs rm`, `find -exec rm`).
//   - A script in ANSI-C quotes (`sh -c $'...'`), and a script a shell
//     reads from a file or from standard input.
//   - A run_in_background exemption. The built-in prompt fires for a
//     background call too.
package rmguard
