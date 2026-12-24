package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// anyOutputProtocol is the first protocol version whose tools can return
// structured content other than a JSON object (SEP-2106). The SDK keeps the
// constant unexported.
const anyOutputProtocol = "2026-07-28"

// acceptsAnyOutput reports whether the local client that sent req accepts
// structured content other than a JSON object. The _meta of each request
// names the protocol version on 2026-07-28 and later. A session that starts
// with initialize negotiates an earlier version, even when the client asks
// for a later one. So the function does not read the version that the client
// asked for.
func acceptsAnyOutput(req mcp.Request) bool {
	// The params of tools/list are a nil pointer when the client leaves them
	// out, and GetMeta panics on such a pointer.
	params := req.GetParams()
	if p, ok := params.(*mcp.ListToolsParams); ok && p == nil {
		return false
	}

	version, ok := params.GetMeta()[mcp.MetaKeyProtocolVersion].(string)

	return ok && version >= anyOutputProtocol
}

// withObjectOutputSchemas returns a copy of res for a local client on a
// protocol before [anyOutputProtocol]. The copy leaves out each output
// schema whose root type is not "object", because such a client rejects the
// schema. The upstream session caches the tools of res, so the function does
// not change them.
func withObjectOutputSchemas(res *mcp.ListToolsResult) *mcp.ListToolsResult {
	out := *res
	out.Tools = make([]*mcp.Tool, 0, len(res.Tools))

	for _, tool := range res.Tools {
		schema, ok := tool.OutputSchema.(map[string]any)
		if tool.OutputSchema != nil && (!ok || schema["type"] != "object") {
			c := *tool
			c.OutputSchema = nil
			tool = &c
		}

		out.Tools = append(out.Tools, tool)
	}

	return &out
}

// withObjectOutput returns res for a local client on a protocol before
// [anyOutputProtocol]. Such a client rejects a whole result whose structured
// content is not a JSON object. So the function returns a copy without that
// structured content, and the content of the copy holds the value as JSON
// text. It returns any other res unchanged.
func withObjectOutput(res *mcp.CallToolResult) (*mcp.CallToolResult, error) {
	if _, ok := res.StructuredContent.(map[string]any); ok || res.StructuredContent == nil {
		return res, nil
	}

	out := *res
	out.StructuredContent = nil

	// SEP-2106 requires the upstream to send the JSON text as well, but an
	// upstream might send only a summary.
	if !hasJSONText(res.Content, res.StructuredContent) {
		data, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return nil, fmt.Errorf("encoding the structured content: %w", err)
		}

		out.Content = append(slices.Clone(res.Content), &mcp.TextContent{Text: string(data)})
	}

	return &out, nil
}

// hasJSONText reports whether a text block of content holds value as JSON.
func hasJSONText(content []mcp.Content, value any) bool {
	for _, c := range content {
		text, ok := c.(*mcp.TextContent)
		if !ok {
			continue
		}

		var got any

		if json.Unmarshal([]byte(text.Text), &got) == nil && reflect.DeepEqual(got, value) {
			return true
		}
	}

	return false
}
