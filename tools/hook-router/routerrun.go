package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/usage"
)

// recordRunTimeout is the time that [recordRun] waits for the event
// database. Claude Code waits for the exit of hook-router, and the
// handlers have finished by then.
const recordRunTimeout = time.Second

// routerRun describes a run of hook-router that is about to end.
type routerRun struct {
	// start is the time from which the wall time counts.
	start time.Time

	// decisionID is the ID of the row of the decision that the run
	// recorded. It is nil when the run did not record one.
	decisionID *int64

	// event and route are the values of the --event and --tool flags.
	event string
	route string

	// input is the payload. It is empty for a run that ended before it
	// read the payload.
	input []byte
}

// recordRun writes one row to the event database with the wall time, the
// CPU time, and the peak memory of r. The row leaves out the time that
// its own write takes.
//
// recordRun does not take the context of the handlers. The deadline of
// that context has passed at the end of the slowest runs, and those runs
// must get a row too. A run that the database does not take loses only
// its row. The log then holds the cause.
func recordRun(open func(context.Context) (*events.DB, error), r routerRun, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), recordRunTimeout)
	defer cancel()

	// The handler has reported a payload that does not parse. The row
	// then holds the event and the route without a session or a tool.
	h, err := hook.ParseInput(r.input)
	if err != nil {
		h = hook.Input{}
	}

	self, selfErr := usage.Self()
	children, childrenErr := usage.Children()
	wall := time.Since(r.start)

	err = errors.Join(selfErr, childrenErr)
	if err == nil {
		err = recordEvent(ctx, open, func(db *events.DB) error {
			return db.RecordRun(ctx, events.Run{
				SessionID:  h.SessionID,
				AgentID:    h.AgentID,
				ToolUseID:  h.ToolUseID,
				Event:      r.event,
				Route:      r.route,
				Tool:       h.ToolName,
				DecisionID: r.decisionID,
				Wall:       wall,
				Self:       events.Usage(self),
				Children:   events.Usage(children),
			})
		})
	}

	if err != nil {
		logger.WarnContext(ctx, "run not recorded",
			slog.String("event", r.event),
			slog.String("tool_use_id", h.ToolUseID),
			slog.Any("error", err),
		)
	}
}
