package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

// runUntilDone runs the proxy with args until ctx ends or the local
// session closes. The test ends run in one of those ways, so the error of
// run does not tell the test anything.
func runUntilDone(ctx context.Context, args []string, opts runOptions) {
	_ = run(ctx, args, opts) //nolint:errcheck // See above.
}
