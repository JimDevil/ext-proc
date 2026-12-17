package modelrouter

import (
	"bytes"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"

	extproc "github.com/JimDevil/ext-proc/sdk"
	gfjson "github.com/gogf/gf/v2/encoding/gjson"
	"github.com/tidwall/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
	"github.com/JimDevil/ext-proc/internal/plugin/plugintest"
)

func newTestPlugin(t *testing.T, cfg map[string]any) *ModelRouter {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := New()
	var node *gfjson.Json
	if cfg != nil {
		node = gfjson.New(cfg)
	}
	if err := p.Init(node, logger); err != nil {
		t.Fatalf("plugin init failed: %v", err)
	}
	return p.(*ModelRouter)
}

// requestHeaders builds the lower-cased header map Envoy sends.
func requestHeaders(path, contentType string, extra map[string]string) extproc.AllHeaders {
	headers := extproc.AllHeaders{
		Headers:    map[string][]string{},
		RawHeaders: map[string][][]byte{},
	}
	add := func(name, value string) {
		name = strings.ToLower(name)
		headers.Headers[name] = append(headers.Headers[name], value)
		headers.RawHeaders[name] = append(headers.RawHeaders[name], []byte(value))
	}
	add(":path", path)
	if contentType != "" {
		add("content-type", contentType)
	}
	for name, value := range extra {
		add(name, value)
	}
	return headers
}

// runRequest executes the request headers -> body phases for one request.
func runRequest(t *testing.T, p *ModelRouter, method, path, contentType string, body []byte, extra map[string]string) *plugintest.MockContext {
	t.Helper()
	hdrs := requestHeaders(path, contentType, extra)
	ctx := plugintest.NewMockContext().
		WithEndOfStream(false).
		WithRequestInfo(plugin.RequestInfo{
			Method:    method,
			Path:      requestPath(path),
			FullPath:  path,
			RequestID: extra["x-request-id"],
		})
	if err := p.OnRequestHeaders(ctx, hdrs); err != nil {
		t.Fatalf("OnRequestHeaders failed: %v", err)
	}
	if ctx.Aborted() {
		return ctx
	}
	ctx.WithEndOfStream(true)
	if err := p.OnRequestBody(ctx, body); err != nil {
		t.Fatalf("OnRequestBody failed: %v", err)
	}
	return ctx
}

// runThrough executes a POST JSON request through the headers -> body phases.
func runThrough(t *testing.T, p *ModelRouter, path, contentType string, body []byte) *plugintest.MockContext {
	t.Helper()
	return runRequest(t, p, http.MethodPost, path, contentType, body, nil)
}

func TestModelRouterJSONBasics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  map[string]any
		body string

		// Expected routing header (empty name = expect no injection).
		wantHeaderName  string
		wantHeaderValue string
		// Expected provider header (empty name = expect no injection).
		wantProviderName  string
		wantProviderValue string
		// Expected body rewrite and the resulting model field.
		wantBodyRewritten bool
		wantBodyModel     string
	}{
		{
			name:            "injects the model routing header",
			cfg:             map[string]any{"modelToHeader": "x-higress-llm-model"},
			body:            `{"model":"glm-5.3","messages":[]}`,
			wantHeaderName:  "x-higress-llm-model",
			wantHeaderValue: "glm-5.3",
		},
		{
			name: "provider split rewrites the body",
			cfg: map[string]any{
				"modelToHeader":         "x-higress-llm-model",
				"addProviderHeader":     "x-provider",
				"keepOriginalModelName": false,
			},
			body:              `{"model":"ecloud/glm-5.3"}`,
			wantHeaderName:    "x-higress-llm-model",
			wantHeaderValue:   "ecloud/glm-5.3",
			wantProviderName:  "x-provider",
			wantProviderValue: "ecloud",
			wantBodyRewritten: true,
			wantBodyModel:     "glm-5.3",
		},
		{
			name: "provider split keeps the original model name",
			cfg: map[string]any{
				"modelToHeader":         "x-higress-llm-model",
				"addProviderHeader":     "x-provider",
				"keepOriginalModelName": true,
			},
			body:              `{"model":"ecloud/glm-5.3"}`,
			wantHeaderName:    "x-higress-llm-model",
			wantHeaderValue:   "ecloud/glm-5.3",
			wantProviderName:  "x-provider",
			wantProviderValue: "ecloud",
			wantBodyRewritten: false,
		},
		{
			name: "empty model leaves the request untouched",
			cfg:  map[string]any{"modelToHeader": "x-higress-llm-model"},
			body: `{"messages":[]}`,
		},
		{
			name: "invalid JSON is skipped",
			cfg:  map[string]any{"modelToHeader": "x-higress-llm-model"},
			body: `{"model":"glm-5.3",`,
		},
		{
			name: "no provider prefix means no provider header",
			cfg: map[string]any{
				"addProviderHeader": "x-provider",
			},
			body: `{"model":"glm-5.3"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, tt.cfg)
			ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(tt.body))

			if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); tt.wantHeaderName != "" && (!ok || v != tt.wantHeaderValue) {
				t.Fatalf("routing header mismatch: got (%q,%v), want %q", v, ok, tt.wantHeaderValue)
			}
			if v, ok := ctx.LastHeaderValue("x-provider"); tt.wantProviderName != "" && (!ok || v != tt.wantProviderValue) {
				t.Fatalf("provider header mismatch: got (%q,%v), want %q", v, ok, tt.wantProviderValue)
			}

			body, rewritten := ctx.Body()
			if rewritten != tt.wantBodyRewritten {
				t.Fatalf("body rewrite mismatch: got %v", rewritten)
			}
			if tt.wantBodyRewritten {
				if m := gjson.GetBytes(body, "model").String(); m != tt.wantBodyModel {
					t.Fatalf("rewritten model mismatch: got %q, want %q", m, tt.wantBodyModel)
				}
			}
		})
	}
}

func TestModelRouterPathSuffixGate(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})

	ctx := runThrough(t, p, "/v1/other-api", "application/json", []byte(`{"model":"glm-5.3"}`))
	if _, ok := ctx.LastHeaderValue("x-higress-llm-model"); ok {
		t.Fatal("non-enabled path must not inject the routing header")
	}

	ctx = runThrough(t, p, "/v1/chat/completions?foo=bar", "application/json", []byte(`{"model":"glm-5.3"}`))
	if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); !ok || v != "glm-5.3" {
		t.Fatalf("enabled path with query should still inject: %q %v", v, ok)
	}
}

func TestModelRouterAutoRouting(t *testing.T) {
	t.Parallel()

	autoCfg := func(defaultModel string) map[string]any {
		return map[string]any{
			"autoRouting": map[string]any{
				"enable":       true,
				"defaultModel": defaultModel,
				"rules": []any{
					// The rule matches Chinese text on purpose: it proves the
					// regex behaves correctly on unicode input.
					map[string]any{"pattern": "(?i)翻译|translate", "model": "ecloud/translate-model"},
				},
			},
		}
	}

	tests := []struct {
		name        string
		cfg         map[string]any
		body        string
		wantModel   string
		wantRewrite bool
	}{
		{
			name:        "rule matches the last user message",
			cfg:         autoCfg("ecloud/default-model"),
			body:        `{"model":"higress/auto","messages":[{"role":"system","content":"hi"},{"role":"user","content":"请帮我翻译这句话"}]}`,
			wantModel:   "ecloud/translate-model",
			wantRewrite: true,
		},
		{
			name:        "no rule match falls back to defaultModel",
			cfg:         autoCfg("ecloud/default-model"),
			body:        `{"model":"higress/auto","messages":[{"role":"user","content":"随便聊聊"}]}`,
			wantModel:   "ecloud/default-model",
			wantRewrite: true,
		},
		{
			name:        "no match and no defaultModel keeps the request as-is",
			cfg:         autoCfg(""),
			body:        `{"model":"higress/auto","messages":[{"role":"user","content":"随便聊聊"}]}`,
			wantModel:   "higress/auto",
			wantRewrite: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, tt.cfg)
			ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(tt.body))

			v, ok := ctx.LastHeaderValue("x-higress-llm-model")
			if tt.wantRewrite {
				if !ok || v != tt.wantModel {
					t.Fatalf("auto-routing header mismatch: got (%q,%v), want %q", v, ok, tt.wantModel)
				}
				body, rewritten := ctx.Body()
				if !rewritten {
					t.Fatal("auto routing should rewrite the body")
				}
				if m := gjson.GetBytes(body, "model").String(); m != tt.wantModel {
					t.Fatalf("rewritten model mismatch: got %q, want %q", m, tt.wantModel)
				}
			} else {
				if ok {
					t.Fatalf("routing header must not be injected: %q", v)
				}
				if _, rewritten := ctx.Body(); rewritten {
					t.Fatal("body must not be rewritten")
				}
			}
		})
	}
}

func TestModelRouterAutoRoutingUsesFixedHeader(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{
		"modelToHeader": "x-other-model",
		"autoRouting": map[string]any{
			"enable":       true,
			"defaultModel": "fallback-model",
		},
	})
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json",
		[]byte(`{"model":"higress/auto","messages":[{"role":"user","content":"hi"}]}`))

	if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); !ok || v != "fallback-model" {
		t.Fatalf("auto routing must use the fixed header: (%q,%v)", v, ok)
	}
	if _, ok := ctx.LastHeaderValue("x-other-model"); ok {
		t.Fatal("auto routing must not use the configured modelToHeader")
	}
}

func TestModelRouterMultipart(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_, _ = w.CreateFormFile("file", "audio.wav")
	fw, _ := w.CreateFormField("model")
	_, _ = fw.Write([]byte("ecloud/glm-5.3"))
	w.Close()

	p := newTestPlugin(t, map[string]any{
		"modelToHeader":     "x-higress-llm-model",
		"addProviderHeader": "x-provider",
	})
	ctx := runThrough(t, p, "/v1/audio/speech", "multipart/form-data; boundary="+w.Boundary(), buf.Bytes())

	if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); !ok || v != "ecloud/glm-5.3" {
		t.Fatalf("multipart routing header mismatch: got (%q,%v)", v, ok)
	}
	if v, ok := ctx.LastHeaderValue("x-provider"); !ok || v != "ecloud" {
		t.Fatalf("multipart provider header mismatch: got (%q,%v)", v, ok)
	}

	body, rewritten := ctx.Body()
	if !rewritten {
		t.Fatal("multipart body should be rewritten")
	}
	r := multipart.NewReader(bytes.NewReader(body), w.Boundary())
	found := false
	for {
		part, err := r.NextPart()
		if err != nil {
			break
		}
		if part.FormName() == "model" {
			var sb strings.Builder
			if _, err := io.Copy(&sb, part); err != nil {
				t.Fatalf("failed to read the rewritten part: %v", err)
			}
			if got := sb.String(); got != "glm-5.3" {
				t.Fatalf("multipart rewritten model mismatch: got %q", got)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("model field not found in the rewritten body")
	}
}

func TestModelRouterPreservesMultipartBoundaryCase(t *testing.T) {
	t.Parallel()

	// A boundary containing upper-case characters must survive untouched; the
	// content-type is only lower-cased for the media-type check.
	boundary := "AaB03x"
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.SetBoundary(boundary); err != nil {
		t.Fatal(err)
	}
	fw, _ := w.CreateFormField("model")
	_, _ = fw.Write([]byte("ecloud/glm-5.3"))
	w.Close()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
	ctx := runThrough(t, p, "/v1/audio/speech", "multipart/form-data; boundary="+boundary, buf.Bytes())
	if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); !ok || v != "ecloud/glm-5.3" {
		t.Fatalf("multipart with mixed-case boundary failed: (%q,%v)", v, ok)
	}
}

func TestModelRouterExplicitEmptyModelHeader(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": ""})
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(`{"model":"glm-5.3"}`))
	if _, ok := ctx.LastHeaderValue("x-higress-llm-model"); ok {
		t.Fatal("an explicitly empty modelToHeader must disable header injection")
	}
}

func TestModelRouterStreamedBodyIsSkipped(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
	ctx := plugintest.NewMockContext().WithRequestInfo(plugin.RequestInfo{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
	})
	h := requestHeaders("/v1/chat/completions", "application/json", nil)
	if err := p.OnRequestHeaders(ctx, h); err != nil {
		t.Fatalf("OnRequestHeaders failed: %v", err)
	}
	if err := p.OnRequestBody(ctx, []byte(`{"model":"glm-`)); err != nil {
		t.Fatalf("first chunk failed: %v", err)
	}
	ctx.WithEndOfStream(true)
	if err := p.OnRequestBody(ctx, []byte(`5.3"}`)); err != nil {
		t.Fatalf("final chunk failed: %v", err)
	}
	if _, ok := ctx.LastHeaderValue("x-higress-llm-model"); ok {
		t.Fatal("streamed bodies must not be treated as complete bodies")
	}
	if _, rewritten := ctx.Body(); rewritten {
		t.Fatal("streamed bodies must not be rewritten")
	}
}

func TestModelRouterRejectsInvalidHeaderValues(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(`{"model":"bad\u0000value"}`))
	if _, ok := ctx.LastHeaderValue("x-higress-llm-model"); ok {
		t.Fatal("a model value containing a control character must not be injected")
	}
	if _, rewritten := ctx.Body(); rewritten {
		t.Fatal("the body must be left untouched when the model value is invalid")
	}
}

func TestModelRouterInvalidConfigFailsFast(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  map[string]any
	}{
		{"pseudo model header", map[string]any{"modelToHeader": ":authority"}},
		{"protected provider header", map[string]any{"addProviderHeader": "x-envoy-upstream-rq-timeout-ms"}},
		{"invalid regex", map[string]any{"autoRouting": map[string]any{"enable": true, "rules": []any{map[string]any{"pattern": "(", "model": "m"}}}}},
		{"empty rule field", map[string]any{"autoRouting": map[string]any{"enable": true, "rules": []any{map[string]any{"pattern": "x"}}}}},
		{"invalid default model", map[string]any{"autoRouting": map[string]any{"enable": true, "defaultModel": "bad\nmodel"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := New()
			if err := p.Init(gfjson.New(tt.cfg), slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
				t.Fatal("expected config validation to fail")
			}
		})
	}
}

func TestModelRouterNilConfigInjectsNoHeader(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, nil)
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(`{"model":"glm-5.3"}`))
	if _, ok := ctx.LastHeaderValue("x-higress-llm-model"); ok {
		t.Fatal("modelToHeader has no default: nothing must be injected")
	}
	if _, rewritten := ctx.Body(); rewritten {
		t.Fatal("the body must not be rewritten without addProviderHeader")
	}
}

func TestModelRouterConfigParsing(t *testing.T) {
	t.Parallel()

	c, err := parseConfig(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if c.modelKey != "model" || c.modelToHeader != "" || c.enableRoutingKey {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if len(c.enableOnPathSuffix) != len(defaultPathSuffixes) {
		t.Fatalf("default suffix list mismatch: %v", c.enableOnPathSuffix)
	}

	c, err = parseConfig(gfjson.New(map[string]any{
		"modelToHeader":    "x-model",
		"enableRoutingKey": true,
	}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if c.modelToHeader != "x-model" || !c.enableRoutingKey {
		t.Fatalf("unexpected parsed config: %+v", c)
	}
}

func TestModelRouterClearsRouteCacheAfterInjection(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(`{"model":"glm-5.3"}`))
	if !ctx.RouteCacheCleared() {
		t.Fatal("injecting a routing header must clear Envoy's route cache")
	}
}

func TestModelRouterUpdatesContentLengthAfterBodyRewrite(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{
		"addProviderHeader":     "x-provider",
		"keepOriginalModelName": false,
	})
	ctx := runRequest(t, p, http.MethodPost, "/v1/chat/completions", "application/json",
		[]byte(`{"model":"ecloud/glm-5.3","stream":true}`),
		map[string]string{contentLengthHeader: "999"})

	body, rewritten := ctx.Body()
	if !rewritten {
		t.Fatal("provider split should rewrite the body")
	}
	length, ok := ctx.LastHeaderValue(contentLengthHeader)
	if !ok || length != strconv.Itoa(len(body)) {
		t.Fatalf("content-length mismatch: got (%q,%v), want %d", length, ok, len(body))
	}
}

func TestModelRouterLeavesContentLengthWhenBodyUnchanged(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
	ctx := runRequest(t, p, http.MethodPost, "/v1/chat/completions", "application/json",
		[]byte(`{"model":"ecloud/glm-5.3"}`),
		map[string]string{contentLengthHeader: "999"})

	if _, rewritten := ctx.Body(); rewritten {
		t.Fatal("the body should not be rewritten")
	}
	if _, ok := ctx.LastHeaderValue(contentLengthHeader); ok {
		t.Fatal("content-length must not be touched when the body is unchanged")
	}
}

func TestModelRouterDoesNotAddContentLengthWhenAbsent(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, map[string]any{
		"addProviderHeader":     "x-provider",
		"keepOriginalModelName": false,
	})
	ctx := runThrough(t, p, "/v1/chat/completions", "application/json", []byte(`{"model":"ecloud/glm-5.3"}`))

	if _, rewritten := ctx.Body(); !rewritten {
		t.Fatal("provider split should rewrite the body")
	}
	if _, ok := ctx.LastHeaderValue(contentLengthHeader); ok {
		t.Fatal("a request without content-length must stay without one")
	}
}
