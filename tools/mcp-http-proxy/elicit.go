package main

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// multiRoundTripProtocol is the first protocol version whose clients answer
// an input_required result themselves (SEP-2322). The SDK keeps the
// constant unexported.
const multiRoundTripProtocol = "2026-07-28"

// maxInputRounds caps how many input_required results the proxy answers for
// one tools/call before it stops, as the SDK's own client does.
const maxInputRounds = 10

var (
	errNoDownstream      = errors.New("no local client session to relay elicitation/create to")
	errInputRequestType  = errors.New("upstream input request type cannot be relayed")
	errTooManyInputRound = errors.New("upstream kept asking for input")
)

// downstreamAnswersInput reports whether the local client answers an
// input_required result itself, so the proxy can return the result
// unchanged. It mirrors the SDK's own check, which treats a session without
// initialize params as the latest protocol. The params hold the version that
// the client asked for, and [capInitializeVersion] lowers that version to the
// one that the session negotiates.
func downstreamAnswersInput(ss *mcp.ServerSession) bool {
	if ip := ss.InitializeParams(); ip != nil {
		return ip.ProtocolVersion >= multiRoundTripProtocol
	}

	return true
}

// capInitializeVersion lowers the protocol version in the params of the
// initialize request req to the version that the SDK negotiates for it. The
// SDK negotiates a version before [multiRoundTripProtocol] for every
// initialize request, but the session keeps the params as the client sent
// them. For a client that asks for a later version, the SDK then refuses to
// send elicitation/create, and [downstreamAnswersInput] reports true. So call
// the function before the SDK handles the request.
func capInitializeVersion(req mcp.Request) {
	params, ok := req.GetParams().(*mcp.InitializeParams)
	if !ok || params == nil || params.ProtocolVersion < multiRoundTripProtocol {
		return
	}

	// The SDK lists the newest version first and negotiates the first version
	// before multiRoundTripProtocol.
	for _, v := range mcp.SupportedProtocolVersions() {
		if v < multiRoundTripProtocol {
			params.ProtocolVersion = v

			return
		}
	}
}

// callToolRelayed forwards a tools/call to the upstream session cs and
// relays any input the upstream asks for to the local session ss.
//
// The upstream client runs without the SDK's automatic multi round-trip
// handling. So an input_required result reaches this function.
// When the local client speaks protocol 2026-07-28 or later, the function
// returns that result unchanged. The local client then answers it and
// retries with inputResponses and requestState, which the forwarded params
// carry upstream. An older local client cannot read such a result, so the
// function asks it with elicitation/create for each input request and
// retries the call upstream itself.
func callToolRelayed(
	ctx context.Context,
	cs *mcp.ClientSession,
	ss *mcp.ServerSession,
	params *mcp.CallToolParams,
) (*mcp.CallToolResult, error) {
	for round := 0; ; round++ {
		res, err := cs.CallTool(ctx, params)
		if err != nil || !res.NeedsInput() || downstreamAnswersInput(ss) {
			// A JSON-RPC error of the upstream must reach the local client
			// with its code and data.
			return res, err //nolint:wrapcheck // See above.
		}

		if round >= maxInputRounds {
			return nil, fmt.Errorf("%w after %d rounds", errTooManyInputRound, maxInputRounds)
		}

		responses, err := askDownstream(ctx, ss, res.InputRequests)
		if err != nil {
			return nil, err
		}

		retry := *params
		retry.InputResponses = responses
		retry.RequestState = res.RequestState
		params = &retry
	}
}

// askDownstream answers each input request of an upstream input_required
// result by sending elicitation/create to the local client. The proxy
// declares only elicitation to the upstream, so any other request type is an
// error.
func askDownstream(
	ctx context.Context,
	ss *mcp.ServerSession,
	requests mcp.InputRequestMap,
) (mcp.InputResponseMap, error) {
	responses := make(mcp.InputResponseMap, len(requests))
	for id, ir := range requests {
		p, ok := ir.(*mcp.ElicitParams)
		if !ok {
			return nil, fmt.Errorf("%w: %T", errInputRequestType, ir)
		}

		res, err := ss.Elicit(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("relaying elicitation %q: %w", id, err)
		}

		responses[id] = res
	}

	return responses, nil
}

// elicitationRelay returns the elicitation handler of the upstream client.
// Setting the handler makes the proxy declare form elicitation to the
// upstream. The SDK calls the handler for an elicitation/create request that
// an upstream on a protocol before 2026-07-28 sends while it serves a call.
// The handler forwards the request to the local client. Each upstream client
// belongs to one proxy server, and that server serves one downstream
// session. So the handler takes the first session of the server in srv,
// which the proxy stores after it connects upstream.
func elicitationRelay(
	srv *atomic.Pointer[mcp.Server],
) func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		s := srv.Load()
		if s == nil {
			return nil, errNoDownstream
		}

		for ss := range s.Sessions() {
			res, err := ss.Elicit(ctx, req.Params)
			if err != nil {
				return nil, fmt.Errorf("relaying elicitation: %w", err)
			}

			return res, nil
		}

		return nil, errNoDownstream
	}
}
