// Package modelrouter is migrated from the higress model-router plugin
// (higress-group/higress plugins/wasm-go/extensions/model-router).
//
// Semantics aligned with the original:
//   - only active on paths matching enableOnPathSuffix;
//   - JSON bodies: the model name is extracted via modelKey and injected into
//     modelToHeader; for "provider/model" names the provider part goes into
//     addProviderHeader, and with keepOriginalModelName=false the body model is
//     rewritten to the de-prefixed value;
//   - multipart bodies: the model form field follows the same injection/split;
//   - a model value of "higress/auto" rewrites the target model from the
//     autoRouting rules (matched against the last user message) or
//     defaultModel, always routing through x-higress-llm-model;
//   - generation requests are validated before routing and rejected locally
//     when the body is not a JSON object with a non-empty model;
//   - with enableRoutingKey, the client-supplied X-SMG-Routing-Key is replaced
//     by a fingerprint of the API key and the original request body;
//   - a 404 model-not-found response from the upstream is normalized into the
//     protocol's invalid_request_error envelope.
//
// The original header-only route_not_found rewrite is not portable: it depends
// on Envoy's response.code_details property, which ext_proc does not expose.
package modelrouter

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	extproc "github.com/JimDevil/ext-proc/sdk"
	gfjson "github.com/gogf/gf/v2/encoding/gjson"
	"github.com/gogf/gf/v2/errors/gerror"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
)

// Shared-state keys between the headers and body phases (the body phase cannot
// read headers, so they must be stashed early).
const (
	sharedEnabledKey         = "modelrouter.enabled"
	sharedContentTypeKey     = "modelrouter.content-type"
	sharedRequestStreamedKey = "modelrouter.request-streamed"
	sharedContentLengthKey   = "modelrouter.request-content-length"
	sharedRoutingAuthKey     = "modelrouter.routing-key-auth"
	sharedRoutingProtocolKey = "modelrouter.routing-key-protocol"
	contentLengthHeader      = "content-length"
)

// ModelRouter is the model-routing plugin. Plugin instances are rebuilt whole
// on config hot reload — treat instances as immutable, no locking needed.
type ModelRouter struct {
	plugin.BasePlugin
	config *Config
	logger *slog.Logger
}

// New is the plugin factory.
func New() plugin.Plugin { return &ModelRouter{} }

// init self-registers the plugin.
func init() { plugin.Register("model-router", New) }

// Name implements plugin.Plugin.
func (m *ModelRouter) Name() string { return "model-router" }

// Init implements plugin.Plugin: parses the plugin-private config.
func (m *ModelRouter) Init(cfg *gfjson.Json, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	c, err := parseConfig(cfg, logger)
	if err != nil {
		return err
	}
	m.config = c
	m.logger = logger.With(slog.String("plugin", m.Name()))
	return nil
}

// OnRequestHeaders implements plugin.Plugin: applies the path gate, caches
// header data for the body phase, and rejects generation requests that cannot
// carry a body.
func (m *ModelRouter) OnRequestHeaders(ctx plugin.Context, headers extproc.AllHeaders) error {
	path, _ := headers.Get(":path")
	path = requestPath(path)

	enabled := m.pathEnabled(path)
	if err := ctx.SetValue(sharedEnabledKey, enabled); err != nil {
		return gerror.Wrap(err, "failed to cache the path gate")
	}
	if !enabled {
		return nil
	}

	contentType, _ := headers.Get("content-type")
	if err := ctx.SetValue(sharedContentTypeKey, contentType); err != nil {
		return gerror.Wrap(err, "failed to cache the content type")
	}
	if err := ctx.SetValue(sharedContentLengthKey, headers.Has(contentLengthHeader)); err != nil {
		return gerror.Wrap(err, "failed to cache the content-length presence")
	}

	if m.config.enableRoutingKey {
		// Drop any client-supplied key: only plugin-generated values may reach
		// the upstream scheduler.
		if err := ctx.RemoveHeader(smgRoutingKeyHeader); err != nil {
			return gerror.Wrap(err, "failed to remove the client-supplied routing key")
		}
		if auth := requestAuth(headers); auth != "" {
			if err := ctx.SetValue(sharedRoutingAuthKey, auth); err != nil {
				return gerror.Wrap(err, "failed to cache the request credentials")
			}
		}
		if err := ctx.SetValue(sharedRoutingProtocolKey, detectProtocol(path)); err != nil {
			return gerror.Wrap(err, "failed to cache the request protocol")
		}
	}

	if m.isGenerationRequest(ctx.RequestInfo().Method, path, contentType) {
		length, _ := headers.Get(contentLengthHeader)
		if strings.TrimSpace(length) == "0" || ctx.EndOfStream() {
			return m.rejectGenerationRequest(ctx, path, ctx.RequestInfo().RequestID,
				"request body must be a JSON object", "", "invalid_request_body")
		}
	}
	return nil
}

// OnRequestBody implements plugin.Plugin: validates generation requests,
// derives the routing key, then dispatches to the JSON / multipart handler.
func (m *ModelRouter) OnRequestBody(ctx plugin.Context, body []byte) error {
	if enabled, ok := ctx.GetValue(sharedEnabledKey); !ok {
		return nil
	} else if v, isBool := enabled.(bool); !isBool || !v {
		return nil
	}

	// Model extraction needs the complete body. Under Envoy's STREAMED body
	// mode a single chunk is not a complete JSON/multipart document. Remember
	// that a partial chunk was seen and skip the final chunk too, instead of
	// rewriting a body that Envoy has already forwarded in pieces.
	if !ctx.EndOfStream() {
		if err := ctx.SetValue(sharedRequestStreamedKey, true); err != nil {
			return gerror.Wrap(err, "failed to record a streamed body chunk")
		}
		return nil
	}
	if streamed, ok := ctx.GetValue(sharedRequestStreamedKey); ok {
		if v, isBool := streamed.(bool); isBool && v {
			m.logger.Debug("model-router requires a buffered body; skipping a streamed request")
			return nil
		}
	}

	contentType := m.cachedContentType(ctx)
	path := requestPath(ctx.RequestInfo().Path)

	if m.isGenerationRequest(ctx.RequestInfo().Method, path, contentType) {
		if !json.Valid(body) || !gjson.ParseBytes(body).IsObject() {
			return m.rejectGenerationRequest(ctx, path, ctx.RequestInfo().RequestID,
				"request body must be a JSON object", "", "invalid_request_body")
		}
		model := gjson.GetBytes(body, "model")
		if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
			return m.rejectGenerationRequest(ctx, path, ctx.RequestInfo().RequestID,
				"model must be a non-empty string", "model", "invalid_request_error")
		}
		if err := ctx.SetValue(sharedGenerationPathKey, path); err != nil {
			return gerror.Wrap(err, "failed to cache the generation request path")
		}
	}

	contentTypeLower := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.Contains(contentTypeLower, "application/json"):
		return m.handleJSONBody(ctx, body)
	case strings.Contains(contentTypeLower, "multipart/form-data"):
		return m.handleMultipartBody(ctx, body, contentType)
	}
	return nil
}

// handleJSONBody processes a JSON body (full semantics of higress's
// handleJsonBody).
func (m *ModelRouter) handleJSONBody(ctx plugin.Context, body []byte) error {
	// The routing key is derived from the original body, before any rewrite.
	m.setSMGRoutingKey(ctx, body)

	if !json.Valid(body) {
		// Client-controlled malformed input is not a server error; logging it
		// at Error would allow trivial log amplification.
		m.logger.Debug("request body is not valid JSON, skipping")
		return nil
	}

	model := gjson.GetBytes(body, m.config.modelKey).String()
	if model == "" {
		return nil
	}
	// The model is attacker-controlled: never write a value containing CR/LF
	// or another control character into a header. Envoy would reject the
	// mutation, and it would be a header-smuggling primitive otherwise.
	if err := extproc.ValidateHeaderValue([]byte(model)); err != nil {
		m.logger.Warn("ignoring an invalid model value", slog.String("error", err.Error()))
		return nil
	}

	// Auto-routing branch: the magic value higress/auto rewrites the target
	// model from rules / defaultModel. The original plugin always routes it
	// through the hardcoded x-higress-llm-model header, even when modelToHeader
	// is configured differently or empty.
	if m.config.enableAutoRouting && model == autoModelPrefix {
		target := m.resolveAutoModel(body)
		if target == "" {
			m.logger.Debug("auto routing matched no rule and defaultModel is empty; keeping the request as-is")
			return nil
		}
		if err := ctx.OverwriteHeader(autoRoutingHeader, extproc.HeaderValue{Value: target}); err != nil {
			return gerror.Wrap(err, "failed to inject the auto-routing model header")
		}
		ctx.ClearRouteCache()
		newBody, err := sjson.SetBytes(body, m.config.modelKey, target)
		if err != nil {
			return gerror.Wrap(err, "failed to rewrite the body during auto routing")
		}
		m.logger.Debug("auto routing rewrote the target model", slog.String("target", target))
		return m.replaceRequestBody(ctx, newBody)
	}

	// Regular branch: inject the model name into the routing header.
	if m.config.modelToHeader != "" {
		if err := ctx.OverwriteHeader(m.config.modelToHeader, extproc.HeaderValue{Value: model}); err != nil {
			return gerror.Wrap(err, "failed to inject the model routing header")
		}
		ctx.ClearRouteCache()
	}

	// provider/model prefix split.
	if m.config.addProviderHeader != "" {
		provider, rest, found := strings.Cut(model, "/")
		if !found {
			m.logger.Debug("model name has no provider prefix, skipping the provider header", slog.String("model", model))
			return nil
		}
		if err := ctx.OverwriteHeader(m.config.addProviderHeader, extproc.HeaderValue{Value: provider}); err != nil {
			return gerror.Wrap(err, "failed to inject the provider header")
		}
		ctx.ClearRouteCache()
		if !m.config.keepOriginalModelName {
			newBody, err := sjson.SetBytes(body, m.config.modelKey, rest)
			if err != nil {
				return gerror.Wrap(err, "failed to rewrite the body after the provider split")
			}
			m.logger.Debug("model name split by provider",
				slog.String("provider", provider), slog.String("model", rest))
			return m.replaceRequestBody(ctx, newBody)
		}
	}
	return nil
}

// setSMGRoutingKey writes the fingerprint header generated from the cached
// credentials, protocol, and the original (unmodified) request body.
func (m *ModelRouter) setSMGRoutingKey(ctx plugin.Context, body []byte) {
	if !m.config.enableRoutingKey {
		return
	}
	authValue, _ := ctx.GetValue(sharedRoutingAuthKey)
	auth, _ := authValue.(string)
	if auth == "" {
		return
	}
	protocolValue, _ := ctx.GetValue(sharedRoutingProtocolKey)
	protocol, _ := protocolValue.(string)

	value, ok := generateSMGRoutingKey(stripBearerPrefix(auth), body, protocol)
	if !ok {
		return
	}
	if err := ctx.OverwriteHeader(smgRoutingKeyHeader, extproc.HeaderValue{Value: value}); err != nil {
		// The key only affects scheduling locality; never fail the request.
		m.logger.Warn("failed to set the routing key header", slog.String("error", err.Error()))
	}
}

// replaceRequestBody replaces the request body and, when the original request
// carried content-length, keeps that header consistent with the new body.
func (m *ModelRouter) replaceRequestBody(ctx plugin.Context, body []byte) error {
	if err := ctx.ReplaceBody(body); err != nil {
		return gerror.Wrap(err, "failed to replace the request body")
	}
	present, _ := ctx.GetValue(sharedContentLengthKey)
	if v, isBool := present.(bool); isBool && v {
		if err := ctx.OverwriteHeader(contentLengthHeader, extproc.HeaderValue{Value: strconv.Itoa(len(body))}); err != nil {
			return gerror.Wrap(err, "failed to update content-length after rewriting the body")
		}
	}
	return nil
}

// OnResponseHeaders implements plugin.Plugin: when a generation request gets a
// bounded JSON 404, asks Envoy to buffer the response so the body can be
// inspected (and possibly normalized) in OnResponseBody.
func (m *ModelRouter) OnResponseHeaders(ctx plugin.Context, headers extproc.AllHeaders) error {
	path := m.generationPath(ctx)
	if path == "" {
		return nil
	}
	if status, _ := headers.Get(":status"); status != "404" || ctx.EndOfStream() {
		return nil
	}
	contentType, _ := headers.Get("content-type")
	if !strings.Contains(strings.ToLower(contentType), "application/json") {
		return nil
	}
	encoding, _ := headers.Get("content-encoding")
	if encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil
	}
	length, ok := headers.Get(contentLengthHeader)
	if !ok {
		// Without a length the response may be arbitrarily large or streamed;
		// buffering it would trade a clearer error for unbounded memory use.
		return nil
	}
	size, err := strconv.ParseUint(strings.TrimSpace(length), 10, 64)
	if err != nil || size == 0 || size > modelErrorBufferLimit {
		return nil
	}

	if err := ctx.SetValue(sharedInspectModelErrorKey, true); err != nil {
		return gerror.Wrap(err, "failed to cache the model-error inspection flag")
	}
	if requestID, ok := headers.Get("x-request-id"); ok && requestID != "" {
		if err := ctx.SetValue(sharedResponseRequestIDKey, requestID); err != nil {
			return gerror.Wrap(err, "failed to cache the response request id")
		}
	}
	ctx.BufferResponseBody()
	return nil
}

// OnResponseBody implements plugin.Plugin: rewrites a model-not-found 404 into
// the protocol's invalid_request_error envelope with a 400 status.
func (m *ModelRouter) OnResponseBody(ctx plugin.Context, body []byte) error {
	inspect, _ := ctx.GetValue(sharedInspectModelErrorKey)
	if v, isBool := inspect.(bool); !isBool || !v {
		return nil
	}
	// Only a whole buffered body may be rewritten; if Envoy ignored the mode
	// override and streamed the response, skip the final partial chunk too.
	if !ctx.EndOfStream() {
		return ctx.SetValue(sharedResponseStreamedKey, true)
	}
	if streamed, ok := ctx.GetValue(sharedResponseStreamedKey); ok {
		if v, isBool := streamed.(bool); isBool && v {
			// Envoy silently ignores mode_override when the filter config does
			// not set allow_mode_override: true — surface that misconfiguration
			// instead of leaving operators wondering why 404s stay 404s.
			m.logger.Warn("Envoy sent a streamed model-error response, the rewrite was skipped; set allow_mode_override: true in the ext_proc filter config")
			return nil
		}
	}

	if !isModelNotFoundResponse(body) {
		return nil
	}

	path := m.generationPath(ctx)
	requestIDValue, _ := ctx.GetValue(sharedResponseRequestIDKey)
	requestID, _ := requestIDValue.(string)
	if requestID == "" {
		requestID = ctx.RequestInfo().RequestID
	}
	message := gjson.GetBytes(body, "error.message").String()

	if requestID != "" && strings.HasSuffix(path, "/v1/messages") {
		if err := ctx.OverwriteHeader("request-id", extproc.HeaderValue{Value: requestID}); err != nil {
			return gerror.Wrap(err, "failed to set the response request id")
		}
	}
	replacement := generationErrorBody(path, message, "model", "model_not_found", requestID)
	if err := ctx.OverwriteResponseStatus(http.StatusBadRequest); err != nil {
		return gerror.Wrap(err, "failed to rewrite the model-not-found status")
	}
	if err := ctx.OverwriteHeader("content-type", extproc.HeaderValue{Value: "application/json"}); err != nil {
		return gerror.Wrap(err, "failed to rewrite the model-not-found content type")
	}
	if err := ctx.OverwriteHeader(contentLengthHeader, extproc.HeaderValue{Value: strconv.Itoa(len(replacement))}); err != nil {
		return gerror.Wrap(err, "failed to rewrite the model-not-found content length")
	}
	return ctx.ReplaceBody(replacement)
}

// rejectGenerationRequest short-circuits with a 400 error envelope.
func (m *ModelRouter) rejectGenerationRequest(ctx plugin.Context, path, requestID, message, param, code string) error {
	headers := map[string]extproc.HeaderValue{
		"content-type": {Value: "application/json"},
	}
	if requestID != "" {
		headers["x-request-id"] = extproc.HeaderValue{Value: requestID}
		if strings.HasSuffix(path, "/v1/messages") {
			headers["request-id"] = extproc.HeaderValue{Value: requestID}
		}
	}
	body := generationErrorBody(path, message, param, code, requestID)
	if err := ctx.CancelRequest(http.StatusBadRequest, headers, string(body)); err != nil {
		return gerror.Wrap(err, "failed to reject the generation request")
	}
	return nil
}

// isGenerationRequest reports whether the request belongs to an LLM generation
// API whose body contract the plugin validates. Custom model keys and
// non-JSON APIs retain their existing routing contract.
func (m *ModelRouter) isGenerationRequest(method, path, contentType string) bool {
	if m.config.modelKey != "model" || method != http.MethodPost {
		return false
	}
	if contentType != "" && !strings.Contains(strings.ToLower(contentType), "application/json") {
		return false
	}
	return strings.HasSuffix(path, "/v1/chat/completions") ||
		strings.HasSuffix(path, "/v1/messages") ||
		strings.HasSuffix(path, "/v1/responses")
}

// pathEnabled applies the suffix gate ("*" matches everything).
func (m *ModelRouter) pathEnabled(path string) bool {
	for _, suffix := range m.config.enableOnPathSuffix {
		if suffix == "*" || strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func (m *ModelRouter) cachedContentType(ctx plugin.Context) string {
	value, _ := ctx.GetValue(sharedContentTypeKey)
	contentType, _ := value.(string)
	return contentType
}

func (m *ModelRouter) generationPath(ctx plugin.Context) string {
	value, _ := ctx.GetValue(sharedGenerationPathKey)
	path, _ := value.(string)
	return path
}

// requestPath strips the query string before suffix matching.
func requestPath(fullPath string) string {
	if idx := strings.Index(fullPath, "?"); idx != -1 {
		return fullPath[:idx]
	}
	return fullPath
}

// requestAuth extracts the API key from the request headers. Authorization is
// checked first; when absent, the alternatives used by Anthropic and other
// clients are checked in order. The raw value (which may keep a "Bearer "
// prefix) is returned.
func requestAuth(headers extproc.AllHeaders) string {
	for _, name := range []string{"authorization", "x-api-key", "x-authorization", "anthropic-api-key"} {
		if v, ok := headers.Get(name); ok && v != "" {
			return v
		}
	}
	return ""
}

// resolveAutoModel is the auto-routing decision: match the text of the last
// user message against the rules in order, falling back to defaultModel.
func (m *ModelRouter) resolveAutoModel(body []byte) string {
	if userMsg := extractLastUserMessage(body); userMsg != "" {
		for _, rule := range m.config.autoRoutingRules {
			if rule.pattern.MatchString(userMsg) {
				m.logger.Debug("auto-routing rule matched",
					slog.String("pattern", rule.pattern.String()), slog.String("model", rule.model))
				return rule.model
			}
		}
	}
	return m.config.defaultModel
}

// extractLastUserMessage extracts the text of the last role=user message in
// the messages array (also handles the array-content rich form, aligned with
// the higress implementation).
func extractLastUserMessage(body []byte) string {
	messages := gjson.GetBytes(body, "messages")
	if !messages.Exists() || !messages.IsArray() {
		return ""
	}

	var last string
	for _, msg := range messages.Array() {
		if msg.Get("role").String() != "user" {
			continue
		}
		content := msg.Get("content")
		if content.IsArray() {
			for _, item := range content.Array() {
				if item.Get("type").String() == "text" {
					last = item.Get("text").String()
				}
			}
		} else {
			last = content.String()
		}
	}
	return last
}

// handleMultipartBody processes a multipart body: rewrites the model form
// field (aligned with higress's handleMultipartBody).
func (m *ModelRouter) handleMultipartBody(ctx plugin.Context, body []byte, contentType string) error {
	// A malformed multipart body is client-controlled input: pass it through
	// instead of surfacing a plugin error (aligned with the source plugin).
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		m.logger.Debug("ignoring a multipart body with a malformed content type", slog.String("error", err.Error()))
		return nil
	}
	boundary, ok := params["boundary"]
	if !ok {
		m.logger.Debug("ignoring a multipart body without a boundary")
		return nil
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var out bytes.Buffer
	writer := multipart.NewWriter(&out)
	if err := writer.SetBoundary(boundary); err != nil {
		m.logger.Debug("ignoring a multipart body with an unusable boundary", slog.String("error", err.Error()))
		return nil
	}

	modified := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			m.logger.Debug("ignoring a malformed multipart body", slog.String("error", err.Error()))
			return nil
		}
		content, err := io.ReadAll(part)
		if err != nil {
			m.logger.Debug("ignoring a multipart part that cannot be read", slog.String("error", err.Error()))
			return nil
		}

		if part.FormName() == m.config.modelKey {
			model := string(content)
			if err := extproc.ValidateHeaderValue([]byte(model)); err != nil {
				m.logger.Warn("ignoring an invalid multipart model value", slog.String("error", err.Error()))
				if err := writePart(writer, part.Header, model); err != nil {
					return err
				}
				continue
			}
			if m.config.modelToHeader != "" {
				if err := ctx.OverwriteHeader(m.config.modelToHeader, extproc.HeaderValue{Value: model}); err != nil {
					return gerror.Wrap(err, "failed to inject the model routing header")
				}
				ctx.ClearRouteCache()
			}
			if m.config.addProviderHeader != "" {
				provider, rest, found := strings.Cut(model, "/")
				if found {
					if err := extproc.ValidateHeaderValue([]byte(provider)); err != nil {
						m.logger.Warn("ignoring an invalid multipart provider value", slog.String("error", err.Error()))
					} else if err := ctx.OverwriteHeader(m.config.addProviderHeader, extproc.HeaderValue{Value: provider}); err != nil {
						return gerror.Wrap(err, "failed to inject the provider header")
					}
					ctx.ClearRouteCache()
					if !m.config.keepOriginalModelName {
						// Rewrite this part's model value (other parts pass through).
						if err := writePart(writer, part.Header, rest); err != nil {
							return err
						}
						modified = true
						m.logger.Debug("multipart part split by provider",
							slog.String("provider", provider), slog.String("model", rest))
						continue
					}
				}
			}
		}

		if err := writePart(writer, part.Header, string(content)); err != nil {
			return err
		}
	}

	if err := writer.Close(); err != nil {
		return gerror.Wrap(err, "failed to finish the multipart writer")
	}
	if modified {
		return m.replaceRequestBody(ctx, out.Bytes())
	}
	return nil
}

// writePart writes one multipart part (must reuse the outer writer so the
// boundary stays consistent).
func writePart(writer *multipart.Writer, header textproto.MIMEHeader, content string) error {
	w, err := writer.CreatePart(header)
	if err != nil {
		return gerror.Wrap(err, "failed to create a multipart part")
	}
	if _, err := w.Write([]byte(content)); err != nil {
		return gerror.Wrap(err, "failed to write part content")
	}
	return nil
}
