// Package fetch implements the MCP "fetch" tool: it retrieves a URL over
// HTTP, optionally extracts readable content and converts it to Markdown,
// applies grep-style line filtering and rune-window pagination, and
// returns the result.
//
// A [Handler] composes the independent policy packages around a single
// shared [*http.Client]: [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/rules]
// for URL allow/deny, [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/robots]
// for robots.txt, [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/llmstxt] for
// llms.txt discovery, and
// [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/store] for recording each
// attempt. The same allow/deny and robots checks run on every redirect
// hop. Content shaping is delegated to
// [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/content] (grep filtering
// and pagination) and
// [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/markdown] (HTML to
// Markdown). When the render_js input is set,
// [go.jacobcolvin.com/dotfiles/tools/mcp-fetch/render] executes the
// page's JavaScript in a headless browser first, best-effort: a failed
// or empty render degrades to the plain conversion with a notice. When
// a render skips subresources that are larger than the byte cap of the
// renderer, another notice names the cap and the skipped subresources,
// whether or not the render produced content.
//
// A result that is not converted, such as a text file or a page with the
// raw input, holds the body as UTF-8. The handler decodes the body before
// it filters or paginates the text.
//
// The conversion to Markdown can leave out content of a page. A notice
// then says so, and names the Markdown version that the page links. For
// a page without that version, the notice suggests the raw input. After
// a render, it says instead that the raw input returns only the HTML
// from before JavaScript ran. When the conversion is complete, the
// notice names only the Markdown version, which keeps the tables that
// the conversion flattens.
package fetch
