package main

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
)

// tmuxCommand is the command word of a tmux call.
const tmuxCommand = "tmux"

// unsandboxedReason is the reason of the prompt that [handleBash]
// forces in an unsandboxed session (see the unsandboxed field of
// [config]).
const unsandboxedReason = "unsandboxed session: this command runs outside the Claude Code sandbox"

// askUnsandboxed writes the ask that [handleBash] returns for a command
// of an unsandboxed session. Under cfg.promptGuard, [writeAsk] turns it
// into a deny for an unattended agent.
func askUnsandboxed(
	ctx context.Context,
	stdout io.Writer,
	h hook.Input,
	command string,
	cfg config,
	logger *slog.Logger,
) error {
	rule := ruleMatch{name: "unsandboxed"}

	logger.InfoContext(ctx,
		"ask",
		slog.String("rule", rule.name),
		slog.String("command", command),
	)

	return writeAsk(ctx, stdout, h, rule, unsandboxedReason, cfg, logger)
}

// monitoringOnly reports whether prog holds only plain calls of the
// commands that a wm-coordinator session runs to watch its agents.
// Those commands are `workmux status`, `wait`, `capture`, and `list`
// with literal arguments, `tmux display-message -p` with or without
// `ok`, and exactly `printenv DOTFILES_CLAUDE_UNSANDBOXED`.
//
// Only `;` and newlines join the statements of prog. A statement with
// a redirect, an assignment, a pipe, `&&`, `||`, `&`, `!`, or a
// substitution does not count. A word other than a plain literal, such
// as a quoted word, a glob, or a word that starts with `~`, does not
// count either. A `workmux list` call with `--pr` fails the check,
// because `--pr` makes workmux run `gh pr list` with the user's GitHub
// credentials.
func monitoringOnly(prog *syntax.File) bool {
	if len(prog.Stmts) == 0 {
		return false
	}

	for _, stmt := range prog.Stmts {
		args, ok := plainCall(stmt)
		if !ok || !monitoringCall(args) {
			return false
		}
	}

	return true
}

// plainCall returns the words of stmt when stmt is a simple command
// whose words are all plain literals, with no redirect, assignment,
// negation, or background job.
func plainCall(stmt *syntax.Stmt) ([]string, bool) {
	if stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) > 0 {
		return nil, false
	}

	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return nil, false
	}

	args := make([]string, 0, len(call.Args))

	for _, word := range call.Args {
		lit := word.Lit()
		if lit == "" || !plainLiteral(lit) {
			return nil, false
		}

		args = append(args, lit)
	}

	return args, true
}

// plainLiteral reports whether s holds only characters that the shell
// passes through unchanged: letters, digits, and `-_./=:,@+%`. A word
// with a glob, a backslash, a brace, or a leading `~` fails.
func plainLiteral(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("-_./=:,@+%", r):
		default:
			return false
		}
	}

	return true
}

// monitoringCall reports whether args, the words of one plain call,
// name a monitoring command (see [monitoringOnly]).
func monitoringCall(args []string) bool {
	switch args[0] {
	case "workmux":
		if len(args) < 2 {
			return false
		}

		switch args[1] {
		case "status", "wait", "capture":
			return true
		case "list":
			return !slices.ContainsFunc(args[2:], func(a string) bool {
				return a == "--pr" || strings.HasPrefix(a, "--pr=")
			})

		default:
			return false
		}

	case tmuxCommand:
		return slices.Equal(args, []string{tmuxCommand, "display-message", "-p"}) ||
			slices.Equal(args, []string{tmuxCommand, "display-message", "-p", "ok"})

	case "printenv":
		return slices.Equal(args, []string{"printenv", unsandboxedEnv})
	default:
		return false
	}
}
