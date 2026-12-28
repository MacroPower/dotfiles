package main

import (
	"context"
	"io"
	"log/slog"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/promptguard"
)

// unattendedRule names the rule of a deny that took the place of a
// prompt.
const unattendedRule = "unattended-prompt"

// writeAsk writes the PreToolUse decision for a call that needs a
// permission prompt. reason is the reason that the prompt shows.
//
// The decision is an ask. Under cfg.promptGuard, a call that an
// unattended agent made gets a deny instead. No one answers the prompts of that
// agent (see the promptguard package), so an ask holds the agent until
// someone stops its run. The deny keeps reason, so the agent reads what
// the prompt was for.
//
// Both decisions record rule, the rule that asked, in the event
// database. A row that names an ask rule with a deny action therefore
// stands for a prompt that an unattended agent did not get.
func writeAsk(
	ctx context.Context,
	stdout io.Writer,
	h hook.Input,
	rule ruleMatch,
	reason string,
	cfg config,
	logger *slog.Logger,
) error {
	if !unattended(h, cfg) {
		return writeToolDecision(ctx, stdout, h, toolDecision{
			doc:    hook.Ask(reason),
			rule:   rule,
			action: events.ActionAsk,
		}, cfg, logger)
	}

	reason = promptguard.Reason(reason)

	logPromptDeny(ctx, h, reason, logger)

	return writeToolDecision(ctx, stdout, h, denied(rule, reason), cfg, logger)
}

// handlePermissionRequest answers the prompt of an unattended agent's
// tool call with a deny. It acts only under cfg.promptGuard.
//
// Claude Code fires PermissionRequest for a prompt that a hook can
// answer, and takes the prompt down when a hook answers it. A prompt
// that reaches this event comes from Claude Code itself, such as the
// prompt of a settings ask rule. [writeAsk] already denies the calls
// that hook-router's own rules stop on a prompt. A payload from any
// other caller gets no answer, so a person still decides it. Invalid
// JSON falls through.
//
// Claude Code 2.1.319 skips the event for a prompt that only a person
// can answer, such as the prompt before an MCP tool sends the files of
// the session elsewhere. Such a prompt still holds an unattended agent
// until someone stops its run.
func handlePermissionRequest(
	ctx context.Context,
	input []byte,
	stdout io.Writer,
	cfg config,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.InfoContext(ctx, "invalid JSON, falling through", slog.Any("error", err))

		return nil
	}

	if !unattended(h, cfg) {
		return nil
	}

	reason := promptguard.Reason("")

	logPromptDeny(ctx, h, reason, logger)

	return writeToolDecision(ctx, stdout, h, toolDecision{
		doc:    hook.DenyPermissionRequest(reason),
		rule:   ruleMatch{name: unattendedRule},
		action: events.ActionDeny,
	}, cfg, logger)
}

// unattended reports whether cfg.promptGuard is on and the payload h
// comes from an agent whose prompts no one answers.
func unattended(h hook.Input, cfg config) bool {
	return cfg.promptGuard && promptguard.Unattended(h.TranscriptPath, h.AgentID, h.AgentType)
}

// logPromptDeny records a deny that took the place of a prompt.
func logPromptDeny(ctx context.Context, h hook.Input, reason string, logger *slog.Logger) {
	logger.InfoContext(ctx,
		"denied",
		slog.String("rule", unattendedRule),
		slog.String("tool", h.ToolName),
		slog.String("agent_id", h.AgentID),
		slog.String("agent_type", h.AgentType),
		slog.String("reason", reason),
	)
}
