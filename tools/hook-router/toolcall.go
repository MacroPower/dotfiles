package main

import (
	"context"
	"log/slog"
	"math"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
)

// handleToolCall records the finished tool call of a PostToolUse or
// PostToolUseFailure payload in the event database. result tells which
// of the two events fired.
//
// It writes nothing to stdout. A call that the database does not take
// loses only its row, and the log then holds the cause.
func handleToolCall(ctx context.Context, input []byte, result events.Result, cfg config, logger *slog.Logger) error {
	if cfg.openEvents == nil {
		return nil
	}

	h, err := hook.ParseInput(input)
	if err != nil {
		logger.InfoContext(ctx, "invalid JSON, falling through", slog.Any("error", err))

		return nil
	}

	var duration *int64

	if h.DurationMS != nil {
		ms := int64(math.Round(*h.DurationMS))
		duration = &ms
	}

	err = recordEvent(ctx, cfg.openEvents, func(db *events.DB) error {
		return db.RecordToolCall(ctx, events.ToolCall{
			SessionID:  h.SessionID,
			AgentID:    h.AgentID,
			ToolUseID:  h.ToolUseID,
			Tool:       h.ToolName,
			DurationMS: duration,
			Result:     result,
		})
	})
	if err != nil {
		logger.WarnContext(ctx, "tool call not recorded",
			slog.String("tool", h.ToolName),
			slog.String("tool_use_id", h.ToolUseID),
			slog.Any("error", err),
		)
	}

	return nil
}
