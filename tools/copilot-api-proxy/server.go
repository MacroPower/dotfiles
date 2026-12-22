package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/copilot-api-proxy/auth"
)

const maxBodyBytes = 10 << 20 // 10 MiB

// Server serves the Anthropic Messages API from a Copilot subscription.
type Server struct {
	mgr    *auth.Manager
	client *http.Client
	log    *slog.Logger
	cfg    Config
}

// NewServer constructs a Server. The upstream client has no timeout so it can
// hold streaming responses open for the lifetime of a request. A nil logger
// discards output.
func NewServer(mgr *auth.Manager, cfg Config, logger *slog.Logger) *Server {
	return &Server{mgr: mgr, cfg: cfg, client: &http.Client{}, log: logger}
}

var (
	// discardLogger backs [Server.logger] when no logger is set, so a directly
	// constructed zero-value Server (as in tests) logs nothing rather than
	// panicking on a nil [*slog.Logger].
	discardLogger = slog.New(slog.DiscardHandler)

	// hopByHop headers must not be forwarded when relaying the upstream response.
	hopByHop = map[string]bool{
		"connection":          true,
		"keep-alive":          true,
		"proxy-authenticate":  true,
		"proxy-authorization": true,
		"te":                  true,
		"trailer":             true,
		"transfer-encoding":   true,
		"upgrade":             true,
		"content-length":      true,
	}
)

// logger returns the server's logger, or a discarding logger when unset.
func (s *Server) logger() *slog.Logger {
	if s.log == nil {
		return discardLogger
	}

	return s.log
}

// Handler returns the proxy's HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", s.handleMessages)
	mux.HandleFunc("POST /v1/messages/count_tokens", s.handleCountTokens)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("/", s.handleCatchAll)

	return mux
}

// message is the subset of an Anthropic message needed to choose routing
// headers.
type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type contentBlock struct {
	Type string `json:"type"`
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.logger().WarnContext(r.Context(), "rejected unauthorized request",
			slog.String("path", r.URL.Path),
			slog.String("remote", r.RemoteAddr),
		)
		writeAnthropicError(w, http.StatusUnauthorized, "authentication_error", "missing or invalid api key")

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeReadError(w, err)

		return
	}

	prepared, err := s.prepare(r.Context(), body)
	if err != nil {
		s.logger().WarnContext(r.Context(), "rejected invalid request body",
			slog.Any("error", err),
			slog.Int("bytes", len(body)),
		)
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())

		return
	}

	s.forward(w, r, prepared)
}

// preparedRequest is a request body that [Server.prepare] rewrote for
// Copilot, with the routing flags that it derived from the body.
type preparedRequest struct {
	initiator string
	body      []byte
	stream    bool
	vision    bool
}

// prepare rewrites the requested model to the configured Copilot model by tier
// and derives the routing flags (stream, initiator, vision) from the body.
// A model, stream, or messages field that does not decode keeps its zero
// value, so the request still goes upstream.
func (s *Server) prepare(ctx context.Context, body []byte) (preparedRequest, error) {
	var raw map[string]json.RawMessage

	err := json.Unmarshal(body, &raw)
	if err != nil {
		return preparedRequest{}, fmt.Errorf("parse request body: %w", err)
	}

	var (
		requested string
		out       preparedRequest
		msgs      []message
	)

	decodeField(raw, "model", &requested)
	decodeField(raw, "stream", &out.stream)
	decodeField(raw, "messages", &msgs)

	out.initiator, out.vision = scanMessages(msgs)

	mappedModel := s.cfg.ModelFor(requested)

	mapped, err := json.Marshal(mappedModel)
	if err != nil {
		return preparedRequest{}, fmt.Errorf("encode model: %w", err)
	}

	raw["model"] = mapped

	s.logger().DebugContext(ctx, "mapped model",
		slog.String("requested", requested),
		slog.String("mapped", mappedModel),
	)

	// Re-encode with HTML escaping disabled so prompt text containing <, >, or
	// & (XML tags like <system-reminder>, shell &&, comparison operators) is
	// preserved byte-for-byte, keeping prompt-cache prefixes intact.
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	err = enc.Encode(raw)
	if err != nil {
		return preparedRequest{}, fmt.Errorf("encode request body: %w", err)
	}

	out.body = bytes.TrimRight(buf.Bytes(), "\n")

	return out, nil
}

// decodeField decodes the field key of raw into v when raw holds the
// field. A field that does not decode leaves v unchanged.
func decodeField(raw map[string]json.RawMessage, key string, v any) {
	field, ok := raw[key]
	if ok {
		_ = json.Unmarshal(field, v) //nolint:errcheck // A field that does not decode keeps its zero value.
	}
}

// scanMessages derives the X-Initiator value and whether the request includes
// an image. The initiator is "agent" for any multi-turn or tool-bearing
// conversation (which does not consume a premium request) and "user"
// otherwise.
func scanMessages(msgs []message) (string, bool) {
	initiator := "user"

	vision := false
	for _, m := range msgs {
		// Anthropic carries tool results as tool_result blocks inside user
		// messages; the "tool" role check is defensive for non-Anthropic clients.
		if m.Role == "assistant" || m.Role == "tool" {
			initiator = "agent"
		}

		for _, b := range contentBlocks(m.Content) {
			switch b.Type {
			case "tool_result":
				initiator = "agent"
			case "image":
				vision = true
			}
		}
	}

	return initiator, vision
}

func contentBlocks(raw json.RawMessage) []contentBlock {
	if len(raw) == 0 {
		return nil
	}

	var blocks []contentBlock

	err := json.Unmarshal(raw, &blocks)
	if err != nil {
		return nil // string content carries no blocks
	}

	return blocks
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request, prepared preparedRequest) {
	ctx := r.Context()
	start := time.Now()

	// A single x-request-id is reused across the 401 retry so the upstream
	// sees one logical request; it also correlates this proxy's log lines.
	reqID := newRequestID()

	tok, err := s.mgr.Current(ctx)
	if err != nil {
		s.logger().WarnContext(ctx, "token acquisition before request",
			slog.String("request_id", reqID),
			slog.Any("error", err),
		)
		writeAuthError(w, err)

		return
	}

	resp, err := s.do(ctx, r, tok, prepared, reqID)
	if err != nil {
		s.logger().WarnContext(ctx, "upstream request error",
			slog.String("request_id", reqID),
			slog.Any("error", err),
		)
		writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())

		return
	}

	retried := false

	if resp.StatusCode == http.StatusUnauthorized {
		discardBody(ctx, s.logger(), resp.Body)

		s.logger().DebugContext(ctx, "refreshing session token after upstream 401",
			slog.String("request_id", reqID),
		)

		retried = true

		tok, err = s.mgr.ForceRefresh(ctx, tok.Bearer)
		if err != nil {
			s.logger().WarnContext(ctx, "token refresh after 401",
				slog.String("request_id", reqID),
				slog.Any("error", err),
			)
			writeAuthError(w, err)

			return
		}

		resp, err = s.do(ctx, r, tok, prepared, reqID)
		if err != nil {
			s.logger().WarnContext(ctx, "upstream request error after refresh",
				slog.String("request_id", reqID),
				slog.Any("error", err),
			)
			writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())

			return
		}
	}

	defer closeBody(ctx, s.logger(), resp.Body)

	status := resp.StatusCode

	// On a non-2xx the body is a small error envelope, not a stream, so capture
	// it before relaying. It is the single most useful field for diagnosing a
	// data-plane failure (e.g. a Business 404: path-not-found vs model-not-found
	// vs network-routing-blocked), which the status alone cannot distinguish.
	var errBody string

	if status >= http.StatusBadRequest {
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if readErr != nil {
			s.logger().DebugContext(ctx, "reading upstream error body",
				slog.String("request_id", reqID),
				slog.Any("error", readErr),
			)
		}

		errBody = truncate(string(b), 512)
		resp.Body = io.NopCloser(bytes.NewReader(b))
	}

	relay(w, resp)

	// Logged after relay so duration_ms covers streaming to the client. A
	// non-2xx upstream status is the proxy's most actionable signal, so it is
	// logged at warn; successful requests remain at info for a readable
	// trace.
	level := slog.LevelInfo
	attrs := []slog.Attr{
		slog.String("request_id", reqID),
		slog.Int("status", status),
		slog.String("initiator", prepared.initiator),
		slog.Bool("vision", prepared.vision),
		slog.Bool("stream", prepared.stream),
		slog.Bool("retried", retried),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()),
	}
	if status >= http.StatusBadRequest {
		level = slog.LevelWarn

		attrs = append(attrs,
			slog.String("upstream_url", tok.BaseURL+"/v1/messages"),
			slog.String("error_body", errBody),
		)
	}

	s.logger().LogAttrs(ctx, level, "request", attrs...)
}

func (s *Server) do(
	ctx context.Context,
	r *http.Request,
	tok auth.CopilotToken,
	prepared preparedRequest,
	reqID string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		tok.BaseURL+"/v1/messages",
		bytes.NewReader(prepared.body),
	)
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+tok.Bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Openai-Intent", "conversation-panel")
	req.Header.Set("X-Initiator", prepared.initiator)
	req.Header.Set("X-Request-ID", reqID)

	if prepared.vision {
		req.Header.Set("Copilot-Vision-Request", "true")
	}

	if prepared.stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	s.cfg.Editor.Apply(req.Header)

	// Forward the client's Anthropic protocol version unchanged, but filter the
	// beta opt-ins: Copilot's endpoint 400s on any beta it does not recognize,
	// and Claude Code routinely sends betas (advisor-tool-*, context-1m-*, ...)
	// that Copilot has not allowlisted. Only betas matching the configured allow
	// prefixes (and no deny prefix) survive; the rest are stripped.
	req.Header.Set("Anthropic-Version", headerOr(r, "Anthropic-Version", "2023-06-01"))

	betas := filterBetas(r.Header.Values("Anthropic-Beta"), s.cfg.BetaAllowPrefixes)
	if len(betas) > 0 {
		req.Header.Set("Anthropic-Beta", strings.Join(betas, ","))
	}

	s.logger().DebugContext(ctx, "forwarding to upstream",
		slog.String("request_id", reqID),
		slog.String("url", req.URL.String()),
		slog.Int("bytes", len(prepared.body)),
		slog.Any("betas_forwarded", betas),
	)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send upstream request: %w", err)
	}

	return resp, nil
}

func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.logger().WarnContext(r.Context(), "rejected unauthorized request",
			slog.String("path", r.URL.Path),
			slog.String("remote", r.RemoteAddr),
		)
		writeAnthropicError(w, http.StatusUnauthorized, "authentication_error", "missing or invalid api key")

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeReadError(w, err)

		return
	}

	// A rough local estimate; Claude Code uses this only for context-window
	// math and tolerates approximation.
	estimate := max(len(body)/4, 1)

	writeJSON(w, map[string]int{"input_tokens": estimate})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]string{"status": "ok"})
}

// handleCatchAll answers Claude Code's assorted startup probes with a benign
// 200 so warmup never hard-fails.
func (s *Server) handleCatchAll(w http.ResponseWriter, r *http.Request) {
	s.logger().DebugContext(r.Context(), "catch-all probe",
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
	)
	writeJSON(w, map[string]bool{"ok": true})
}

// writeJSON writes v as a JSON response body with a 200 status.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")

	// The status line goes out with the first write, so nothing can
	// report a failed write.
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck,errchkjson // See above.
}

// closeBody closes body and logs the error of the close at warn level.
func closeBody(ctx context.Context, log *slog.Logger, body io.Closer) {
	err := body.Close()
	if err != nil {
		log.WarnContext(ctx, "closing response body", slog.Any("error", err))
	}
}

// discardBody reads the rest of body and closes it, so that the client
// can reuse the connection. It logs each error at debug level, because
// a failed read or close costs only the connection.
func discardBody(ctx context.Context, log *slog.Logger, body io.ReadCloser) {
	_, err := io.Copy(io.Discard, body)
	if err != nil {
		log.DebugContext(ctx, "draining response body", slog.Any("error", err))
	}

	err = body.Close()
	if err != nil {
		log.DebugContext(ctx, "closing response body", slog.Any("error", err))
	}
}

func (s *Server) authorized(r *http.Request) bool {
	if s.cfg.MasterKey == "" {
		return true
	}

	if secretEqual(r.Header.Get("X-Api-Key"), s.cfg.MasterKey) {
		return true
	}

	const prefix = "Bearer "

	h := r.Header.Get("Authorization")

	return strings.HasPrefix(h, prefix) && secretEqual(h[len(prefix):], s.cfg.MasterKey)
}

// secretEqual compares two secrets in constant time.
func secretEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// writeReadError reports a body-read failure, distinguishing the size cap from
// other read errors such as a client disconnect.
func writeReadError(w http.ResponseWriter, err error) {
	var mbe *http.MaxBytesError

	if errors.As(err, &mbe) {
		writeAnthropicError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body too large")

		return
	}

	writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "could not read request body")
}

// relay copies the upstream response to the client, flushing as data arrives
// so SSE events reach the client immediately. Upstream errors are relayed with
// their status and body unchanged: Copilot's native endpoint already returns
// error bodies in the Anthropic format.
func relay(w http.ResponseWriter, resp *http.Response) {
	skip := connectionTokens(resp.Header)
	for k, vv := range resp.Header {
		lk := strings.ToLower(k)
		if hopByHop[lk] || skip[lk] {
			continue
		}

		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}

	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)

	buf := make([]byte, 16*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			_, werr := w.Write(buf[:n])
			if werr != nil {
				return
			}

			if canFlush {
				flusher.Flush()
			}
		}

		if rerr != nil {
			return
		}
	}
}

// connectionTokens returns the lowercased header names listed in the response's
// Connection header, which RFC 7230 marks hop-by-hop.
func connectionTokens(h http.Header) map[string]bool {
	tokens := map[string]bool{}
	for _, v := range h.Values("Connection") {
		for t := range strings.SplitSeq(v, ",") {
			if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
				tokens[t] = true
			}
		}
	}

	return tokens
}

func headerOr(r *http.Request, key, def string) string {
	if v := r.Header.Get(key); v != "" {
		return v
	}

	return def
}

// truncate shortens s to at most n bytes, appending an ellipsis marker when it
// trims, so a logged upstream error body remains bounded.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n] + "..."
}
