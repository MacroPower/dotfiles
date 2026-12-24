package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/content"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/llmstxt"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/markdown"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/render"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/robots"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/rules"
	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/store"
)

const (
	defaultUserAgent = "MCP-Fetch"

	defaultMaxLength = 5000
	maxMaxLength     = 1_000_000
	maxResponseBytes = 10 * 1024 * 1024 // 10 MiB

	requestTimeout   = 30 * time.Second
	maxRedirects     = 10
	contentCacheSize = 64
	contentCacheTTL  = time.Hour

	// fetchCacheSize bounds the raw-response cache. Entries carry whole
	// bodies (up to maxResponseBytes), so it is kept smaller than the
	// derived-content cache; it only needs to cover the URLs a session
	// is actively paginating, retrying, or re-deriving.
	fetchCacheSize = 16

	// recordTimeout caps how long the deferred Record call will wait
	// when the request context has already been canceled. Detached
	// from the request via [context.WithoutCancel] so cancellation
	// does not lose the row.
	recordTimeout = 5 * time.Second

	// renderContentType is the content type of the page that a render
	// takes and of the HTML that it returns. The browser reads every
	// page as UTF-8, whatever charset the page declares.
	renderContentType = "text/html; charset=utf-8"

	// maxListedOversized caps how many subresource URLs the notice
	// about oversized subresources lists. The notice counts the rest.
	maxListedOversized = 3
)

var (
	// ErrHTTPStatus is returned when the HTTP response has a status >= 400.
	ErrHTTPStatus = errors.New("HTTP error")

	// ErrBadScheme is returned when a URL uses an unsupported scheme.
	ErrBadScheme = errors.New("unsupported URL scheme")

	// ErrDenied is returned when a URL is blocked by the configured rules.
	ErrDenied = errors.New("URL denied by rules")

	// toolErrors are sentinel errors surfaced to the caller as tool-level
	// failures rather than internal errors.
	toolErrors = []error{
		ErrHTTPStatus,
		ErrBadScheme,
		ErrDenied,
		robots.ErrDisallowed,
	}
)

// Input is the input schema for the fetch tool.
type Input struct {
	URL        string `json:"url"                  jsonschema:"URL to fetch"`
	Pattern    string `json:"pattern,omitzero"     jsonschema:"RE2 regex; return only matching lines (grep-style), applied before start_index/max_length"`
	MaxLength  int    `json:"max_length,omitzero"  jsonschema:"Maximum number of characters to return (default 5000)"`
	StartIndex int    `json:"start_index,omitzero" jsonschema:"Character offset to start reading from (default 0)"`
	Context    int    `json:"context,omitzero"     jsonschema:"Lines of context around each match (grep -C, default 0)"`
	Raw        bool   `json:"raw,omitzero"         jsonschema:"Return raw content without HTML-to-Markdown conversion"`
	IgnoreCase bool   `json:"ignore_case,omitzero" jsonschema:"Case-insensitive pattern (grep -i)"`
	Invert     bool   `json:"invert,omitzero"      jsonschema:"Return non-matching lines (grep -v)"`
	RenderJS   bool   `json:"render_js,omitzero"   jsonschema:"Execute the page's JavaScript in a headless browser before converting to Markdown (for SPAs and client-rendered pages); ignored with raw"`
}

// Handler holds the shared state for the fetch tool handler.
type Handler struct {
	contentCache *expirable.LRU[string, cachedContent]
	fetchCache   *expirable.LRU[string, cachedFetch]
	rules        *rules.Rules
	robots       *robots.Checker
	llms         *llmstxt.Finder
	renderer     *render.Renderer
	log          *slog.Logger
	store        *store.Store
	transport    *http.Transport
	client       *http.Client
	userAgent    string
	renderOpts   []render.Option
	checkRobots  bool
	checkLLMs    bool
}

// cachedFetch is the fetch-cache value: the facts of one network fetch,
// keyed by the requested URL. Every derived view (raw, markdown,
// rendered) comes from this one entry, so raw/plain/render_js requests
// for the same URL share a single network fetch and a failed render can
// be retried without refetching the page.
type cachedFetch struct {
	finalURL    *url.URL
	contentType string
	body        []byte
}

// cachedContent is the content-cache value: one derived view of a
// fetch (the processed output plus the JS-shell verdict, whether a
// JavaScript render produced the content, and the post-redirect
// origin), so hints, render stats, and the llms.txt probe remain
// correct on cache hits.
//
// A rendered view also carries the notice about the subresources that
// its render skipped, so a cache hit repeats the notice. A converted
// view carries the notice from [Handler.conversionNotice].
type cachedContent struct {
	processed        string
	origin           string
	renderNotice     string
	conversionNotice string
	jsShell          bool
	rendered         bool
}

// Option configures a [Handler] via [New].
//
// Functions of this type:
//   - [WithUserAgent]
//   - [WithCheckRobots]
//   - [WithCheckLLMs]
//   - [WithRules]
//   - [WithStore]
//   - [WithLogger]
//   - [WithTransport]
//   - [WithClient]
//   - [WithRenderOptions]
type Option func(*Handler)

// WithUserAgent sets the User-Agent header. See [Option].
func WithUserAgent(ua string) Option {
	return func(h *Handler) { h.userAgent = ua }
}

// WithCheckRobots toggles robots.txt enforcement. See [Option].
func WithCheckRobots(check bool) Option {
	return func(h *Handler) { h.checkRobots = check }
}

// WithCheckLLMs toggles llms.txt discovery and notice. See [Option].
func WithCheckLLMs(check bool) Option {
	return func(h *Handler) { h.checkLLMs = check }
}

// WithRules sets the URL allow/deny rules. See [Option].
func WithRules(r *rules.Rules) Option {
	return func(h *Handler) { h.rules = r }
}

// WithStore enables SQLite recording of fetch results. A nil store
// disables recording. See [Option].
func WithStore(s *store.Store) Option {
	return func(h *Handler) { h.store = s }
}

// WithLogger sets the structured logger. See [Option].
func WithLogger(l *slog.Logger) Option {
	return func(h *Handler) { h.log = l }
}

// WithTransport sets the HTTP transport used to build the handler's
// client (e.g. to configure a proxy). Ignored when [WithClient] supplies
// a client. See [Option].
func WithTransport(t *http.Transport) Option {
	return func(h *Handler) { h.transport = t }
}

// WithClient injects a pre-built HTTP client instead of constructing one
// from a transport. [New] still installs the redirect policy on it. See
// [Option].
func WithClient(c *http.Client) Option {
	return func(h *Handler) { h.client = c }
}

// WithRenderOptions appends options for the JavaScript renderer, e.g.
// [render.WithBudget] or subresource caps. See [Option].
func WithRenderOptions(opts ...render.Option) Option {
	return func(h *Handler) { h.renderOpts = append(h.renderOpts, opts...) }
}

// New constructs a [*Handler] from the given options. The content cache
// defaults to an in-memory expirable LRU and the logger defaults to
// discard, so a zero-option call returns a usable handler.
//
// New wires the HTTP client last: the redirect policy closes over the
// handler so every redirect hop re-runs URL validation and, on a
// cross-origin hop, the robots.txt check. The robots [*robots.Checker]
// and llms.txt [*llmstxt.Finder] share that same client so their probes
// obey the same redirect, proxy, and timeout policy.
func New(opts ...Option) *Handler {
	h := &Handler{
		userAgent:    defaultUserAgent,
		log:          slog.New(slog.DiscardHandler),
		contentCache: expirable.NewLRU[string, cachedContent](contentCacheSize, nil, contentCacheTTL),
		fetchCache:   expirable.NewLRU[string, cachedFetch](fetchCacheSize, nil, contentCacheTTL),
		checkRobots:  true,
		checkLLMs:    true,
	}

	for _, opt := range opts {
		opt(h)
	}

	if h.client == nil {
		transport := h.transport
		if transport == nil {
			transport = &http.Transport{}
		}

		h.client = &http.Client{Transport: transport, Timeout: requestTimeout}
	}

	h.robots = robots.New(h.client, h.userAgent, robots.WithLogger(h.log))
	h.llms = llmstxt.New(h.client, h.userAgent, llmstxt.WithLogger(h.log))
	h.renderer = render.New(h.client, append([]render.Option{
		render.WithRules(h.rules),
		render.WithLogger(h.log),
		render.WithUserAgent(h.userAgent),
	}, h.renderOpts...)...)
	// The options are consumed by the renderer; the handler has no
	// further use for the slice.
	h.renderOpts = nil

	h.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects")
		}

		err := h.validateURL(req.URL)
		if err != nil {
			return err
		}

		if h.enforceRobots(req.URL) && req.URL.Host != via[len(via)-1].URL.Host {
			return h.robots.Check(req.Context(), req.URL)
		}

		return nil
	}

	return h
}

// enforceRobots reports whether robots.txt applies to u: enforcement
// must be on globally and u must not match a robots exemption in the
// rules file. Exemptions are per-URL so a site fetched under human
// direction can opt out without disabling enforcement everywhere.
func (h *Handler) enforceRobots(u *url.URL) bool {
	return h.checkRobots && !h.rules.RobotsExempt(u)
}

// validateURL checks that the URL uses an allowed scheme and passes URL rules.
func (h *Handler) validateURL(u *url.URL) error {
	if !rules.AllowedScheme(u.Scheme) {
		return fmt.Errorf("%w: %s", ErrBadScheme, u.Scheme)
	}

	if reason := h.rules.Check(u); reason != "" {
		return fmt.Errorf("%w: %s", ErrDenied, reason)
	}

	return nil
}

// Handle is the MCP tool handler for "fetch".
func (h *Handler) Handle(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	input Input,
) (*mcp.CallToolResult, any, error) {
	maxLength := input.MaxLength
	if maxLength <= 0 {
		maxLength = defaultMaxLength
	}

	maxLength = min(maxLength, maxMaxLength)
	startIndex := max(input.StartIndex, 0)

	start := time.Now()

	// Sentinel outcome: every successful path overwrites this. If we
	// land in the deferred recorder without an outcome assignment
	// something failed and the row should reflect that.
	rec := store.FetchRecord{
		URL:        input.URL,
		MaxLength:  maxLength,
		StartIndex: startIndex,
		RawMode:    store.BoolToInt(input.Raw),
		Outcome:    store.OutcomeInternalError,
	}

	defer h.recordFetch(ctx, &rec, start)

	u, err := url.ParseRequestURI(input.URL)
	if err != nil {
		rec.Outcome = store.OutcomeInvalidURL
		rec.Error = err.Error()

		return nil, nil, fmt.Errorf("invalid URL: %w", err)
	}

	rec.Host = u.Host

	// Validate the grep pattern before any network request so a bad
	// pattern fails fast and never burns a fetch.
	if input.Pattern != "" {
		_, err = content.CompilePattern(input.Pattern, input.IgnoreCase)
		if err != nil {
			rec.Outcome = store.OutcomeBadPattern
			rec.Error = err.Error()

			return toolError(err), nil, nil
		}
	}

	err = h.validateURL(u)
	if err != nil {
		rec.Outcome = store.OutcomeDenied
		rec.Error = err.Error()

		h.log.WarnContext(ctx, "denied",
			slog.String("host", u.Host),
			slog.String("url", input.URL),
			slog.Any("error", err),
		)

		return toolError(err), nil, nil
	}

	if h.enforceRobots(u) {
		err = h.robots.Check(ctx, u)
		if err != nil {
			rec.Outcome = store.OutcomeRobotsDenied
			rec.Error = err.Error()

			h.log.WarnContext(ctx, "denied",
				slog.String("host", u.Host),
				slog.String("url", input.URL),
				slog.Any("error", err),
			)

			return toolError(err), nil, nil
		}
	}

	h.log.InfoContext(ctx, "allowed",
		slog.String("host", u.Host),
		slog.String("url", input.URL),
	)

	renderJS := input.RenderJS && !input.Raw
	rec.RenderJS = store.BoolToInt(renderJS)

	cacheKey := input.URL

	switch {
	case input.Raw:
		cacheKey += "|raw"
	case renderJS:
		cacheKey += "|js"
	}

	cached, ok := h.contentCache.Get(cacheKey)
	if !ok && renderJS && startIndex > 0 {
		// A continuation pages over whatever the first call returned.
		// When that call's render degraded, its content lives in the
		// plain slot; serving it keeps pagination consistent instead
		// of retrying the render for every page.
		cached, ok = h.contentCache.Get(input.URL)
	}

	var renderFailed bool

	if ok {
		rec.CacheHit = 1

		if cached.rendered {
			rec.RenderOK = 1
		}
	} else {
		var failure *mcp.CallToolResult

		cached, renderFailed, failure, err = h.buildContent(ctx, input, renderJS, cacheKey, &rec)
		if failure != nil || err != nil {
			return failure, nil, err
		}
	}

	processed := cached.processed
	origin := cached.origin
	jsShell := cached.jsShell

	// notices holds what the render and the conversion left out of the
	// result.
	var notices strings.Builder

	if startIndex == 0 {
		for _, notice := range []string{cached.renderNotice, cached.conversionNotice} {
			if notice != "" {
				notices.WriteString("\n\n" + notice)
			}
		}
	}

	filtered := processed

	if input.Pattern != "" {
		var matched bool

		filtered, matched, err = content.Grep(processed, input.Pattern, content.GrepOptions{
			IgnoreCase: input.IgnoreCase,
			Invert:     input.Invert,
			Context:    input.Context,
		})
		if err != nil {
			// The pattern compiled during pre-fetch validation, so a
			// failure here is internal rather than a bad-pattern case.
			rec.Outcome = store.OutcomeInternalError
			rec.Error = err.Error()

			return nil, nil, fmt.Errorf("filtering content: %w", err)
		}

		if !matched {
			notice := fmt.Sprintf("<no lines matched pattern %q>", input.Pattern)

			rec.Outcome = store.OutcomeOK
			rec.OutputBytes = len(notice)
			rec.Truncated = 0

			// A skipped script bundle or content that the conversion
			// left out can explain why no line matched.
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: notice + notices.String()}},
			}, nil, nil
		}
	}

	result, truncated := content.Paginate(filtered, startIndex, maxLength)

	rec.Outcome = store.OutcomeOK
	rec.OutputBytes = len(result)
	rec.Truncated = store.BoolToInt(truncated)

	if renderFailed && startIndex == 0 {
		result += "\n\n<javascript rendering failed; returning non-rendered content>"
	}

	result += notices.String()

	if jsShell && !renderJS && startIndex == 0 {
		result += "\n\n<page appears to require JavaScript; retry with render_js=true to execute it>"
	}

	if h.checkLLMs && startIndex == 0 && u.Path != "/llms.txt" {
		llmsURL := h.llms.Find(ctx, origin)
		if llmsURL != "" {
			result += fmt.Sprintf(
				"\n\n<llms.txt available at %s: an LLM-optimized index of this site>",
				llmsURL,
			)
		}
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: result}},
	}, nil, nil
}

// buildContent fetches input.URL, or takes the response from the fetch
// cache, and processes the body as input asks. When renderJS is set
// and the body is HTML, it renders the page in place of the processed
// body. It adds the result to the content cache and records the
// outcome of each step in rec. It returns the result with the render
// notice of the call, and it reports whether the render failed. When
// the fetch fails, it returns the result of [Handler.loadFetch].
func (h *Handler) buildContent(
	ctx context.Context,
	input Input,
	renderJS bool,
	cacheKey string,
	rec *store.FetchRecord,
) (cachedContent, bool, *mcp.CallToolResult, error) {
	fetched, failure, err := h.loadFetch(ctx, input.URL, rec)
	if failure != nil || err != nil {
		return cachedContent{}, false, failure, err
	}

	bodyIsHTML := isHTML(fetched.body, fetched.contentType)

	processed, conversionNotice, err := h.processBody(
		fetched.finalURL, fetched.body, fetched.contentType, input.Raw, false,
	)
	if err != nil {
		rec.Outcome = store.OutcomeInternalError
		rec.Error = err.Error()

		return cachedContent{}, false, nil, fmt.Errorf("processing response: %w", err)
	}

	var (
		renderNotice string
		renderFailed bool
	)

	if renderJS && bodyIsHTML {
		var (
			rendered       string
			renderedNotice string
			ok             bool
		)

		rendered, renderedNotice, renderNotice, ok = h.renderPage(
			ctx, fetched.finalURL, fetched.body, fetched.contentType,
		)
		if ok {
			processed = rendered
			conversionNotice = renderedNotice
			rec.RenderOK = 1
		} else {
			renderFailed = true
		}
	}

	entry := cachedContent{
		processed:        processed,
		origin:           fetched.finalURL.Scheme + "://" + fetched.finalURL.Host,
		conversionNotice: conversionNotice,
		rendered:         rec.RenderOK == 1,
	}

	if !input.Raw && (!renderJS || renderFailed) {
		entry.jsShell = bodyIsHTML && render.LooksLikeJSShell(fetched.body, processed)
	}

	// A render_js call that did not produce rendered content (the
	// render failed or the body is not HTML) stores its output in
	// the plain slot: the rendered slot must never pin
	// non-rendered content, a plain fetch can reuse the entry, and
	// a repeat render_js call retries from the cached fetch.
	key := cacheKey
	if renderJS && !entry.rendered {
		key = input.URL
	}

	// The plain slot holds no render notice, because a plain fetch
	// that reuses the entry ran no render.
	if entry.rendered {
		entry.renderNotice = renderNotice
	}

	h.contentCache.Add(key, entry)

	entry.renderNotice = renderNotice

	return entry, renderFailed, nil, nil
}

// loadFetch returns the response for rawURL from the fetch cache, or
// fetches rawURL and adds the response to the cache. It records the
// cache hit, or the status, the content type, and the size of the
// response, in rec. When the fetch fails, it records the outcome in
// rec. It then returns the tool error to show to the caller, or the
// error of the handler when the failure is not a tool error.
func (h *Handler) loadFetch(
	ctx context.Context,
	rawURL string,
	rec *store.FetchRecord,
) (cachedFetch, *mcp.CallToolResult, error) {
	fetched, fetchHit := h.fetchCache.Get(rawURL)
	if fetchHit {
		// No fresh HTTP: the same marker convention as a
		// content-cache hit (status_code remains 0).
		rec.CacheHit = 1

		return fetched, nil, nil
	}

	body, contentType, status, finalURL, err := h.doFetch(ctx, rawURL)
	if err != nil {
		rec.Error = err.Error()

		switch {
		case errors.Is(err, ErrHTTPStatus):
			rec.Outcome = store.OutcomeHTTPError
			rec.StatusCode = status

			return cachedFetch{}, toolError(err), nil

		case isToolError(err):
			rec.Outcome = store.OutcomeFetchError

			return cachedFetch{}, toolError(err), nil

		default:
			rec.Outcome = store.OutcomeFetchError

			return cachedFetch{}, nil, fmt.Errorf("fetching URL: %w", err)
		}
	}

	rec.StatusCode = status
	rec.ContentType = contentType
	rec.ResponseBytes = len(body)

	fetched = cachedFetch{body: body, contentType: contentType, finalURL: finalURL}
	h.fetchCache.Add(rawURL, fetched)

	return fetched, nil, nil
}

// recordFetch is the deferred recorder. It captures any panic so the
// row reflects the failure, persists the record on a context detached
// from the request (so client cancellation does not lose the row),
// then re-raises the panic so the runtime still surfaces the crash.
//
// Record errors are logged at slog Warn and never propagate to the
// MCP caller - the fetch already succeeded from their point of view.
func (h *Handler) recordFetch(ctx context.Context, rec *store.FetchRecord, start time.Time) {
	panicVal := recover()
	if panicVal != nil {
		// rec.Outcome is already OutcomeInternalError (the sentinel set
		// at the top of Handle); only the error string needs filling in.
		rec.Error = fmt.Sprintf("panic: %v", panicVal)

		h.log.ErrorContext(ctx, "fetch panic",
			slog.Any("panic", panicVal),
			slog.String("url", rec.URL),
		)
	}

	rec.DurationMs = time.Since(start).Milliseconds()

	if h.store != nil {
		recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()

		err := h.store.Record(recCtx, *rec)
		if err != nil {
			h.log.WarnContext(ctx, "recording fetch",
				slog.String("url", rec.URL),
				slog.Any("error", err),
			)
		}
	}

	if panicVal != nil {
		panic(panicVal)
	}
}

// doFetch performs the GET and returns the body, content type, status,
// and the final URL after redirects, the base the renderer must use so
// relative subresource URLs resolve against the right origin.
func (h *Handler) doFetch(
	ctx context.Context,
	rawURL string,
) ([]byte, string, int, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, "", 0, nil, fmt.Errorf("building request: %w", err)
	}

	req.Header.Set("User-Agent", h.userAgent)

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, "", 0, nil, fmt.Errorf("performing request: %w", err)
	}
	defer h.closeBody(ctx, resp.Body, rawURL)

	contentType := resp.Header.Get("Content-Type")
	finalURL := resp.Request.URL

	if resp.StatusCode >= 400 {
		return nil, contentType, resp.StatusCode, finalURL,
			fmt.Errorf("%w: status %d", ErrHTTPStatus, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, contentType, resp.StatusCode, finalURL,
			fmt.Errorf("reading response: %w", err)
	}

	return body, contentType, resp.StatusCode, finalURL, nil
}

// renderPage decodes body to UTF-8, runs the JavaScript render for
// pageURL (the final URL after redirects), and converts the resulting
// DOM. It reports ok=false when the render failed or produced no
// readable content, in which case the caller degrades to the plain
// conversion with a notice.
//
// The second result is the notice from [Handler.conversionNotice] about
// the content that the conversion left out.
//
// The third result is the notice from [Handler.oversizedNotice] about
// the subresources that the render skipped. It applies whether or not
// the render produced content, because a skipped script bundle is a
// common cause of an empty render.
func (h *Handler) renderPage(
	ctx context.Context,
	pageURL *url.URL,
	body []byte,
	contentType string,
) (string, string, string, bool) {
	page, err := markdown.Decode(body, contentType)
	if err != nil {
		h.log.WarnContext(ctx, "decoding page to render",
			slog.String("url", pageURL.String()),
			slog.Any("error", err),
		)

		return "", "", "", false
	}

	rendered, err := h.renderer.Render(ctx, pageURL.String(), render.Seed{
		Body:        page,
		ContentType: renderContentType,
	})
	notice := h.oversizedNotice(rendered.Oversized)

	var processed, conversionNotice string

	if err == nil {
		processed, conversionNotice, err = h.processBody(pageURL, rendered.HTML, renderContentType, false, true)
	}

	if err != nil {
		h.log.WarnContext(ctx, "render",
			slog.String("url", pageURL.String()),
			slog.Any("error", err),
		)

		return "", "", notice, false
	}

	if strings.TrimSpace(processed) == "" {
		// The scripts ran but left nothing readable; degrade to the
		// plain conversion. Even when that is also empty (a true SPA
		// shell whose bundle failed), a blank page must report as a
		// failed render, not pin an empty success in the cache.
		h.log.WarnContext(ctx, "render produced empty content",
			slog.String("url", pageURL.String()),
		)

		return "", "", notice, false
	}

	return processed, conversionNotice, notice, true
}

// oversizedNotice returns the result notice that names the byte cap
// and the subresources that a render skipped for exceeding it. It
// returns "" when urls is empty. The notice lists the first
// [maxListedOversized] URLs and counts the rest.
func (h *Handler) oversizedNotice(urls []string) string {
	if len(urls) == 0 {
		return ""
	}

	noun := "subresources"
	if len(urls) == 1 {
		noun = "subresource"
	}

	listed := strings.Join(urls[:min(len(urls), maxListedOversized)], ", ")
	if more := len(urls) - maxListedOversized; more > 0 {
		listed += fmt.Sprintf(", and %d more", more)
	}

	limit := humanize.IBytes(uint64(max(h.renderer.MaxSubresourceBytes(), 0)))

	return fmt.Sprintf(
		"<javascript rendering skipped %d %s larger than the %s cap, so content might be missing: %s>",
		len(urls), noun, limit, listed,
	)
}

// htmlSniffLen bounds the body prefix isHTML lowercases; the doctype
// or root tag sits at the very start of any document the sniff should
// accept.
const htmlSniffLen = 64

// isHTML reports whether the response should be treated as an HTML
// document, by content type or a prefix sniff. The sniff is
// case-insensitive and accepts a doctype, since HTML served without a
// text/html Content-Type overwhelmingly starts with `<!DOCTYPE html>`.
func isHTML(body []byte, contentType string) bool {
	if strings.Contains(contentType, "text/html") {
		return true
	}

	sniff := bytes.TrimSpace(body)
	if len(sniff) > htmlSniffLen {
		sniff = sniff[:htmlSniffLen]
	}

	sniff = bytes.ToLower(sniff)

	return bytes.HasPrefix(sniff, []byte("<!doctype html")) ||
		bytes.HasPrefix(sniff, []byte("<html"))
}

// processBody returns the body of the page at pageURL as the text of a
// result, and the notice from [Handler.conversionNotice]. It decodes the
// body to UTF-8, and converts HTML to Markdown when raw is not set. The
// rendered argument says whether body is the HTML after a JavaScript
// render.
func (h *Handler) processBody(
	pageURL *url.URL,
	body []byte,
	contentType string,
	raw, rendered bool,
) (string, string, error) {
	bodyIsHTML := isHTML(body, contentType)

	if !bodyIsHTML || raw {
		decode := markdown.DecodeText
		if bodyIsHTML {
			decode = markdown.Decode
		}

		text, err := decode(body, contentType)
		if err != nil {
			return "", "", fmt.Errorf("decoding text: %w", err)
		}

		var prefix string

		if contentType != "" {
			prefix = "Content-Type: " + contentType + "\n\n"
		}

		return prefix + string(text), "", nil
	}

	doc, err := markdown.Convert(body, contentType, pageURL)
	if err != nil {
		return "", "", fmt.Errorf("rendering markdown: %w", err)
	}

	return doc.Text, h.conversionNotice(doc, rendered), nil
}

// conversionNotice returns the result notice that says whether the
// conversion of a page left out content, and names the Markdown version
// that the page links. It returns "" when it has neither to report. The
// notice does not name a URL that the rules deny.
//
// For a rendered page, the notice does not suggest a search with raw,
// because raw returns the HTML from before the render.
func (h *Handler) conversionNotice(doc markdown.Document, rendered bool) string {
	var mdURL string

	if doc.MarkdownURL != nil && h.validateURL(doc.MarkdownURL) == nil {
		mdURL = doc.MarkdownURL.String()
	}

	switch {
	case doc.Incomplete && mdURL != "":
		return fmt.Sprintf(
			"<the conversion to Markdown left out part of this page; fetch the Markdown version at %s instead>",
			mdURL,
		)

	case doc.Incomplete && rendered:
		return "<the conversion to Markdown left out part of this page; raw=true returns only the HTML from before JavaScript ran>"

	case doc.Incomplete:
		return "<the conversion to Markdown left out part of this page; retry with raw=true and a pattern to search all of it>"

	case mdURL != "":
		return fmt.Sprintf("<Markdown version of this page available at %s>", mdURL)

	default:
		return ""
	}
}

func toolError(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}

func isToolError(err error) bool {
	for _, target := range toolErrors {
		if errors.Is(err, target) {
			return true
		}
	}

	return false
}

func (h *Handler) closeBody(ctx context.Context, body io.Closer, label string) {
	err := body.Close()
	if err != nil {
		h.log.WarnContext(
			ctx, "closing response body",
			slog.String("url", label),
			slog.Any("error", err),
		)
	}
}
