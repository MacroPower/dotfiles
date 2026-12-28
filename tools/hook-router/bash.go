package main

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/git"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/kubectx"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/msglint"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/pkillguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/rmguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/sleepguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

func handleBash(input []byte, stdout io.Writer, cfg config, logger *slog.Logger) error {
	return handleBashCtx(context.Background(), input, stdout, cfg, logger)
}

// handleBashCtx is [handleBash] with the context of the message-lint
// waiver store, of the git commands that [remoteURL] runs for the
// command rules, and of the event database that [writeToolDecision]
// writes to. Every other check in the handler is in-process and does
// not need a context.
//
// A command that matches an ask rule gets its ask through [writeAsk].
// Under cfg.promptGuard, an unattended agent's command therefore gets a
// deny that carries the reason of the rule.
//
// Under cfg.unsandboxed, every command that passes the deny checks gets
// an ask through [writeAsk], also when it does not parse. The ask
// forces a prompt even for a command that a settings allow rule or
// Claude Code's built-in read-only set lets run without one. A plain
// call of a monitoring command (see [monitoringOnly]) is the exception,
// and the handler writes nothing for it.
func handleBashCtx(ctx context.Context, input []byte, stdout io.Writer, cfg config, logger *slog.Logger) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.InfoContext(ctx, "invalid JSON, falling through", slog.Any("error", err))

		return nil
	}

	command := field[string](h.ToolInput, "command")
	if command == "" {
		return nil
	}

	logger.InfoContext(ctx, "checking command",
		slog.String("tool_name", h.ToolName),
		slog.String("command", command),
		slog.String("permission_mode", h.PermissionMode),
		slog.String("agent_id", h.AgentID),
	)

	parser := syntax.NewParser()

	prog, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		logger.WarnContext(ctx,
			"parse error, falling through",
			slog.String("command", command),
			slog.Any("error", err),
		)

		if cfg.unsandboxed {
			return askUnsandboxed(ctx, stdout, h, command, cfg, logger)
		}

		return nil
	}

	if rule, reason, matched := cfg.commandRules.Check(ctx, prog, h.Cwd); matched {
		match := commandRuleMatch(rule)

		decision := "denied"
		if rule.Ask() {
			decision = "ask"
		}

		logger.InfoContext(ctx,
			decision, //nolint:sloglint // the message names the decision, which is "denied" or "ask"
			slog.String("rule", match.name),
			slog.String("command", rule.Command),
			slog.String("args", strings.Join(rule.Args, " ")),
			slog.String("command_input", command),
			slog.String("reason", reason),
		)

		if rule.Ask() {
			return writeAsk(ctx, stdout, h, match, reason, cfg, logger)
		}

		return writeToolDecision(ctx, stdout, h, denied(match, reason), cfg, logger)
	}

	// Monitor commands reach this handler too, because the PreToolUse
	// matcher in home/claude.nix names Monitor. Their payload carries
	// tool_name "Monitor" and no run_in_background field. Claude Code
	// runs every Monitor script in the background, so the sleep guard
	// treats it like a background Bash call.
	monitor := h.ToolName == "Monitor"
	background := field[bool](h.ToolInput, "run_in_background")
	background = background || monitor

	// Deny foreground waits that sleep or that pipe `tail -f` to
	// `grep -m`. The check runs after cmdrules so user-configured rules
	// keep first-match precedence, before the kubectx branch because
	// that branch returns early (`sleep 300; kubectl get po` would
	// escape), and before searchrewrite/autoAllow so the deny beats the
	// sandbox auto-allow.
	if reason, deny := sleepguard.Check(prog, command, background, cfg.sleepGuard); deny {
		rule := ruleMatch{name: "foreground-sleep"}

		logger.InfoContext(ctx,
			"denied",
			slog.String("rule", rule.name),
			slog.String("command", command),
			slog.Bool("run_in_background", background),
			slog.String("reason", reason),
		)

		return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
	}

	// Deny rm and rmdir on a target Claude Code cannot prove safe: one
	// that starts with a possibly-empty variable, or one it cannot
	// resolve before the command runs. Claude Code forces a permission
	// prompt on those patterns in every permission mode, and this deny
	// reaches the agent first with the rewrite. Runs before the message
	// lint so a command denied here does not spend that lint's
	// once-per-message waiver.
	if cfg.rmGuard {
		if reason, deny := rmguard.Check(prog, command); deny {
			rule := ruleMatch{name: "rm-unresolvable-target"}

			logger.InfoContext(ctx,
				"denied",
				slog.String("rule", rule.name),
				slog.String("command", command),
				slog.String("reason", reason),
			)

			return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
		}
	}

	// Deny a `pkill -f` that also signals the shell that runs it. The
	// shell of a background call ends the same way, so background does
	// not matter here. Runs before the message lint for the same reason
	// as the rm guard.
	if cfg.pkillGuard {
		if reason, deny := pkillguard.Check(prog, command); deny {
			rule := ruleMatch{name: "pkill-self-match"}

			logger.InfoContext(ctx,
				"denied",
				slog.String("rule", rule.name),
				slog.String("command", command),
				slog.String("reason", reason),
			)

			return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
		}
	}

	// Lint the commit message or pull request text the command carries
	// and deny with the findings, so Claude rewrites the text instead of
	// committing it. Runs after the sleep guard for the same ordering
	// reasons. A linter crash logs at warn and the command falls
	// through, since a broken linter must never block a commit.
	subject := slog.String("command", command)
	if reason, deny := lintMessages(ctx, msglint.Messages(prog), subject, h.SessionID, cfg, logger); deny {
		rule := ruleMatch{name: "message-lint"}

		logger.InfoContext(ctx,
			"denied",
			slog.String("rule", rule.name),
			slog.String("command", command),
			slog.String("reason", reason),
		)

		return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
	}

	if kubectx.HasKubectl(prog) {
		if cfg.kubeconfigPath == "" {
			reason := "No kubeconfig selected. Use mcp__kubectx__select to choose a context first."

			rule := ruleMatch{name: "kubectl-no-kubeconfig"}

			logger.InfoContext(ctx,
				"denied",
				slog.String("rule", rule.name),
				slog.String("command", command),
				slog.String("reason", reason),
			)

			return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
		}

		if reason, overridden := kubectx.KubeconfigOverride(prog); overridden {
			rule := ruleMatch{name: "kubectl-kubeconfig-override"}

			logger.InfoContext(ctx,
				"denied",
				slog.String("rule", rule.name),
				slog.String("command", command),
				slog.String("reason", reason),
			)

			return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
		}

		rule := ruleMatch{name: "kubectl"}

		logger.InfoContext(ctx,
			"allow",
			slog.String("rule", rule.name),
			slog.String("command", command),
		)

		if cfg.unsandboxed {
			return askUnsandboxed(ctx, stdout, h, command, cfg, logger)
		}

		if cfg.autoAllow {
			return writeToolDecision(ctx, stdout, h, allowed(rule, "sandbox auto-allow (kubectl)"), cfg, logger)
		}

		return nil
	}

	// In an unsandboxed session, ask before every command that the
	// deny checks passed. Then neither the search rewrite nor a
	// settings allow rule runs it outside the sandbox without a prompt.
	if cfg.unsandboxed {
		if monitoringOnly(prog) {
			logger.InfoContext(ctx,
				"pass",
				slog.String("rule", "unsandboxed-monitoring"),
				slog.String("command", command),
			)

			return nil
		}

		return askUnsandboxed(ctx, stdout, h, command, cfg, logger)
	}

	// Transparently rewrite grep->rg and find->bfs. A rewrite is only
	// emitted when the whole command is read-only, since the only
	// documented way to carry updatedInput pairs it with an "allow"
	// decision (deny/ask rules are still re-evaluated on the modified
	// input). A non-read-only command is left untouched and falls through
	// to the existing autoAllow branch unchanged, so a `find ... -delete`
	// runs as plain find rather than being unsafely auto-approved.
	// Monitor commands keep their text. A Monitor script filters a
	// stream, and Claude Code turns each line it prints into an event.
	newCmd, readOnly, changed := searchrewrite.Rewrite(prog, command, cfg.searchRewrite)
	if changed && readOnly && !monitor {
		updated := make(map[string]any, len(h.ToolInput))
		maps.Copy(updated, h.ToolInput)

		updated["command"] = newCmd

		reason := "Rewrote search command (grep->rg, find->bfs) to skip ignored dirs and limit output."

		rule := ruleMatch{name: "search-rewrite"}

		logger.InfoContext(ctx,
			"allow",
			slog.String("rule", rule.name),
			slog.String("command", command),
			slog.String("rewritten", newCmd),
		)

		return writeToolDecision(ctx, stdout, h, toolDecision{
			doc:    hook.AllowWithInput(reason, updated),
			rule:   rule,
			action: events.ActionAllow,
		}, cfg, logger)
	}

	if cfg.autoAllow {
		rule := ruleMatch{name: "sandbox-auto-allow"}

		return writeToolDecision(ctx, stdout, h, allowed(rule, "sandbox auto-allow"), cfg, logger)
	}

	return nil
}

// remoteURL returns the [cmdrules.RemoteResolver] of the hook. The
// resolver reads the URL through a [git.Runner] and logs each remote
// that it finds, because that remote can exempt a command from a rule.
// It does not log the URL, which can embed a credential.
func remoteURL(logger *slog.Logger) cmdrules.RemoteResolver {
	return func(ctx context.Context, dir, name string) (string, bool) {
		url, err := (&git.Runner{Dir: dir}).RemoteURL(ctx, name)
		if err != nil {
			logger.DebugContext(ctx, "remote unresolved",
				slog.String("dir", dir),
				slog.String("remote", name),
				slog.Any("error", err),
			)

			return "", false
		}

		logger.InfoContext(ctx, "remote resolved",
			slog.String("dir", dir),
			slog.String("remote", name),
		)

		return url, true
	}
}

// exitCodeLine matches the first line of the error field of a failed
// Bash command that ran and exited.
var exitCodeLine = regexp.MustCompile(`^Exit code (\d+)(?:\n|$)`)

// handleBashFailure records the failed Bash command of a
// PostToolUseFailure payload in the state database, for later analysis.
// It ignores the payload of every other tool.
//
// The error field of the payload starts with the line "Exit code N"
// when the command ran and exited, and the output of the command
// follows. The row holds N and the output in separate columns. An error
// without that line, such as the message of a shell that did not start,
// leaves the exit code NULL, and the whole text becomes the output.
// Claude Code shortens a long error itself, so the row holds the text
// that arrives.
//
// Claude Code fires PostToolUse for a command whose nonzero exit code
// it reads as a result, such as a grep without a match. It also fires
// PostToolUse for a command that it runs in the background. Neither
// command gets a row.
//
// The handler opens the store through cfg.openStore. A store that does
// not open or does not take the row loses only this row, and the log
// then holds the cause. The handler writes nothing to stdout.
func handleBashFailure(ctx context.Context, input []byte, cfg config, logger *slog.Logger) error {
	if cfg.openStore == nil {
		return nil
	}

	h, err := hook.ParseInput(input)
	if err != nil {
		logger.InfoContext(ctx, "invalid JSON, falling through", slog.Any("error", err))

		return nil
	}

	command := field[string](h.ToolInput, "command")
	if h.ToolName != toolBash || command == "" {
		return nil
	}

	exitCode, output := splitExitCode(h.Error)

	store, err := cfg.openStore(ctx)
	if err != nil {
		logger.WarnContext(ctx, "bash failure not recorded",
			slog.String("command", command),
			slog.Any("error", err),
		)

		return nil
	}

	defer closeStore(ctx, store, logger)

	err = store.RecordBashFailure(ctx, state.BashFailure{
		SessionID:      h.SessionID,
		TranscriptPath: h.TranscriptPath,
		Cwd:            h.Cwd,
		Command:        command,
		Output:         output,
		Interrupted:    h.IsInterrupt,
		ExitCode:       exitCode,
	})
	if err != nil {
		logger.WarnContext(ctx, "bash failure not recorded",
			slog.String("command", command),
			slog.Any("error", err),
		)

		return nil
	}

	logger.InfoContext(ctx, "recorded bash failure", slog.String("command", command))

	return nil
}

// splitExitCode splits the error field of a failed Bash command into
// the exit code of its first line and the text after that line. It
// returns nil and the whole text when the first line does not name an
// exit code.
func splitExitCode(text string) (*int, string) {
	m := exitCodeLine.FindStringSubmatch(text)
	if m == nil {
		return nil, text
	}

	code, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, text
	}

	return &code, text[len(m[0]):]
}

// handlePostBashCompact rewrites a successful Bash command's surfaced
// output by stripping ANSI escapes and collapsing repeated line runs,
// then re-emits the whole tool_response via [hook.UpdatedOutput] so
// the shortened output is what Claude reads. The streams it rewrites
// (stdout, stderr, or both) come from [compact.Compactor.Streams]. Stateless:
// takes no store.
//
// When cfg.outputArchive is enabled, compaction is lossless-by-retrieval:
// before a stream is shortened, its uncompacted content is written to a
// per-stream file via [archive.Archive.Annotate] and a one-line pointer
// naming that file is appended, so the model can read back the exact
// ANSI and repeated lines compaction dropped. The fallback is
// per-stream and conservative: if the archive write fails or the pointer
// would not net-shorten the output, that stream keeps its full original
// content (already in the shallow copy) -- never a lossy rewrite with no
// recovery path, never a dangling pointer. With archiving disabled
// (nil-safe [archive.Archive.Empty]), the stream takes the plain lossy
// compaction with no file and no pointer.
//
// The tool_response map is shallow-copied and only stdout/stderr are
// overwritten, preserving sibling fields (interrupted, isImage,
// exit_code, is_error, ...) regardless of which are present. Nothing is
// emitted unless a transform actually shortened something, so an output
// that does not compress passes through untouched.
//
// Every error path logs at warn and returns nil: PostToolUse hook errors
// are fed back to Claude as feedback, and surfacing parse/encode noise
// there would be worse than silently leaving the output as-is. The guard
// on [compact.Compactor.Empty] (nil-safe) runs first so a nil cfg.compactor is
// a no-op.
func handlePostBashCompact(
	input []byte,
	stdout io.Writer,
	cfg config,
	logger *slog.Logger,
) error {
	if cfg.compactor.Empty() {
		return nil
	}

	h, err := hook.ParseInput(input)
	if err != nil {
		logger.Warn("failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.ToolResponse == nil {
		return nil
	}

	updated := make(map[string]any, len(h.ToolResponse))
	maps.Copy(updated, h.ToolResponse)

	changed := false

	for _, stream := range cfg.compactor.Streams() {
		raw, ok := h.ToolResponse[stream].(string)
		if !ok {
			continue
		}

		out, did := cfg.compactor.Compact(raw)
		if !did {
			continue
		}

		if cfg.outputArchive.Empty() {
			// Archiving off: plain lossy compaction, no recoverable original.
			updated[stream] = out
			changed = true

			continue
		}

		annotated, ok := cfg.outputArchive.Annotate(h.SessionID, stream, raw, out, logger)
		if !ok {
			// Save failed or the pointer would not net-shorten: keep the
			// full original stream (already in the shallow copy) so the
			// rewrite remains recoverable -- no lossy compaction without a
			// pointer, no pointer without a file.
			continue
		}

		updated[stream] = annotated
		changed = true
	}

	if !changed {
		return nil
	}

	command := field[string](h.ToolInput, "command")

	err = writeDecision(stdout, hook.UpdatedOutput(updated))
	if err != nil {
		logger.Warn("encoding compacted bash output",
			slog.String("command", command),
			slog.Any("error", err),
		)

		return nil
	}

	logger.Info("compacted bash output", slog.String("command", command))

	return nil
}
