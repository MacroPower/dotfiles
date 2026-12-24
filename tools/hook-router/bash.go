package main

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/git"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/kubectx"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/msglint"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/rmguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/sleepguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

const (
	// bashStderrTailBytes keeps the last 16 KiB of stderr. Errors
	// usually print at the end, so the tail is where the signal lives.
	bashStderrTailBytes = 16 * 1024
	// bashStdoutHeadBytes and bashStdoutTailBytes split stdout into a
	// head+tail capture. Long `go test -v` or `npm install` logs need
	// context at both ends to be readable.
	bashStdoutHeadBytes = 2 * 1024
	bashStdoutTailBytes = 2 * 1024
	bashTruncSentinel   = "\n...truncated...\n"
)

// truncateTail returns the last n bytes of s, aligned forward to a
// UTF-8 rune boundary so a multi-byte char is never split. Strings
// shorter than n pass through unchanged.
func truncateTail(s string, n int) string {
	if len(s) <= n {
		return s
	}

	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}

	return s[start:]
}

// truncateHeadTail keeps the first head bytes and the last tail bytes
// of s, joined by [bashTruncSentinel]. Returns s unchanged when
// len(s) <= head+tail+len(sentinel), so a string barely over the limit
// is not expanded by the sentinel insertion. Both indices are aligned
// to UTF-8 rune boundaries (head rounds down, tail rounds up).
//
// Indices are clamped to len(s) to remain safe if a caller passes
// head or tail values larger than the input.
func truncateHeadTail(s string, head, tail int) string {
	if len(s) <= head+tail+len(bashTruncSentinel) {
		return s
	}

	headEnd := min(head, len(s))

	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}

	tailStart := max(len(s)-tail, 0)

	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}

	return s[:headEnd] + bashTruncSentinel + s[tailStart:]
}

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
// Under cfg.promptGuard, a Workflow agent's command therefore gets a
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

	// Deny foreground sleep waits. The check runs after cmdrules
	// so user-configured rules keep first-match precedence, before the
	// kubectx branch because that branch returns early (`sleep 300;
	// kubectl get po` would escape), and before searchrewrite/autoAllow
	// so the deny beats the sandbox auto-allow.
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

// handlePostBash records bash command failures for later analysis.
// Successful runs are dropped silently. Every error path returns nil:
// parse failures, missing tool_response, and DB write errors all log
// at warn and swallow. PostToolUse hook errors get fed back to Claude
// as "error" feedback, and surfacing DB-locked errors there is just
// noise.
//
// A row is written when any of is_error, interrupted, or a non-zero
// exit_code is set on tool_response. All three are persisted to their
// own columns regardless of which one tripped the gate, so analysis
// can disambiguate. Stderr is never a failure signal on its own:
// kubectl, git, pre-commit, npm, and cargo all chatter to stderr on
// success.
func handlePostBash(
	ctx context.Context,
	input []byte,
	store *state.Store,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	command := field[string](h.ToolInput, "command")
	if command == "" {
		return nil
	}

	if h.ToolResponse == nil {
		return nil
	}

	isError := field[bool](h.ToolResponse, "is_error")
	interrupted := field[bool](h.ToolResponse, "interrupted")

	var exitCode *int

	if v, ok := h.ToolResponse["exit_code"].(float64); ok {
		ec := int(v)
		exitCode = &ec
	}

	failure := isError || interrupted || (exitCode != nil && *exitCode != 0)
	if !failure {
		logger.DebugContext(ctx, "bash command succeeded", slog.String("command", command))

		return nil
	}

	stdout := field[string](h.ToolResponse, "stdout")
	stderr := field[string](h.ToolResponse, "stderr")

	err = store.RecordBashFailure(ctx, state.BashFailure{
		SessionID:      h.SessionID,
		TranscriptPath: h.TranscriptPath,
		HookEventName:  h.HookEventName,
		Cwd:            h.Cwd,
		Command:        command,
		Stdout:         truncateHeadTail(stdout, bashStdoutHeadBytes, bashStdoutTailBytes),
		Stderr:         truncateTail(stderr, bashStderrTailBytes),
		IsError:        isError,
		Interrupted:    interrupted,
		ExitCode:       exitCode,
	})
	if err != nil {
		logger.WarnContext(ctx, "recording bash failure",
			slog.String("command", command),
			slog.Any("error", err),
		)

		return nil
	}

	logger.InfoContext(ctx, "recorded bash failure",
		slog.String("command", command),
		slog.Bool("is_error", isError),
		slog.Bool("interrupted", interrupted),
	)

	return nil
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
