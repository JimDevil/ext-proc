package modelrouter

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
	"github.com/JimDevil/ext-proc/internal/plugin/plugintest"
)

func TestGenerationRequestRejectedWithoutBody(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
		for _, tc := range []struct {
			name  string
			extra map[string]string
			eos   bool
		}{
			{name: "explicit zero length", extra: map[string]string{"content-length": "0"}},
			{name: "no body expected", eos: true},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				p := newTestPlugin(t, nil)

				extra := map[string]string{"x-request-id": "validation-id"}
				for k, v := range tc.extra {
					extra[k] = v
				}
				hdrs := requestHeaders(path, "application/json", extra)
				ctx := plugintest.NewMockContext().
					WithEndOfStream(tc.eos).
					WithRequestInfo(plugin.RequestInfo{
						Method:    http.MethodPost,
						Path:      path,
						FullPath:  path,
						RequestID: "validation-id",
					})
				if err := p.OnRequestHeaders(ctx, hdrs); err != nil {
					t.Fatal(err)
				}

				assertGenerationRejection(t, ctx, path, "invalid_request_body", "request body must be a JSON object", "validation-id")
			})
		}
	}
}

func TestGenerationRequestBodyValidation(t *testing.T) {
	t.Parallel()

	bodies := []struct {
		body string
		code string
	}{
		{`{bad`, "invalid_request_body"},
		{`[]`, "invalid_request_body"},
		{`null`, "invalid_request_body"},
		{`123`, "invalid_request_body"},
		{`{}`, "invalid_request_error"},
		{`{"model":null}`, "invalid_request_error"},
		{`{"model":123}`, "invalid_request_error"},
		{`{"model":true}`, "invalid_request_error"},
		{`{"model":[]}`, "invalid_request_error"},
		{`{"model":{}}`, "invalid_request_error"},
		{`{"model":""}`, "invalid_request_error"},
		{`{"model":"  "}`, "invalid_request_error"},
	}
	paths := []string{"/v1/chat/completions", "/v1/messages?test=1", "/v1/responses"}

	for _, path := range paths {
		for _, tc := range bodies {
			t.Run(path+"/"+tc.body, func(t *testing.T) {
				t.Parallel()
				p := newTestPlugin(t, map[string]any{"enableOnPathSuffix": []any{"*"}})
				ctx := runRequest(t, p, http.MethodPost, path, "application/json", []byte(tc.body),
					map[string]string{"x-request-id": "validation-id"})

				message := "request body must be a JSON object"
				if tc.code == "invalid_request_error" {
					message = "model must be a non-empty string"
				}
				assertGenerationRejection(t, ctx, requestPath(path), tc.code, message, "validation-id")
			})
		}
	}
}

func TestGenerationValidationPreservesRoutingScope(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		method  string
		path    string
		ct      string
		cfg     map[string]any
		body    string
		routing bool
	}{
		{
			name: "valid model", method: http.MethodPost, path: "/v1/chat/completions",
			ct: "application/json", cfg: map[string]any{"modelToHeader": "x-higress-llm-model"},
			body: `{"model":"unregistered-model"}`, routing: true,
		},
		{
			name: "custom model key", method: http.MethodPost, path: "/v1/chat/completions",
			ct: "application/json", cfg: map[string]any{"modelKey": "deployment", "modelToHeader": "x-higress-llm-model"},
			body: `{"deployment":"custom"}`, routing: true,
		},
		{
			name: "other API", method: http.MethodPost, path: "/v1/embeddings",
			ct: "application/json", cfg: nil, body: `{bad`,
		},
		{
			name: "GET", method: http.MethodGet, path: "/v1/responses",
			ct: "application/json", cfg: nil, body: `{bad`,
		},
		{
			name: "text API", method: http.MethodPost, path: "/v1/chat/completions",
			ct: "text/plain", cfg: nil, body: `{bad`,
		},
		{
			name: "multipart API", method: http.MethodPost, path: "/v1/chat/completions",
			ct: "multipart/form-data; boundary=x", cfg: nil, body: `{bad`,
		},
		{
			name: "disabled path", method: http.MethodPost, path: "/v1/responses",
			ct: "application/json", cfg: map[string]any{"enableOnPathSuffix": []any{"/embeddings"}},
			body: `{bad`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, tc.cfg)
			ctx := runRequest(t, p, tc.method, tc.path, tc.ct, []byte(tc.body), nil)
			if ctx.Aborted() {
				t.Fatal("the request must not be rejected")
			}
			if tc.routing {
				if v, ok := ctx.LastHeaderValue("x-higress-llm-model"); !ok || v == "" {
					t.Fatalf("routing header missing: (%q,%v)", v, ok)
				}
			}
		})
	}
}

func assertGenerationRejection(t *testing.T, ctx *plugintest.MockContext, path, code, message, requestID string) {
	t.Helper()
	status, ok := ctx.CancelStatus()
	if !ok || status != http.StatusBadRequest {
		t.Fatalf("status = (%d,%v), want 400", status, ok)
	}
	body := []byte(ctx.CancelBody())
	if got := gjson.GetBytes(body, "error.type").String(); got != "invalid_request_error" {
		t.Fatalf("error.type = %q", got)
	}
	if got := gjson.GetBytes(body, "error.message").String(); got != message {
		t.Fatalf("error.message = %q, want %q", got, message)
	}

	headers := ctx.CancelHeaders()
	if hv, ok := headers["content-type"]; !ok || hv.Value != "application/json" {
		t.Fatalf("content-type header missing: %v", headers)
	}
	if requestID != "" {
		if hv, ok := headers["x-request-id"]; !ok || hv.Value != requestID {
			t.Fatalf("x-request-id header missing: %v", headers)
		}
	}

	if strings.HasSuffix(path, "/v1/messages") {
		if gjson.GetBytes(body, "error.code").Exists() {
			t.Fatal("the Anthropic envelope must not carry error.code")
		}
		if got := gjson.GetBytes(body, "type").String(); got != "error" {
			t.Fatalf("anthropic envelope type = %q", got)
		}
		if got := gjson.GetBytes(body, "request_id").String(); got != requestID {
			t.Fatalf("anthropic request_id = %q, want %q", got, requestID)
		}
		if hv, ok := headers["request-id"]; !ok || hv.Value != requestID {
			t.Fatalf("anthropic request-id header missing: %v", headers)
		}
	} else {
		if got := gjson.GetBytes(body, "error.code").String(); got != code {
			t.Fatalf("error.code = %q, want %q", got, code)
		}
		if gjson.GetBytes(body, "request_id").Exists() {
			t.Fatal("OpenAI envelope must not carry request_id")
		}
	}
}
