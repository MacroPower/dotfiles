package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newOutputUpstream serves one tool, list, behind a Streamable HTTP handler
// on protocol 2026-07-28. The tool has the given output schema, and each
// call returns result.
func newOutputUpstream(t *testing.T, schema json.RawMessage, result *mcp.CallToolResult) string {
	t.Helper()

	tool := &mcp.Tool{Name: "list", InputSchema: json.RawMessage(`{"type":"object"}`)}
	if schema != nil {
		tool.OutputSchema = schema
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	srv.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c := *result

		return &c, nil
	})

	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true},
	))
	t.Cleanup(ts.Close)

	return ts.URL
}

// TestProxyAdaptsStructuredOutput verifies that a local client on a protocol
// before 2026-07-28 gets only structured content and output schemas that are
// objects, and that a later client gets the output of the upstream unchanged.
func TestProxyAdaptsStructuredOutput(t *testing.T) {
	t.Parallel()

	const legacy, latest = "2025-11-25", "2026-07-28"

	arraySchema := json.RawMessage(`{"type":"array"}`)
	array := json.RawMessage(`[{"tag_name":"v1","id":1}]`)
	arrayValue := []any{map[string]any{"tag_name": "v1", "id": 1.0}}
	image := &mcp.ImageContent{MIMEType: "image/png", Data: []byte("png")}

	tests := map[string]struct {
		protocol       string
		schema         json.RawMessage
		structured     json.RawMessage
		content        []mcp.Content
		wantSchema     any
		wantStructured any
		wantContent    []mcp.Content
	}{
		"legacy client reads an array from the text of the upstream": {
			protocol:    legacy,
			schema:      arraySchema,
			structured:  array,
			content:     textBlocks("one release", `[{"id": 1, "tag_name": "v1"}]`),
			wantContent: textBlocks("one release", `[{"id": 1, "tag_name": "v1"}]`),
		},
		"legacy client gets text that the upstream left out": {
			protocol:    legacy,
			schema:      arraySchema,
			structured:  array,
			content:     textBlocks("one release"),
			wantContent: textBlocks("one release", `[{"id":1,"tag_name":"v1"}]`),
		},
		"legacy client reads an array from the text after an image": {
			protocol:    legacy,
			schema:      arraySchema,
			structured:  array,
			content:     append([]mcp.Content{image}, textBlocks(string(array))...),
			wantContent: append([]mcp.Content{image}, textBlocks(string(array))...),
		},
		"legacy client gets text for a primitive": {
			protocol:    legacy,
			schema:      json.RawMessage(`{"type":"integer"}`),
			structured:  json.RawMessage(`42`),
			wantContent: textBlocks(`42`),
		},
		"legacy client does not get a schema without a root type": {
			protocol:       legacy,
			schema:         json.RawMessage(`{"anyOf":[{"type":"object"},{"type":"array"}]}`),
			structured:     json.RawMessage(`{"n":1}`),
			content:        textBlocks(`{"n":1}`),
			wantStructured: map[string]any{"n": 1.0},
			wantContent:    textBlocks(`{"n":1}`),
		},
		"legacy client keeps an object": {
			protocol:       legacy,
			schema:         json.RawMessage(`{"type":"object"}`),
			structured:     json.RawMessage(`{"n":1}`),
			content:        textBlocks("one"),
			wantSchema:     map[string]any{"type": "object"},
			wantStructured: map[string]any{"n": 1.0},
			wantContent:    textBlocks("one"),
		},
		"legacy client keeps a result without structured content": {
			protocol:    legacy,
			content:     textBlocks("one"),
			wantContent: textBlocks("one"),
		},
		"latest client keeps an array": {
			protocol:       latest,
			schema:         arraySchema,
			structured:     array,
			content:        textBlocks("one release"),
			wantSchema:     map[string]any{"type": "array"},
			wantStructured: arrayValue,
			wantContent:    textBlocks("one release"),
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := &mcp.CallToolResult{Content: tc.content}
			if tc.structured != nil {
				result.StructuredContent = tc.structured
			}

			cs := connectThroughProxy(t, newOutputUpstream(t, tc.schema, result), nil, tc.protocol)

			// The second list comes from the cache of the upstream session.
			for range 2 {
				list, err := cs.ListTools(t.Context(), nil)
				require.NoError(t, err)
				require.Len(t, list.Tools, 1)
				assert.Equal(t, tc.wantSchema, list.Tools[0].OutputSchema)
			}

			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "list"})
			require.NoError(t, err)
			assert.Equal(t, tc.wantStructured, res.StructuredContent)
			assert.Equal(t, tc.wantContent, res.Content)
		})
	}
}

// TestListenAdaptsStructuredOutput verifies that --listen adapts the output
// for a client that asks for protocol 2026-07-28 in initialize. The listener
// negotiates an earlier version with such a client.
func TestListenAdaptsStructuredOutput(t *testing.T) {
	t.Parallel()

	upstreamURL := newOutputUpstream(t, json.RawMessage(`{"type":"array"}`), &mcp.CallToolResult{
		StructuredContent: json.RawMessage(`[1]`),
	})
	proxy := startListening(t, upstreamURL)

	header := http.Header{}
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28",` +
		`"capabilities":{},"clientInfo":{"name":"local","version":"v0.0.1"}}}`
	resp := postRaw(t.Context(), t, proxy.url, "", header, initialize) //nolint:bodyclose // readBody closes the body.
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, readBody(t, resp), `"protocolVersion":"2025-11-25"`)

	header.Set(sessionIDHeader, resp.Header.Get(sessionIDHeader))

	resp = postRaw(t.Context(), t, proxy.url, "", header, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	drainResponse(t, resp)

	resp = postRaw(t.Context(), t, proxy.url, "", header,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list","arguments":{}}}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := readBody(t, resp)
	assert.Contains(t, got, `"content":[{"type":"text","text":"[1]"}]`)
	assert.NotContains(t, got, "structuredContent")
}

// textBlocks returns one text block for each of texts.
func textBlocks(texts ...string) []mcp.Content {
	blocks := make([]mcp.Content, 0, len(texts))
	for _, text := range texts {
		blocks = append(blocks, &mcp.TextContent{Text: text})
	}

	return blocks
}

// readBody returns the body of resp and closes it.
func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()

	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	return string(data)
}
