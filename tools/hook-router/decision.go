package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
)

// ruleMatch names the rule that decided a tool call, in the log and in
// the event database.
type ruleMatch struct {
	// name is the check that decided the call, such as "message-lint".
	name string

	// pattern is the entry that matched, for a check that reads a list
	// of rules. It is empty for every other check.
	pattern string
}

// commandRuleMatch returns the [ruleMatch] of a command rule. Its
// pattern is the command and the arguments that the rule matches, such
// as "gh api".
func commandRuleMatch(rule cmdrules.Rule) ruleMatch {
	name := "command-deny"
	if rule.Ask() {
		name = "command-ask"
	}

	return ruleMatch{
		name:    name,
		pattern: strings.Join(append([]string{rule.Command}, rule.Args...), " "),
	}
}

// toolDecision is a decision on a tool call, with the rule that made it
// and the document that tells Claude Code about it.
type toolDecision struct {
	doc    map[string]any
	rule   ruleMatch
	action events.Action
}

// denied returns the [toolDecision] of a PreToolUse deny.
func denied(rule ruleMatch, reason string) toolDecision {
	return toolDecision{doc: hook.Deny(reason), rule: rule, action: events.ActionDeny}
}

// allowed returns the [toolDecision] of a PreToolUse allow.
func allowed(rule ruleMatch, reason string) toolDecision {
	return toolDecision{doc: hook.Allow(reason), rule: rule, action: events.ActionAllow}
}

// writeToolDecision writes the document of d to stdout and records d in
// the event database. Every deny, ask, and allow of a tool call takes
// this path, so the database holds a row for each of them.
//
// The write comes first, and a decision that the database does not take
// loses only its row. The log then holds the cause.
func writeToolDecision(
	ctx context.Context,
	stdout io.Writer,
	h hook.Input,
	d toolDecision,
	cfg config,
	logger *slog.Logger,
) error {
	err := writeDecision(stdout, d.doc)
	if err != nil {
		return err
	}

	if cfg.openEvents == nil {
		return nil
	}

	err = recordEvent(ctx, cfg.openEvents, func(db *events.DB) error {
		id, err := db.RecordDecision(ctx, events.Decision{
			SessionID: h.SessionID,
			AgentID:   h.AgentID,
			ToolUseID: h.ToolUseID,
			Tool:      h.ToolName,
			Rule:      d.rule.name,
			Pattern:   d.rule.pattern,
			Action:    d.action,
		})
		if err != nil {
			return err //nolint:wrapcheck // recordEvent hands the error to the log below
		}

		if cfg.onDecision != nil {
			cfg.onDecision(id)
		}

		return nil
	})
	if err != nil {
		logger.WarnContext(ctx, "decision not recorded",
			slog.String("rule", d.rule.name),
			slog.String("tool_use_id", h.ToolUseID),
			slog.Any("error", err),
		)
	}

	return nil
}

// recordEvent opens the event database through open, writes one row with
// record, and closes the database again.
func recordEvent(
	ctx context.Context,
	open func(context.Context) (*events.DB, error),
	record func(*events.DB) error,
) error {
	db, err := open(ctx)
	if err != nil {
		return fmt.Errorf("opening event database: %w", err)
	}

	return errors.Join(record(db), db.Close())
}
