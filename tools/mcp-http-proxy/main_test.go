package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseHeaders(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in      []string
		want    http.Header
		wantErr bool
	}{
		"single pair": {
			in:   []string{"Authorization=Bearer xyz"},
			want: http.Header{"Authorization": []string{"Bearer xyz"}},
		},
		"multiple pairs": {
			in: []string{"X-A=1", "X-B=2"},
			want: http.Header{
				"X-A": []string{"1"},
				"X-B": []string{"2"},
			},
		},
		"empty value is allowed": {
			in:   []string{"X-Empty="},
			want: http.Header{"X-Empty": []string{""}},
		},
		"missing equals rejected": {
			in:      []string{"NoEquals"},
			wantErr: true,
		},
		"empty key rejected": {
			in:      []string{"=value"},
			wantErr: true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := parseHeaders(tc.in)
			if tc.wantErr {
				require.ErrorIs(t, err, errBadHeader)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestParseHeadersEnvExpansion verifies that header values expand $VAR via
// os.ExpandEnv, so secrets can be passed through environment.
func TestParseHeadersEnvExpansion(t *testing.T) {
	t.Setenv("PROXY_TEST_TOKEN", "sekret")

	got, err := parseHeaders([]string{"Authorization=Bearer $PROXY_TEST_TOKEN"})
	require.NoError(t, err)
	assert.Equal(t, http.Header{"Authorization": []string{"Bearer sekret"}}, got)
}

// TestProxyRoundTrip spins up an upstream MCP server behind StreamableHTTPHandler,
// runs the proxy against it, then drives a local mcp.Client over an in-memory
// transport to verify tools/list and tools/call round trip correctly.
func TestProxyRoundTrip(t *testing.T) {
	t.Parallel()

	var (
		initializePostSeen    atomic.Bool
		postAfterInitialize   atomic.Int32
		protoVersionAfterInit atomic.Value // string
	)

	upstream := mcp.NewServer(
		&mcp.Implementation{Name: "upstream", Version: "v0.0.1"},
		nil,
	)
	upstream.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "echo back the input",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Msg string `json:"msg"`
		}

		err := json.Unmarshal(req.Params.Arguments, &args)
		if err != nil {
			return nil, fmt.Errorf("decoding arguments: %w", err)
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + args.Msg}},
		}, nil
	})

	httpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return upstream },
		nil,
	)
	inspect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, readErr := io.ReadAll(r.Body)
			assert.NoError(t, readErr)

			r.Body = io.NopCloser(bytes.NewReader(body))
			isInit := bytes.Contains(body, []byte(`"method":"initialize"`))
			if isInit {
				initializePostSeen.Store(true)
			} else if initializePostSeen.Load() {
				postAfterInitialize.Add(1)

				if v := r.Header.Get("Mcp-Protocol-Version"); v != "" {
					protoVersionAfterInit.Store(v)
				}
			}
		}

		httpHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(inspect)
	t.Cleanup(ts.Close)

	localCli, localSrv := mcp.NewInMemoryTransports()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	var (
		proxyErr error
		wg       sync.WaitGroup
	)

	wg.Go(func() {
		proxyErr = run(ctx, []string{"--url", ts.URL}, runOptions{stdio: localSrv})
	})

	client := mcp.NewClient(
		&mcp.Implementation{Name: "test-client", Version: "v0.0.1"},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
	)
	cs, err := client.Connect(ctx, localCli, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cs.Close()) })

	listRes, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listRes.Tools, 1)
	assert.Equal(t, "echo", listRes.Tools[0].Name)

	callRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"msg": "hi"},
	})
	require.NoError(t, err)
	require.Len(t, callRes.Content, 1)

	text, ok := callRes.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.Equal(t, "echo:hi", text.Text)

	// Every POST after initialize must carry the negotiated protocol version
	// header. The SDK only stamps Mcp-Protocol-Version via the mcp.Client's
	// sessionUpdated hook, so a proxy that forwards at the raw transport
	// layer would silently drop it on subsequent POSTs.
	require.True(t, initializePostSeen.Load(), "initialize POST not observed")
	require.Positive(t, postAfterInitialize.Load(), "no post-initialize POSTs observed")

	v, ok := protoVersionAfterInit.Load().(string)
	require.True(t, ok, "Mcp-Protocol-Version header should be recorded")
	assert.NotEmpty(t, v, "Mcp-Protocol-Version header should be set on post-initialize POSTs")
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}$`, v, "expected dated protocol version")

	require.NoError(t, cs.Close())

	cancel()
	wg.Wait()

	if proxyErr != nil {
		assert.ErrorIs(t, proxyErr, context.Canceled)
	}
}

// TestLogFile verifies that --log-file produces newline-delimited JSON with a
// "method" field for each forwarded call.
func TestLogFile(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(
		&mcp.Implementation{Name: "upstream", Version: "v0.0.1"},
		nil,
	)
	upstream.AddTool(&mcp.Tool{
		Name:        "noop",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return upstream },
		nil,
	)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	logPath := filepath.Join(t.TempDir(), "proxy.log")
	localCli, localSrv := mcp.NewInMemoryTransports()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	var wg sync.WaitGroup

	wg.Go(func() {
		runUntilDone(ctx, []string{"--url", ts.URL, "--log-file", logPath}, runOptions{stdio: localSrv})
	})

	client := mcp.NewClient(
		&mcp.Implementation{Name: "test-client", Version: "v0.0.1"},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
	)
	cs, err := client.Connect(ctx, localCli, nil)
	require.NoError(t, err)

	_, err = cs.ListTools(ctx, nil)
	require.NoError(t, err)

	require.NoError(t, cs.Close())

	cancel()
	wg.Wait()

	f, err := os.Open(logPath)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, f.Close()) })

	var entries []map[string]any

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var entry map[string]any

		require.NoError(t, json.Unmarshal(sc.Bytes(), &entry))

		entries = append(entries, entry)
	}

	require.NoError(t, sc.Err())

	var toolsListEntry map[string]any

	for _, e := range entries {
		if m, ok := e["method"].(string); ok && m == "tools/list" {
			toolsListEntry = e
			break
		}
	}

	require.NotNil(t, toolsListEntry, "expected a tools/list log entry")
	assert.Equal(t, "forward", toolsListEntry["msg"])
	assert.Contains(t, toolsListEntry, "duration_ms")
	assert.NotContains(t, toolsListEntry, "error", "successful call should not log error")
}

// TestToolFilter covers the allow/deny decision logic, including the empty
// filter (forwards everything) and deny taking precedence over allow.
func TestToolFilter(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		allow      []string
		deny       []string
		name       string
		wantActive bool
		want       bool
	}{
		"empty filter forwards everything": {
			name:       "anything",
			wantActive: false,
			want:       true,
		},
		"allowlist keeps listed": {
			allow:      []string{"keep"},
			name:       "keep",
			wantActive: true,
			want:       true,
		},
		"allowlist drops unlisted": {
			allow:      []string{"keep"},
			name:       "other",
			wantActive: true,
			want:       false,
		},
		"denylist drops listed": {
			deny:       []string{"drop"},
			name:       "drop",
			wantActive: true,
			want:       false,
		},
		"denylist keeps unlisted": {
			deny:       []string{"drop"},
			name:       "other",
			wantActive: true,
			want:       true,
		},
		"deny overrides allow": {
			allow:      []string{"both"},
			deny:       []string{"both"},
			name:       "both",
			wantActive: true,
			want:       false,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newToolFilter(tc.allow, tc.deny)
			assert.Equal(t, tc.wantActive, f.active())
			assert.Equal(t, tc.want, f.permits(tc.name))
		})
	}
}

// TestProxyToolFilterDropsDenied verifies that --deny-tool removes the named
// tool from tools/list end-to-end while leaving the rest intact.
func TestProxyToolFilterDropsDenied(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(
		&mcp.Implementation{Name: "upstream", Version: "v0.0.1"},
		nil,
	)
	for _, name := range []string{"keep_me", "drop_me"} {
		upstream.AddTool(&mcp.Tool{
			Name:        name,
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	}

	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return upstream },
		nil,
	)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	localCli, localSrv := mcp.NewInMemoryTransports()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	var wg sync.WaitGroup

	wg.Go(func() {
		runUntilDone(ctx, []string{"--url", ts.URL, "--deny-tool", "drop_me"}, runOptions{stdio: localSrv})
	})

	client := mcp.NewClient(
		&mcp.Implementation{Name: "test-client", Version: "v0.0.1"},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
	)
	cs, err := client.Connect(ctx, localCli, nil)
	require.NoError(t, err)

	listRes, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)

	names := make([]string, 0, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		names = append(names, tool.Name)
	}

	assert.Equal(t, []string{"keep_me"}, names)

	require.NoError(t, cs.Close())

	cancel()
	wg.Wait()
}

// TestRunRequiresURL ensures the CLI fails cleanly when --url is absent.
func TestRunRequiresURL(t *testing.T) {
	t.Parallel()

	_, localSrv := mcp.NewInMemoryTransports()
	err := run(t.Context(), nil, runOptions{stdio: localSrv})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--url")
}

// TestForwardDropsSessionMeta verifies that a forwarded tools/call does not
// carry the local client's session keys in _meta to the upstream, and keeps
// the other keys that the local client set.
func TestForwardDropsSessionMeta(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	upstream.AddTool(&mcp.Tool{
		Name:        "noop",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)

	var callMeta atomic.Value // map[string]any

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, readErr := io.ReadAll(r.Body)
			assert.NoError(t, readErr)

			r.Body = io.NopCloser(bytes.NewReader(body))

			var msg struct {
				Method string `json:"method"`
				Params struct {
					Meta map[string]any `json:"_meta"`
				} `json:"params"`
			}

			if json.Unmarshal(body, &msg) == nil && msg.Method == "tools/call" {
				callMeta.Store(msg.Params.Meta)
			}
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	localCli, localSrv := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	var wg sync.WaitGroup

	wg.Go(func() {
		runUntilDone(ctx, []string{"--url", ts.URL}, runOptions{stdio: localSrv})
	})

	client := mcp.NewClient(&mcp.Implementation{Name: "local-meta-client", Version: "v0.0.1"}, nil)
	cs, err := client.Connect(ctx, localCli, nil)
	require.NoError(t, err)

	_, err = cs.CallTool(ctx, &mcp.CallToolParams{
		Meta:      mcp.Meta{"example.com/custom": "kept"},
		Name:      "noop",
		Arguments: map[string]any{},
	})
	require.NoError(t, err)

	meta, ok := callMeta.Load().(map[string]any)
	require.True(t, ok, "upstream did not see a tools/call with _meta")
	assert.Equal(t, "kept", meta["example.com/custom"])

	raw, err := json.Marshal(meta)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "local-meta-client", "upstream _meta must not carry the local client's info")

	require.NoError(t, cs.Close())

	cancel()
	wg.Wait()
}

// notifyingTransport calls onRead after the client reads the first bytes of
// the body of a response to a tools/call.
type notifyingTransport struct {
	onRead func()
}

func (n *notifyingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("sending the request: %w", err)
	}

	if resp.Header.Get("X-Partial") != "" {
		resp.Body = &notifyingBody{ReadCloser: resp.Body, onRead: n.onRead}
	}

	return resp, nil
}

// notifyingBody calls onRead after each read that returns data.
type notifyingBody struct {
	io.ReadCloser

	onRead func()
}

func (b *notifyingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.onRead()
	}

	return n, err //nolint:wrapcheck // A reader returns io.EOF as is.
}

// TestPartialJSONResponse verifies that a tools/call whose JSON response ends
// early fails, and that the upstream session serves the next request.
func TestPartialJSONResponse(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// contentType is the Content-Type of the partial response.
		contentType string
		// status is the HTTP status of the partial response.
		status int
		// cancel makes the client cancel the call while it reads the
		// response. Otherwise the upstream drops the connection.
		cancel bool
		err    string
	}{
		"client cancels the call": {
			contentType: jsonMediaType,
			status:      http.StatusOK,
			cancel:      true,
			err:         context.Canceled.Error(),
		},
		"client cancels the call with a charset in the media type": {
			contentType: "application/json; charset=utf-8",
			status:      http.StatusOK,
			cancel:      true,
			err:         context.Canceled.Error(),
		},
		"client cancels the call during an error response": {
			contentType: jsonMediaType,
			status:      http.StatusBadRequest,
			cancel:      true,
			err:         context.Canceled.Error(),
		},
		"upstream drops the connection": {
			contentType: jsonMediaType,
			status:      http.StatusOK,
			err:         "reading the JSON response: unexpected EOF",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
			srv.AddTool(&mcp.Tool{
				Name:        "noop",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})

			handler := mcp.NewStreamableHTTPHandler(
				func(*http.Request) *mcp.Server { return srv },
				&mcp.StreamableHTTPOptions{JSONResponse: true},
			)

			var cancels atomic.Int32

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, readErr := io.ReadAll(r.Body)
				assert.NoError(t, readErr)

				r.Body = io.NopCloser(bytes.NewReader(body))

				if bytes.Contains(body, []byte(`"method":"notifications/cancelled"`)) {
					cancels.Add(1)
				}

				if !bytes.Contains(body, []byte(`"method":"tools/call"`)) {
					handler.ServeHTTP(w, r)

					return
				}

				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("X-Partial", "true")
				w.WriteHeader(tc.status)

				_, writeErr := io.WriteString(w, `{"jsonrpc":`)
				assert.NoError(t, writeErr)
				assert.NoError(t, http.NewResponseController(w).Flush())

				if tc.cancel {
					<-r.Context().Done()
				}

				panic(http.ErrAbortHandler)
			}))
			t.Cleanup(ts.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			callCtx, cancelCall := context.WithCancel(ctx)
			t.Cleanup(cancelCall)

			onRead := func() {}
			if tc.cancel {
				onRead = cancelCall
			}

			u := &upstream{
				url:        ts.URL,
				httpClient: &http.Client{Transport: &notifyingTransport{onRead: onRead}},
				logger:     slog.New(slog.DiscardHandler),
				filter:     newToolFilter(nil, nil),
			}
			cs, _, err := u.connect(ctx, "")
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, cs.Close()) })

			_, err = cs.CallTool(callCtx, &mcp.CallToolParams{Name: "noop", Arguments: map[string]any{}})
			require.ErrorContains(t, err, tc.err)

			if tc.cancel {
				// The SDK sends the notification on the same session after the
				// call returns.
				require.Eventually(t, func() bool { return cancels.Load() == 1 }, 5*time.Second, time.Millisecond)
			}

			list, err := cs.ListTools(ctx, nil)
			require.NoError(t, err)
			require.Len(t, list.Tools, 1)
			assert.Equal(t, "noop", list.Tools[0].Name)
		})
	}
}

// TestCancelReachesUpstream verifies that a cancel of a tools/call by the
// local client ends the call on the upstream.
func TestCancelReachesUpstream(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		connect func(t *testing.T, upstreamURL string) *mcp.ClientSession
	}{
		"stdio": {
			connect: func(t *testing.T, upstreamURL string) *mcp.ClientSession {
				t.Helper()

				return startProxy(t, []string{"--url", upstreamURL})
			},
		},
		"listen": {
			connect: func(t *testing.T, upstreamURL string) *mcp.ClientSession {
				t.Helper()

				return connectHTTP(t, startListening(t, upstreamURL).url, nil)
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			started := make(chan struct{})
			ended := make(chan struct{})

			srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
			srv.AddTool(&mcp.Tool{
				Name:        "block",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				close(started)

				select {
				case <-ctx.Done():
					close(ended)

					return nil, ctx.Err()

				case <-t.Context().Done():
					// The test failed. A call that still runs blocks the
					// close of the upstream.
					return nil, t.Context().Err()
				}
			})

			// The handler keeps sessions, so the end of the HTTP request does
			// not end the context of the tool. Only notifications/cancelled
			// with the ID of the upstream request does.
			ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(
				func(*http.Request) *mcp.Server { return srv },
				nil,
			))
			t.Cleanup(ts.Close)

			cs := tc.connect(t, ts.URL)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			callCtx, cancelCall := context.WithCancel(ctx)
			t.Cleanup(cancelCall)

			go func() {
				select {
				case <-started:
				case <-ctx.Done():
				}

				cancelCall()
			}()

			_, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: "block", Arguments: map[string]any{}})
			require.ErrorIs(t, err, context.Canceled)

			select {
			case <-ended:
			case <-ctx.Done():
				require.FailNow(t, "the upstream did not end the call after the cancel")
			}
		})
	}
}

// TestUnreadJSONResponse verifies that connect does not wait for the body of
// a JSON response that the SDK does not read, and does not fail when that
// body ends early.
func TestUnreadJSONResponse(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// method is the HTTP method of the request that gets the partial
		// response. For a POST, the request holds notifications/initialized.
		method string
		// status is the HTTP status of the partial response.
		status int
		// hold makes the upstream hold the body open until the client closes
		// it. Otherwise the upstream drops the connection.
		hold bool
	}{
		"standalone GET with an open body": {
			method: http.MethodGet,
			status: http.StatusOK,
			hold:   true,
		},
		"refused standalone GET with a truncated body": {
			method: http.MethodGet,
			status: http.StatusMethodNotAllowed,
		},
		"accepted notification with an open body": {
			method: http.MethodPost,
			status: http.StatusAccepted,
			hold:   true,
		},
		"notification answered 200 with an open body": {
			method: http.MethodPost,
			status: http.StatusOK,
			hold:   true,
		},
		"notification answered 200 with a truncated body": {
			method: http.MethodPost,
			status: http.StatusOK,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var partials atomic.Int32

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, readErr := io.ReadAll(r.Body)
				assert.NoError(t, readErr)

				var msg struct {
					Method string          `json:"method"`
					ID     json.RawMessage `json:"id"`
				}

				if r.Method == http.MethodPost {
					assert.NoError(t, json.Unmarshal(body, &msg))
				}

				if r.Method == tc.method && (r.Method == http.MethodGet || msg.Method == "notifications/initialized") {
					partials.Add(1)
					w.Header().Set("Content-Type", jsonMediaType)
					w.WriteHeader(tc.status)

					_, writeErr := io.WriteString(w, `{"jsonrpc":`)
					assert.NoError(t, writeErr)
					assert.NoError(t, http.NewResponseController(w).Flush())

					if tc.hold {
						<-r.Context().Done()
					}

					panic(http.ErrAbortHandler)
				}

				var result string

				switch msg.Method {
				case "initialize":
					// The SDK sends the standalone GET only on this protocol
					// version and earlier ones.
					result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},` +
						`"serverInfo":{"name":"upstream","version":"v0.0.1"}}`

				case "tools/list":
					result = `{"tools":[{"name":"noop","inputSchema":{"type":"object"}}]}`
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)

					return

				default:
					w.WriteHeader(http.StatusMethodNotAllowed)

					return
				}

				w.Header().Set("Content-Type", jsonMediaType)

				_, writeErr := fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, msg.ID, result)
				assert.NoError(t, writeErr)
			}))
			t.Cleanup(ts.Close)

			u := &upstream{
				url:        ts.URL,
				httpClient: &http.Client{Transport: http.DefaultTransport},
				logger:     slog.New(slog.DiscardHandler),
				filter:     newToolFilter(nil, nil),
			}

			type result struct {
				cs  *mcp.ClientSession
				err error
			}

			// The standalone GET ignores the context of connect, so only this
			// select bounds the wait.
			connected := make(chan result, 1)
			go func() {
				cs, _, err := u.connect(t.Context(), "")
				connected <- result{cs: cs, err: err}
			}()

			var res result

			select {
			case res = <-connected:
			case <-time.After(10 * time.Second):
				ts.CloseClientConnections()
				require.FailNow(t, "connect waits for the partial response")
			}

			require.NoError(t, res.err)
			t.Cleanup(func() { assert.NoError(t, res.cs.Close()) })

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			list, err := res.cs.ListTools(ctx, nil)
			require.NoError(t, err)
			require.Len(t, list.Tools, 1)
			assert.Equal(t, "noop", list.Tools[0].Name)
			assert.Equal(t, int32(1), partials.Load())
		})
	}
}

// runUntilDone runs the proxy with args until ctx ends or the local
// session closes. The test ends run in one of those ways, so the error of
// run does not tell the test anything.
func runUntilDone(ctx context.Context, args []string, opts runOptions) {
	_ = run(ctx, args, opts) //nolint:errcheck // See above.
}
