package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// approvalSchema is the form that the test upstream asks the user to fill
// before its approve tool runs.
var approvalSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"ok": map[string]any{"type": "boolean"}},
	"required":   []any{"ok"},
}

// approvalUpstream serves one tool, approve, behind a Streamable HTTP
// handler. On the first call the tool answers input_required with one form
// elicitation and requestState "state-1". On a retry it returns the answer
// it got. It counts the tools/call POSTs and keeps the initialize request
// that the proxy sent.
type approvalUpstream struct {
	ts        *httptest.Server
	calls     atomic.Int32
	initParms atomic.Value // json.RawMessage
	gotState  atomic.Value // string
}

func newApprovalUpstream(t *testing.T) *approvalUpstream {
	t.Helper()

	u := &approvalUpstream{}
	srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "approve",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params.InputResponses == nil {
			return &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{
					Message:         "Allow this call?",
					RequestedSchema: approvalSchema,
				}},
				RequestState: "state-1",
			}, nil
		}

		u.gotState.Store(req.Params.RequestState)

		res, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult)
		if !ok {
			return nil, assert.AnError
		}

		raw, err := json.Marshal(res)
		if err != nil {
			return nil, fmt.Errorf("encoding the elicit result: %w", err)
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
	})

	// A stateless handler speaks protocol 2026-07-28, as Google's servers
	// do, so it returns input_required instead of sending
	// elicitation/create.
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true})
	u.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, readErr := io.ReadAll(r.Body)
			assert.NoError(t, readErr)

			r.Body = io.NopCloser(bytes.NewReader(body))

			var msg struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}

			if json.Unmarshal(body, &msg) == nil {
				switch msg.Method {
				case "tools/call":
					u.calls.Add(1)
				case "initialize", "server/discover":
					u.initParms.Store(msg.Params)
				}
			}
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(u.ts.Close)

	return u
}

// askForLatest is a sending middleware for a local client. Its initialize
// request asks for protocol 2026-07-28, which the SDK client never does.
func askForLatest(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if params, ok := req.GetParams().(*mcp.InitializeParams); ok {
			params.ProtocolVersion = "2026-07-28"
		}

		return next(ctx, method, req)
	}
}

// connectThroughProxy runs the proxy against url and connects a local client
// with the given options, protocol version, and sending middleware.
func connectThroughProxy(
	t *testing.T,
	url string,
	opts *mcp.ClientOptions,
	protocol string,
	middleware ...mcp.Middleware,
) *mcp.ClientSession {
	t.Helper()

	localCli, localSrv := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)

	var wg sync.WaitGroup

	wg.Go(func() {
		runUntilDone(ctx, []string{"--url", url}, runOptions{stdio: localSrv})
	})

	client := mcp.NewClient(&mcp.Implementation{Name: "local", Version: "v0.0.1"}, opts)
	client.AddSendingMiddleware(middleware...)

	cs, err := client.Connect(ctx, localCli, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, cs.Close())

		cancel()
		wg.Wait()
	})

	return cs
}

func TestProxyRelaysElicitation(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		protocol   string
		middleware []mcp.Middleware
	}{
		"local client answers input_required": {protocol: "2026-07-28"},
		"proxy asks an older local client":    {protocol: "2025-11-25"},
		"proxy asks a local client that asked for a later protocol": {
			protocol:   "2025-11-25",
			middleware: []mcp.Middleware{askForLatest},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			up := newApprovalUpstream(t)

			var asked atomic.Value // *mcp.ElicitParams

			cs := connectThroughProxy(t, up.ts.URL, &mcp.ClientOptions{
				ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked.Store(req.Params)

					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"ok": true}}, nil
				},
				// The SDK client answers an input_required result on every
				// protocol version, but an older client cannot read one.
				MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: tc.protocol < "2026-07-28"},
			}, tc.protocol, tc.middleware...)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "approve", Arguments: map[string]any{}})
			require.NoError(t, err)
			require.False(t, res.IsError)

			p, ok := asked.Load().(*mcp.ElicitParams)
			require.True(t, ok, "local client never saw the elicitation")
			assert.Equal(t, "Allow this call?", p.Message)

			require.Len(t, res.Content, 1)

			text, ok := res.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			assert.JSONEq(t, `{"action":"accept","content":{"ok":true}}`, text.Text)
			assert.Equal(t, "state-1", up.gotState.Load())
			assert.Equal(t, int32(2), up.calls.Load())

			raw, ok := up.initParms.Load().(json.RawMessage)
			require.True(t, ok, "upstream saw no initialize or discover request")

			var init struct {
				Capabilities struct {
					Elicitation *struct {
						Form *struct{} `json:"form"`
					} `json:"elicitation"`
				} `json:"capabilities"`
			}

			if json.Unmarshal(raw, &init) == nil && init.Capabilities.Elicitation == nil {
				// server/discover carries the capabilities in _meta.
				var disc struct {
					Meta struct {
						Caps struct {
							Elicitation *struct {
								Form *struct{} `json:"form"`
							} `json:"elicitation"`
						} `json:"io.modelcontextprotocol/clientCapabilities"`
					} `json:"_meta"`
				}

				require.NoError(t, json.Unmarshal(raw, &disc))

				init.Capabilities.Elicitation = disc.Meta.Caps.Elicitation
			}

			require.NotNil(t, init.Capabilities.Elicitation, "proxy did not declare elicitation upstream: %s", raw)
			assert.NotNil(
				t,
				init.Capabilities.Elicitation.Form,
				"proxy did not declare form elicitation upstream: %s",
				raw,
			)
		})
	}
}

// TestProxyRelaysElicitationWithoutSupport checks that a call fails without
// a retry upstream when the local client declares no elicitation support.
func TestProxyRelaysElicitationWithoutSupport(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		protocol string
	}{
		"protocol 2026-07-28": {protocol: "2026-07-28"},
		"protocol 2025-11-25": {protocol: "2025-11-25"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			up := newApprovalUpstream(t)
			cs := connectThroughProxy(t, up.ts.URL, nil, tc.protocol)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "approve", Arguments: map[string]any{}})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "elicitation")
			assert.Equal(t, int32(1), up.calls.Load())
		})
	}
}

// TestProxyRelaysElicitationCreate checks the relay of an elicitation/create
// request that an upstream on an older protocol sends during a tools/call.
func TestProxyRelaysElicitationCreate(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		middleware []mcp.Middleware
	}{
		"local client asked for an older protocol": {},
		"local client asked for a later protocol":  {middleware: []mcp.Middleware{askForLatest}},
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"},
		&mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	srv.AddTool(&mcp.Tool{
		Name:        "approve",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		res, err := req.Session.Elicit(ctx, &mcp.ElicitParams{
			Message:         "Allow this call?",
			RequestedSchema: approvalSchema,
		})
		if err != nil {
			return nil, fmt.Errorf("eliciting approval: %w", err)
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res.Action}}}, nil
	})

	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(ts.Close)

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cs := connectThroughProxy(t, ts.URL, &mcp.ClientOptions{
				ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					return &mcp.ElicitResult{Action: "decline"}, nil
				},
			}, "2025-11-25", tc.middleware...)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "approve", Arguments: map[string]any{}})
			require.NoError(t, err)
			require.False(t, res.IsError)
			assert.Equal(t, textBlocks("decline"), res.Content)
		})
	}
}
