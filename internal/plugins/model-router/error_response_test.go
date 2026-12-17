package modelrouter

import (
	"net/http"
	"strconv"
	"testing"

	extproc "github.com/JimDevil/ext-proc/sdk"
	"github.com/tidwall/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin/plugintest"
)

func headersFromPairs(pairs ...[2]string) extproc.AllHeaders {
	headers := extproc.AllHeaders{
		Headers:    map[string][]string{},
		RawHeaders: map[string][][]byte{},
	}
	for _, pair := range pairs {
		headers.Headers[pair[0]] = append(headers.Headers[pair[0]], pair[1])
		headers.RawHeaders[pair[0]] = append(headers.RawHeaders[pair[0]], []byte(pair[1]))
	}
	return headers
}

// newResponseScenario runs a valid generation request and leaves the context
// at the response-headers phase (a body is expected to follow).
func newResponseScenario(t *testing.T, p *ModelRouter, path, method, contentType string, body []byte) *plugintest.MockContext {
	t.Helper()
	ctx := runRequest(t, p, method, path, contentType, body, map[string]string{"x-request-id": "model-error-test"})
	if ctx.Aborted() {
		t.Fatal("the request was unexpectedly rejected")
	}
	ctx.WithEndOfStream(false)
	return ctx
}

func TestIsModelNotFoundResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want bool
	}{
		{
			"code model_not_found",
			`{"error":{"message":"Model not found.","type":"invalid_request_error","code":"model_not_found"}}`,
			true,
		},
		{
			"param model with NotFoundError",
			`{"error":{"message":"The model does not exist.","type":"NotFoundError","param":"model"}}`,
			true,
		},
		{
			"param model with not_found_error",
			`{"error":{"message":"The model does not exist.","type":"not_found_error","param":"model"}}`,
			true,
		},
		{
			"openai message framing",
			"{\"error\":{\"message\":\"The model `unknown` does not exist.\",\"type\":\"NotFoundError\",\"param\":null,\"code\":404}}",
			true,
		},
		{
			"other upstream resource",
			`{"error":{"code":"file_not_found","type":"NotFoundError","message":"Model configuration file not found."}}`,
			false,
		},
		{
			"type without param or framing",
			`{"error":{"type":"not_found_error","message":"another resource is missing"}}`,
			false,
		},
		{
			"no error object",
			`{"message":"model_not_found"}`,
			false,
		},
		{
			"invalid json",
			`{bad`,
			false,
		},
		{
			"empty body",
			``,
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isModelNotFoundResponse([]byte(tt.body)); got != tt.want {
				t.Fatalf("isModelNotFoundResponse(%s) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}

func TestGenerationErrorBody(t *testing.T) {
	t.Parallel()

	t.Run("openai envelope", func(t *testing.T) {
		t.Parallel()
		body := generationErrorBody("/v1/chat/completions", "The model is not available.", "model", "model_not_found", "req-1")
		if got := gjson.GetBytes(body, "error.message").String(); got != "The model is not available." {
			t.Fatalf("message = %q", got)
		}
		if got := gjson.GetBytes(body, "error.type").String(); got != "invalid_request_error" {
			t.Fatalf("type = %q", got)
		}
		if got := gjson.GetBytes(body, "error.param").String(); got != "model" {
			t.Fatalf("param = %q", got)
		}
		if got := gjson.GetBytes(body, "error.code").String(); got != "model_not_found" {
			t.Fatalf("code = %q", got)
		}
		if gjson.GetBytes(body, "request_id").Exists() {
			t.Fatal("the OpenAI envelope must not carry request_id")
		}
	})

	t.Run("openai envelope without param", func(t *testing.T) {
		t.Parallel()
		body := generationErrorBody("/v1/responses", "request body must be a JSON object", "", "invalid_request_body", "")
		if gjson.GetBytes(body, "error.param").Type.String() != "Null" {
			t.Fatalf("param = %s, want null", gjson.GetBytes(body, "error.param").Raw)
		}
	})

	t.Run("anthropic envelope", func(t *testing.T) {
		t.Parallel()
		body := generationErrorBody("/v1/messages", "The model is not available.", "model", "model_not_found", "req-2")
		if got := gjson.GetBytes(body, "type").String(); got != "error" {
			t.Fatalf("type = %q", got)
		}
		if got := gjson.GetBytes(body, "error.type").String(); got != "invalid_request_error" {
			t.Fatalf("error.type = %q", got)
		}
		if got := gjson.GetBytes(body, "request_id").String(); got != "req-2" {
			t.Fatalf("request_id = %q", got)
		}
	})

	t.Run("anthropic envelope without request id", func(t *testing.T) {
		t.Parallel()
		body := generationErrorBody("/v1/messages", "bad", "model", "model_not_found", "")
		if gjson.GetBytes(body, "request_id").Exists() {
			t.Fatal("request_id must be omitted when empty")
		}
	})
}

func TestModelNotFoundResponseNormalization(t *testing.T) {
	t.Parallel()

	errorBodies := []struct {
		name string
		body string
	}{
		{
			"code model_not_found",
			`{"error":{"message":"Request denied by Model Auth check. Model not found.","type":"invalid_request_error","param":"model","code":"model_not_found"}}`,
		},
		{
			"openai NotFoundError",
			"{\"error\":{\"message\":\"The model `unknown` does not exist.\",\"type\":\"NotFoundError\",\"param\":null,\"code\":404}}",
		},
		{
			"anthropic not_found_error",
			"{\"type\":\"error\",\"error\":{\"message\":\"The model `unknown` does not exist.\",\"type\":\"not_found_error\"}}",
		},
	}
	paths := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}

	for _, path := range paths {
		for _, errorBody := range errorBodies {
			t.Run(path+"/"+errorBody.name, func(t *testing.T) {
				t.Parallel()
				p := newTestPlugin(t, map[string]any{"modelToHeader": "x-higress-llm-model"})
				ctx := newResponseScenario(t, p, path, http.MethodPost, "application/json",
					[]byte(`{"model":"unknown","messages":[{"role":"user","content":"hi"}]}`))

				respHeaders := headersFromPairs(
					[2]string{":status", "404"},
					[2]string{"content-type", "application/json"},
					[2]string{"content-length", strconv.Itoa(len(errorBody.body))},
					[2]string{"x-request-id", "upstream-request-id"},
				)
				if err := p.OnResponseHeaders(ctx, respHeaders); err != nil {
					t.Fatal(err)
				}
				if !ctx.ResponseBodyBuffered() {
					t.Fatal("a bounded JSON 404 must request response buffering")
				}

				ctx.WithEndOfStream(true)
				if err := p.OnResponseBody(ctx, []byte(errorBody.body)); err != nil {
					t.Fatal(err)
				}

				status, ok := ctx.ResponseStatus()
				if !ok || status != http.StatusBadRequest {
					t.Fatalf("status = (%d,%v), want 400", status, ok)
				}
				if got, _ := ctx.LastHeaderValue("content-type"); got != "application/json" {
					t.Fatalf("content-type = %q", got)
				}
				body, replaced := ctx.Body()
				if !replaced {
					t.Fatal("the response body must be replaced")
				}
				if got, _ := ctx.LastHeaderValue("content-length"); got != strconv.Itoa(len(body)) {
					t.Fatalf("content-length = %q, want %d", got, len(body))
				}
				if got := gjson.GetBytes(body, "error.type").String(); got != "invalid_request_error" {
					t.Fatalf("error.type = %q", got)
				}
				if got := gjson.GetBytes(body, "error.message").String(); got != gjson.Get(errorBody.body, "error.message").String() {
					t.Fatalf("error.message = %q", got)
				}

				if path == "/v1/messages" {
					if got := gjson.GetBytes(body, "type").String(); got != "error" {
						t.Fatalf("anthropic envelope type = %q", got)
					}
					if got := gjson.GetBytes(body, "request_id").String(); got != "upstream-request-id" {
						t.Fatalf("request_id = %q", got)
					}
					if got, ok := ctx.LastHeaderValue("request-id"); !ok || got != "upstream-request-id" {
						t.Fatalf("request-id header = (%q,%v)", got, ok)
					}
				} else {
					if got := gjson.GetBytes(body, "error.code").String(); got != "model_not_found" {
						t.Fatalf("error.code = %q", got)
					}
					if got := gjson.GetBytes(body, "error.param").String(); got != "model" {
						t.Fatalf("error.param = %q", got)
					}
				}
			})
		}
	}
}

func TestModelNotFoundResponseUsesRequestIDFallback(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, nil)
	ctx := runRequest(t, p, http.MethodPost, "/v1/messages", "application/json",
		[]byte(`{"model":"unknown","messages":[{"role":"user","content":"hi"}]}`),
		map[string]string{"x-request-id": "request-id"})
	ctx.WithEndOfStream(false)

	errorBody := `{"error":{"code":"model_not_found","message":"Model not found."}}`
	respHeaders := headersFromPairs(
		[2]string{":status", "404"},
		[2]string{"content-type", "application/json"},
		[2]string{"content-length", strconv.Itoa(len(errorBody))},
	)
	if err := p.OnResponseHeaders(ctx, respHeaders); err != nil {
		t.Fatal(err)
	}
	ctx.WithEndOfStream(true)
	if err := p.OnResponseBody(ctx, []byte(errorBody)); err != nil {
		t.Fatal(err)
	}
	body, _ := ctx.Body()
	if got := gjson.GetBytes(body, "request_id").String(); got != "request-id" {
		t.Fatalf("request_id = %q, want the request header fallback", got)
	}
}

func TestModelNotFoundResponseCandidateNotRewritten(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		status string
		body   string
	}{
		{"other upstream resource", "404", `{"error":{"code":"file_not_found","type":"NotFoundError","message":"Model configuration file not found."}}`},
		{"unauthorized", "401", `{"error":{"code":"model_not_found","message":"Model not found."}}`},
		{"upstream unavailable", "503", `{"error":{"code":"model_not_found","message":"Model not found."}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, nil)
			ctx := newResponseScenario(t, p, "/v1/chat/completions", http.MethodPost, "application/json",
				[]byte(`{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`))

			respHeaders := headersFromPairs(
				[2]string{":status", tc.status},
				[2]string{"content-type", "application/json"},
				[2]string{"content-length", strconv.Itoa(len(tc.body))},
			)
			if err := p.OnResponseHeaders(ctx, respHeaders); err != nil {
				t.Fatal(err)
			}
			if tc.status != "404" && ctx.ResponseBodyBuffered() {
				t.Fatalf("status %s must not buffer the response", tc.status)
			}
			ctx.WithEndOfStream(true)
			if err := p.OnResponseBody(ctx, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			if _, ok := ctx.ResponseStatus(); ok {
				t.Fatal("the response status must not be rewritten")
			}
			if _, replaced := ctx.Body(); replaced {
				t.Fatal("the response body must not be replaced")
			}
		})
	}
}

func TestModelNotFoundResponseScope(t *testing.T) {
	t.Parallel()

	modelError := `{"error":{"code":"model_not_found","message":"Model not found."}}`
	cases := []struct {
		name        string
		method      string
		path        string
		requestType string
		requestBody string
		status      string
		responseCT  string
		encoding    string
		length      string
	}{
		{"valid response", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "200", "application/json", "", strconv.Itoa(len(modelError))},
		{"other response type", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "text/plain", "", strconv.Itoa(len(modelError))},
		{"compressed response", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "application/json", "gzip", strconv.Itoa(len(modelError))},
		{"missing content length", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "application/json", "", ""},
		{"zero content length", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "application/json", "", "0"},
		{"response too large", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "application/json", "", "65537"},
		{"invalid content length", http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`, "404", "application/json", "", "abc"},
		{"other API", http.MethodPost, "/v1/embeddings", "application/json", `{"model":"qwen-max"}`, "404", "application/json", "", strconv.Itoa(len(modelError))},
		{"multipart request", http.MethodPost, "/v1/chat/completions", "multipart/form-data; boundary=x", `{bad`, "404", "application/json", "", strconv.Itoa(len(modelError))},
		{"get models", http.MethodGet, "/v1/models", "application/json", ``, "404", "application/json", "", strconv.Itoa(len(modelError))},
		{"response cancellation", http.MethodPost, "/v1/responses/resp_123/cancel", "application/json", `{"model":"x","input":"hi"}`, "404", "application/json", "", strconv.Itoa(len(modelError))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, nil)
			ctx := newResponseScenario(t, p, tc.path, tc.method, tc.requestType, []byte(tc.requestBody))

			pairs := [][2]string{
				{":status", tc.status},
				{"content-type", tc.responseCT},
				{"content-length", tc.length},
			}
			if tc.encoding != "" {
				pairs = append(pairs, [2]string{"content-encoding", tc.encoding})
			}
			if tc.length == "" {
				pairs = pairs[:2]
			}
			if err := p.OnResponseHeaders(ctx, headersFromPairs(pairs...)); err != nil {
				t.Fatal(err)
			}
			if ctx.ResponseBodyBuffered() {
				t.Fatal("this response must not be buffered")
			}
			ctx.WithEndOfStream(true)
			if err := p.OnResponseBody(ctx, []byte(modelError)); err != nil {
				t.Fatal(err)
			}
			if _, ok := ctx.ResponseStatus(); ok {
				t.Fatal("the response status must not be rewritten")
			}
			if _, replaced := ctx.Body(); replaced {
				t.Fatal("the response body must not be replaced")
			}
		})
	}
}

func TestModelNotFoundResponseStreamedBodySkipped(t *testing.T) {
	t.Parallel()

	p := newTestPlugin(t, nil)
	ctx := newResponseScenario(t, p, "/v1/chat/completions", http.MethodPost, "application/json",
		[]byte(`{"model":"qwen-max","messages":[{"role":"user","content":"hi"}]}`))

	modelError := []byte(`{"error":{"code":"model_not_found","message":"Model not found."}}`)
	respHeaders := headersFromPairs(
		[2]string{":status", "404"},
		[2]string{"content-type", "application/json"},
		[2]string{"content-length", strconv.Itoa(len(modelError))},
	)
	if err := p.OnResponseHeaders(ctx, respHeaders); err != nil {
		t.Fatal(err)
	}

	// Envoy ignored the mode override and streamed the response: the first
	// chunk is not the whole body, and the final chunk must be skipped too.
	if err := p.OnResponseBody(ctx, modelError[:20]); err != nil {
		t.Fatal(err)
	}
	ctx.WithEndOfStream(true)
	if err := p.OnResponseBody(ctx, modelError); err != nil {
		t.Fatal(err)
	}

	if _, ok := ctx.ResponseStatus(); ok {
		t.Fatal("a streamed response must not be rewritten")
	}
	if _, replaced := ctx.Body(); replaced {
		t.Fatal("a streamed response body must not be replaced")
	}
}
