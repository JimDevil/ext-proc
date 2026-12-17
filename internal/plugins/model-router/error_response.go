package modelrouter

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// Shared-state keys for the response-side model-not-found normalization.
const (
	sharedGenerationPathKey    = "modelrouter.generation-path"
	sharedInspectModelErrorKey = "modelrouter.inspect-model-error"
	sharedResponseStreamedKey  = "modelrouter.response-streamed"
	sharedResponseRequestIDKey = "modelrouter.response-request-id"
)

// modelErrorBufferLimit bounds how much of a 404 JSON error body is buffered
// for inspection; larger responses are passed through untouched.
const modelErrorBufferLimit = 64 * 1024

// isModelNotFoundResponse reports whether body is a model-not-found error from
// an OpenAI-compatible or Anthropic-compatible upstream.
func isModelNotFoundResponse(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	err := gjson.GetBytes(body, "error")
	if !err.IsObject() {
		return false
	}
	if err.Get("code").String() == "model_not_found" {
		return true
	}
	if err.Get("param").String() == "model" &&
		(strings.EqualFold(err.Get("type").String(), "NotFoundError") || err.Get("type").String() == "not_found_error") {
		return true
	}
	// OpenAI-compatible serving pools omit param/code in this specific error.
	// Require the known error type and exact message framing, not a loose
	// search for "model" which could also describe a different missing resource.
	message := err.Get("message").String()
	return (strings.EqualFold(err.Get("type").String(), "NotFoundError") || err.Get("type").String() == "not_found_error") &&
		strings.HasPrefix(message, "The model `") && strings.HasSuffix(message, "` does not exist.")
}

// generationErrorBody builds the error envelope for a rejected generation
// request: Anthropic shape for /v1/messages, OpenAI shape otherwise.
func generationErrorBody(path, message, param, code, requestID string) []byte {
	var envelope any
	if strings.HasSuffix(path, "/v1/messages") {
		envelope = struct {
			Type      string            `json:"type"`
			Error     map[string]string `json:"error"`
			RequestID string            `json:"request_id,omitempty"`
		}{"error", map[string]string{"type": "invalid_request_error", "message": message}, requestID}
	} else {
		var errorParam any
		if param != "" {
			errorParam = param
		}
		envelope = map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error", "param": errorParam, "code": code}}
	}
	body, _ := json.Marshal(envelope)
	return body
}
