package modelrouter

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin/plugintest"
)

// collectingHash implements hash.Hash and records every byte written so tests
// can inspect the exact fingerprint material.
type collectingHash struct{ buf bytes.Buffer }

func (c *collectingHash) Write(p []byte) (int, error) { return c.buf.Write(p) }
func (c *collectingHash) Sum(b []byte) []byte         { return append(b, c.buf.Bytes()...) }
func (c *collectingHash) Reset()                      { c.buf.Reset() }
func (c *collectingHash) Size() int                   { return 0 }
func (c *collectingHash) BlockSize() int              { return 0 }

func mustGenerateKey(t *testing.T, apiKey string, body []byte, protocol string) string {
	t.Helper()
	key, ok := generateSMGRoutingKey(apiKey, body, protocol)
	if !ok {
		t.Fatalf("generateSMGRoutingKey(%q, %s, %q) returned no key", apiKey, body, protocol)
	}
	return key
}

// ---------------------------------------------------------------------------
// generateSMGRoutingKey
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyDeterministic(t *testing.T) {
	t.Parallel()

	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	k1 := mustGenerateKey(t, "sk-abc", body, protocolOpenAIChat)
	k2 := mustGenerateKey(t, "sk-abc", body, protocolOpenAIChat)
	if k1 != k2 {
		t.Fatal("the routing key must be deterministic")
	}
	if len(k1) != 64 {
		t.Fatalf("key length = %d, want 64 (SHA-256 hex)", len(k1))
	}
}

func TestGenerateSMGRoutingKeyDifferentAPIKey(t *testing.T) {
	t.Parallel()

	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk-abc", body, protocolOpenAIChat) == mustGenerateKey(t, "sk-xyz", body, protocolOpenAIChat) {
		t.Fatal("different API keys must produce different routing keys")
	}
}

func TestGenerateSMGRoutingKeyDifferentContent(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"world"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("different user content must produce different routing keys")
	}
}

func TestGenerateSMGRoutingKeyNoUserMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		body     string
		protocol string
	}{
		{"system only", `{"messages":[{"role":"system","content":"sys"}]}`, protocolOpenAIChat},
		{"assistant only", `{"messages":[{"role":"assistant","content":"hi"}]}`, protocolOpenAIChat},
		{"empty messages", `{"messages":[]}`, protocolOpenAIChat},
		{"no messages", `{"model":"test"}`, protocolOpenAIChat},
		{"invalid json", `{not json`, protocolOpenAIChat},
		{"responses no input", `{"model":"gpt-4o"}`, protocolResponses},
		{"responses input null", `{"input":null}`, protocolResponses},
		{"responses array no user", `{"input":[{"type":"message","role":"system","content":"s"},{"type":"message","role":"assistant","content":"a"}]}`, protocolResponses},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, ok := generateSMGRoutingKey("sk", []byte(tt.body), tt.protocol); ok {
				t.Fatal("no user message means no routing key")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// System prompt head+tail bounding
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeySystemHeadTailConsistent(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 1200)
	tail := strings.Repeat("b", 1200)
	body1 := []byte(`{"messages":[{"role":"system","content":"` + head + strings.Repeat("x", 1000) + tail + `"},{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"messages":[{"role":"system","content":"` + head + strings.Repeat("y", 1000) + tail + `"},{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) != mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("the system middle outside the head/tail budget must not affect the key")
	}
}

func TestGenerateSMGRoutingKeySystemHeadChange(t *testing.T) {
	t.Parallel()

	tail := strings.Repeat("b", 600)
	body1 := []byte(`{"messages":[{"role":"system","content":"` + strings.Repeat("a", 600) + strings.Repeat("x", 1000) + tail + `"},{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"messages":[{"role":"system","content":"` + strings.Repeat("c", 600) + strings.Repeat("x", 1000) + tail + `"},{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("a system head change must change the key")
	}
}

func TestGenerateSMGRoutingKeySystemTailChange(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 600)
	body1 := []byte(`{"messages":[{"role":"system","content":"` + head + strings.Repeat("x", 1000) + strings.Repeat("b", 600) + `"},{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"messages":[{"role":"system","content":"` + head + strings.Repeat("x", 1000) + strings.Repeat("d", 600) + `"},{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("a system tail change must change the key")
	}
}

func TestGenerateSMGRoutingKeyLongSystemStillWorks(t *testing.T) {
	t.Parallel()

	longSystem := strings.Repeat("S", 50000)
	body := []byte(`{"messages":[{"role":"system","content":"` + longSystem + `"},{"role":"user","content":"hello"}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolOpenAIChat); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

// ---------------------------------------------------------------------------
// System inclusion and assistant exclusion
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeySystemIncluded(t *testing.T) {
	t.Parallel()

	bodyWithSys := []byte(`{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`)
	bodyNoSys := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithSys, protocolOpenAIChat) == mustGenerateKey(t, "sk", bodyNoSys, protocolOpenAIChat) {
		t.Fatal("the system prompt must be part of the fingerprint")
	}
}

func TestGenerateSMGRoutingKeyAssistantNotIncluded(t *testing.T) {
	t.Parallel()

	bodyWithAssistant := []byte(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi there"}]}`)
	bodyNoAssistant := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithAssistant, protocolOpenAIChat) != mustGenerateKey(t, "sk", bodyNoAssistant, protocolOpenAIChat) {
		t.Fatal("assistant content must not affect the fingerprint")
	}
}

func TestGenerateSMGRoutingKeyDeveloperRoleAsSystem(t *testing.T) {
	t.Parallel()

	bodyDeveloper := []byte(`{"messages":[{"role":"developer","content":"sys"},{"role":"user","content":"hello"}]}`)
	bodySystem := []byte(`{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyDeveloper, protocolOpenAIChat) != mustGenerateKey(t, "sk", bodySystem, protocolOpenAIChat) {
		t.Fatal("developer messages must be treated as system prompts")
	}
}

// ---------------------------------------------------------------------------
// Cross-protocol consistency
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyCrossProtocol(t *testing.T) {
	t.Parallel()

	openaiBody := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	responsesBody := []byte(`{"input":"hello"}`)
	if mustGenerateKey(t, "sk", openaiBody, protocolOpenAIChat) != mustGenerateKey(t, "sk", responsesBody, protocolResponses) {
		t.Fatal("the same user text must produce the same key across protocols")
	}
}

// ---------------------------------------------------------------------------
// OpenAI Chat content types
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyArrayContentTextBlocks(t *testing.T) {
	t.Parallel()

	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"text","text":" world"}]}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolOpenAIChat); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyArrayContentIgnoresNonText(t *testing.T) {
	t.Parallel()

	bodyText := []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"http://x"}},{"type":"text","text":"only text"}]}]}`)
	bodyNoImage := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"only text"}]}]}`)
	if mustGenerateKey(t, "sk", bodyText, protocolOpenAIChat) != mustGenerateKey(t, "sk", bodyNoImage, protocolOpenAIChat) {
		t.Fatal("non-text blocks must not affect the fingerprint")
	}
}

// ---------------------------------------------------------------------------
// Anthropic protocol
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyAnthropicSystemString(t *testing.T) {
	t.Parallel()

	body := []byte(`{"system":"sys rules","messages":[{"role":"user","content":"hello"}]}`)
	key := mustGenerateKey(t, "sk", body, protocolAnthropic)
	bodyNoSys := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if key == mustGenerateKey(t, "sk", bodyNoSys, protocolOpenAIChat) {
		t.Fatal("the top-level anthropic system prompt must affect the key")
	}
}

func TestGenerateSMGRoutingKeyAnthropicSystemArray(t *testing.T) {
	t.Parallel()

	body := []byte(`{"system":[{"type":"text","text":"sys rules"}],"messages":[{"role":"user","content":"hello"}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolAnthropic); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyAnthropicToolResultSkipped(t *testing.T) {
	t.Parallel()

	body := []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"result"},{"type":"text","text":"real input"}]}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolOpenAIChat); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

// ---------------------------------------------------------------------------
// Responses API
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyResponsesStringInput(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"gpt-4o","input":"hello world"}`)
	if key := mustGenerateKey(t, "sk", body, protocolResponses); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyResponsesArrayInput(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hello"}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolResponses); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyResponsesInputTextBlocks(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"},{"type":"output_text","text":" world"}]}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolResponses); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyResponsesDefaultTypeMessage(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"gpt-4o","input":[{"role":"user","content":"hello"}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolResponses); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

func TestGenerateSMGRoutingKeyResponsesInstructionsAsSystem(t *testing.T) {
	t.Parallel()

	bodyWithInstructions := []byte(`{"model":"gpt-4o","instructions":"be helpful","input":[{"type":"message","role":"user","content":"hello"}]}`)
	bodyNoInstructions := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithInstructions, protocolResponses) == mustGenerateKey(t, "sk", bodyNoInstructions, protocolResponses) {
		t.Fatal("instructions must be treated as the system prompt")
	}
}

func TestGenerateSMGRoutingKeyResponsesSkipsNonMessage(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"gpt-4o","input":[{"type":"function_call","call_id":"c1","name":"foo","arguments":"{}"},{"type":"message","role":"user","content":"hello"}]}`)
	if key := mustGenerateKey(t, "sk", body, protocolResponses); len(key) != 64 {
		t.Fatalf("key length = %d", len(key))
	}
}

// ---------------------------------------------------------------------------
// User content bounding
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyUserContentBounded(t *testing.T) {
	t.Parallel()

	prefix := strings.Repeat("a", 2060) // beyond the 2048-byte budget
	body1 := []byte(`{"messages":[{"role":"user","content":"` + prefix + strings.Repeat("x", 100) + `"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"` + prefix + strings.Repeat("y", 100) + `"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) != mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("user content beyond the budget must not affect the key")
	}
}

func TestGenerateSMGRoutingKeyUserContentBelowLimitDiffers(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("a", 100) + `"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("b", 100) + `"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("different user content within the budget must change the key")
	}
}

// ---------------------------------------------------------------------------
// Later turns must not affect the routing key
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyLaterSystemDoesNotChangeKey(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"developer","content":"new rules"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) != mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("a system message after the first user turn must not change the key")
	}
}

func TestGenerateSMGRoutingKeyStopsAtFirstUser(t *testing.T) {
	t.Parallel()

	msgs := `{"role":"user","content":"hello"}`
	for i := 0; i < 199; i++ {
		msgs += `,{"role":"assistant","content":"turn ` + string(rune('A'+i%26)) + `"}`
	}
	body := []byte(`{"messages":[` + msgs + `]}`)
	key := mustGenerateKey(t, "sk", body, protocolOpenAIChat)

	bodyShort := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if key != mustGenerateKey(t, "sk", bodyShort, protocolOpenAIChat) {
		t.Fatal("messages after the first user turn must not change the key")
	}
}

func TestGenerateSMGRoutingKeyOnlyFirstUserAffectsKey(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"你好"},{"role":"assistant","content":"hi"},{"role":"user","content":"后续问题一"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"你好"},{"role":"assistant","content":"hi"},{"role":"user","content":"后续问题二"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) != mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("only the first user message may affect the key")
	}
}

// ---------------------------------------------------------------------------
// Anthropic array-form system head+tail
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyAnthropicSystemArrayHeadTail(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 1200)
	tail := strings.Repeat("b", 1200)
	body1 := []byte(`{"system":[{"type":"text","text":"` + head + strings.Repeat("x", 1000) + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"system":[{"type":"text","text":"` + head + strings.Repeat("y", 1000) + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolAnthropic) != mustGenerateKey(t, "sk", body2, protocolAnthropic) {
		t.Fatal("the system middle outside the budget must not affect the key")
	}
}

func TestGenerateSMGRoutingKeyAnthropicSystemArrayHeadChange(t *testing.T) {
	t.Parallel()

	tail := strings.Repeat("b", 600)
	body1 := []byte(`{"system":[{"type":"text","text":"` + strings.Repeat("a", 600) + strings.Repeat("x", 1000) + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"system":[{"type":"text","text":"` + strings.Repeat("c", 600) + strings.Repeat("x", 1000) + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolAnthropic) == mustGenerateKey(t, "sk", body2, protocolAnthropic) {
		t.Fatal("a system head change must change the key")
	}
}

func TestGenerateSMGRoutingKeyAnthropicSystemArrayTailChange(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 600)
	body1 := []byte(`{"system":[{"type":"text","text":"` + head + strings.Repeat("x", 1000) + strings.Repeat("b", 600) + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"system":[{"type":"text","text":"` + head + strings.Repeat("x", 1000) + strings.Repeat("d", 600) + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolAnthropic) == mustGenerateKey(t, "sk", body2, protocolAnthropic) {
		t.Fatal("a system tail change must change the key")
	}
}

func TestGenerateSMGRoutingKeyAnthropicSystemArrayMultiBlockHeadTail(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 1024)
	mid := strings.Repeat("x", 2000)
	tail := strings.Repeat("b", 1024)
	body1 := []byte(`{"system":[{"type":"text","text":"` + head + `"},{"type":"text","text":"` + mid + `"},{"type":"text","text":"` + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	body2 := []byte(`{"system":[{"type":"text","text":"` + head + `"},{"type":"text","text":"` + strings.Repeat("y", 2000) + `"},{"type":"text","text":"` + tail + `"}],"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolAnthropic) != mustGenerateKey(t, "sk", body2, protocolAnthropic) {
		t.Fatal("multi-block system head/tail must ignore the middle")
	}
}

// ---------------------------------------------------------------------------
// Raw JSON string hashing keeps escapes encoded
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyRawTextUnicodeEscape(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"café"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"caf\u00e9"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("different JSON escaping may produce different keys (raw bytes are hashed)")
	}
}

func TestGenerateSMGRoutingKeyRawTextSlashEscape(t *testing.T) {
	t.Parallel()

	body1 := []byte(`{"messages":[{"role":"user","content":"a/b"}]}`)
	body2 := []byte(`{"messages":[{"role":"user","content":"a\/b"}]}`)
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("different JSON escaping may produce different keys (raw bytes are hashed)")
	}
}

func TestGenerateSMGRoutingKeyRawTextNewlineEscape(t *testing.T) {
	t.Parallel()

	body1 := []byte("{\"messages\":[{\"role\":\"user\",\"content\":\"line1\\nline2\"}]}")
	body2 := []byte("{\"messages\":[{\"role\":\"user\",\"content\":\"line1\\u000aline2\"}]}")
	if mustGenerateKey(t, "sk", body1, protocolOpenAIChat) == mustGenerateKey(t, "sk", body2, protocolOpenAIChat) {
		t.Fatal("different JSON escaping may produce different keys (raw bytes are hashed)")
	}
}

// ---------------------------------------------------------------------------
// Field ordering
// ---------------------------------------------------------------------------

func TestGenerateSMGRoutingKeyAnthropicSystemAfterMessages(t *testing.T) {
	t.Parallel()

	bodyWithSys := []byte(`{"messages":[{"role":"user","content":"hello"}],"system":"sys rules"}`)
	bodyNoSys := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithSys, protocolAnthropic) == mustGenerateKey(t, "sk", bodyNoSys, protocolAnthropic) {
		t.Fatal("a top-level system field after messages must still be included")
	}
}

func TestGenerateSMGRoutingKeyResponsesInstructionsAfterInput(t *testing.T) {
	t.Parallel()

	bodyWithInstructions := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hello"}],"instructions":"be helpful"}`)
	bodyNoInstructions := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithInstructions, protocolResponses) == mustGenerateKey(t, "sk", bodyNoInstructions, protocolResponses) {
		t.Fatal("instructions after input must still be included")
	}
}

func TestGenerateSMGRoutingKeyAnthropicNoTopLevelSystem(t *testing.T) {
	t.Parallel()

	bodyWithSys := []byte(`{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hello"}]}`)
	bodyNoSys := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	if mustGenerateKey(t, "sk", bodyWithSys, protocolAnthropic) == mustGenerateKey(t, "sk", bodyNoSys, protocolAnthropic) {
		t.Fatal("a system message inside messages[] must be included")
	}
}

// ---------------------------------------------------------------------------
// Helper function unit tests
// ---------------------------------------------------------------------------

func TestWriteStringPrefix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		maxBytes int
		wantN    int
		want     string
	}{
		{"short string writes all", "hello", 10, 5, "hello"},
		{"long string truncated", "hello world", 5, 5, "hello"},
		{"exact limit", strings.Repeat("a", 5), 5, 5, strings.Repeat("a", 5)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &collectingHash{}
			n := writeStringPrefix(h, tt.input, tt.maxBytes)
			if n != tt.wantN || h.buf.String() != tt.want {
				t.Fatalf("writeStringPrefix = (%d,%q), want (%d,%q)", n, h.buf.String(), tt.wantN, tt.want)
			}
		})
	}
}

func TestWriteBoundedContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		max     int
		want    string
	}{
		{"string content bounded", `"hello world"`, 5, "hello"},
		{"string content retains escapes", `"line1\nline2"`, 100, `line1\nline2`},
		{"array content concatenates text blocks", `[{"type":"text","text":"abc"},{"type":"text","text":"def"}]`, 100, "abcdef"},
		{"array content respects budget", `[{"type":"text","text":"abcdef"},{"type":"text","text":"ghijkl"}]`, 5, "abcde"},
		{"skips non-text blocks", `[{"type":"image_url","image_url":{"url":"x"}},{"type":"text","text":"hello"}]`, 100, "hello"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &collectingHash{}
			writeBoundedContent(h, gjson.Parse(tt.content), tt.max)
			if got := h.buf.String(); got != tt.want {
				t.Fatalf("writeBoundedContent = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("non-existent content", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		writeBoundedContent(h, gjson.Result{}, 100)
		if h.buf.Len() != 0 {
			t.Fatalf("expected no bytes, got %q", h.buf.String())
		}
	})
}

func TestRawJSONObjectFieldRetainsEscapes(t *testing.T) {
	t.Parallel()

	result, ok := rawJSONObjectField(`{"content":"你好\n\u4f60\u597d","other":[1,{"x":"y"}]}`, "content")
	if !ok {
		t.Fatal("field not found")
	}
	if result.Raw != `"你好\n\u4f60\u597d"` {
		t.Fatalf("raw = %q", result.Raw)
	}
	if result.Str != "" {
		t.Fatal("Raw must not trigger string materialization")
	}
}

func TestWriteSystemContent(t *testing.T) {
	t.Parallel()

	t.Run("short string writes full decoded", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		writeSystemContent(h, gjson.Parse(`"short"`))
		if got := h.buf.String(); got != "short" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("long string writes head and tail", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		long := strings.Repeat("a", 3000)
		writeSystemContent(h, gjson.Parse(`"`+long+`"`))
		if got := h.buf.Len(); got != maxSystemHeadBytes+maxSystemTailBytes {
			t.Fatalf("length = %d", got)
		}
	})

	t.Run("exact boundary writes full", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		writeSystemContent(h, gjson.Parse(`"`+strings.Repeat("x", 2048)+`"`))
		if got := h.buf.Len(); got != 2048 {
			t.Fatalf("length = %d", got)
		}
	})

	t.Run("one byte over boundary splits", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		writeSystemContent(h, gjson.Parse(`"`+strings.Repeat("x", 2049)+`"`))
		if got := h.buf.Len(); got != maxSystemHeadBytes+maxSystemTailBytes {
			t.Fatalf("length = %d", got)
		}
	})

	t.Run("array content uses head+tail", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		writeSystemContent(h, gjson.Parse(`[{"type":"text","text":"sys rules"}]`))
		if got := h.buf.String(); got != "sys rules" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("array head+tail multi-block", func(t *testing.T) {
		t.Parallel()
		h := &collectingHash{}
		head := strings.Repeat("a", 1024)
		mid := strings.Repeat("x", 2000)
		tail := strings.Repeat("b", 1024)
		content := `[{"type":"text","text":"` + head + `"},{"type":"text","text":"` + mid + `"},{"type":"text","text":"` + tail + `"}]`
		writeSystemContent(h, gjson.Parse(content))
		written := h.buf.String()
		if len(written) != maxSystemHeadBytes+maxSystemTailBytes {
			t.Fatalf("length = %d", len(written))
		}
		if !strings.HasPrefix(written, head) || !strings.HasSuffix(written, tail) {
			t.Fatal("head/tail portions mismatch")
		}
	})
}

func TestStripBearerPrefix(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"Bearer sk-abc", "sk-abc"},
		{"bearer sk-abc", "sk-abc"},
		{"BEARER sk-abc", "sk-abc"},
		{"raw-token", "raw-token"},
		{"", ""},
		{"Bearer", "Bearer"},
	}
	for _, tt := range tests {
		if got := stripBearerPrefix(tt.in); got != tt.want {
			t.Fatalf("stripBearerPrefix(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Plugin integration
// ---------------------------------------------------------------------------

func hasRemovedHeader(ctx *plugintest.MockContext, name string) bool {
	for _, h := range ctx.RemovedHeaders() {
		if h == name {
			return true
		}
	}
	return false
}

func TestModelRouterRoutingKeyInjection(t *testing.T) {
	t.Parallel()

	chatBody := []byte(`{"model":"x","messages":[{"role":"user","content":"hello"}]}`)
	tests := []struct {
		name     string
		path     string
		body     []byte
		protocol string
	}{
		{"openai chat", "/v1/chat/completions", chatBody, protocolOpenAIChat},
		{"anthropic", "/v1/messages", chatBody, protocolAnthropic},
		{"responses", "/v1/responses", []byte(`{"model":"x","input":"hello"}`), protocolResponses},
		{"anthropic with query", "/v1/messages?beta=1", chatBody, protocolAnthropic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
			ctx := runRequest(t, p, http.MethodPost, tt.path, "application/json", tt.body,
				map[string]string{"authorization": "Bearer sk-abc"})

			want := mustGenerateKey(t, "sk-abc", tt.body, tt.protocol)
			if got, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); !ok || got != want {
				t.Fatalf("routing key = (%q,%v), want %q", got, ok, want)
			}
			if !hasRemovedHeader(ctx, smgRoutingKeyHeader) {
				t.Fatal("the client-supplied routing key must be removed first")
			}
		})
	}
}

func TestModelRouterRoutingKeyAuthSources(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hello"}]}`)
	tests := []struct {
		name    string
		headers map[string]string
		wantKey string
	}{
		{"authorization", map[string]string{"authorization": "Bearer sk-a"}, "sk-a"},
		{"x-api-key", map[string]string{"x-api-key": "sk-b"}, "sk-b"},
		{"x-authorization", map[string]string{"x-authorization": "sk-c"}, "sk-c"},
		{"anthropic-api-key", map[string]string{"anthropic-api-key": "sk-d"}, "sk-d"},
		{
			"authorization wins",
			map[string]string{"authorization": "Bearer sk-a", "x-api-key": "sk-b"},
			"sk-a",
		},
		{"bearer prefix is case-insensitive", map[string]string{"authorization": "bearer sk-e"}, "sk-e"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
			ctx := runRequest(t, p, http.MethodPost, "/v1/chat/completions", "application/json", body, tt.headers)

			want := mustGenerateKey(t, tt.wantKey, body, protocolOpenAIChat)
			if got, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); !ok || got != want {
				t.Fatalf("routing key = (%q,%v), want %q", got, ok, want)
			}
		})
	}
}

func TestModelRouterRoutingKeyEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("no credentials sets no key but still strips the forged header", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
		ctx := runThrough(t, p, "/v1/chat/completions", "application/json",
			[]byte(`{"model":"x","messages":[{"role":"user","content":"hello"}]}`))
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("no credentials must not produce a routing key")
		}
		if !hasRemovedHeader(ctx, smgRoutingKeyHeader) {
			t.Fatal("the forged header must still be removed")
		}
	})

	t.Run("disabled leaves the header untouched", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, nil)
		ctx := runRequest(t, p, http.MethodPost, "/v1/chat/completions", "application/json",
			[]byte(`{"model":"x","messages":[{"role":"user","content":"hello"}]}`),
			map[string]string{"authorization": "Bearer sk"})
		if hasRemovedHeader(ctx, smgRoutingKeyHeader) {
			t.Fatal("enableRoutingKey=false must not remove the request header")
		}
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("enableRoutingKey=false must not set the request header")
		}
	})

	t.Run("invalid JSON on a non-generation API sets no key", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
		ctx := runRequest(t, p, http.MethodPost, "/v1/embeddings", "application/json",
			[]byte(`{bad`), map[string]string{"authorization": "Bearer sk"})
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("invalid JSON must not produce a routing key")
		}
	})

	t.Run("no user message sets no key", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
		ctx := runRequest(t, p, http.MethodPost, "/v1/embeddings", "application/json",
			[]byte(`{"model":"x"}`), map[string]string{"authorization": "Bearer sk"})
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("a body without a user message must not produce a routing key")
		}
	})

	t.Run("multipart bodies set no key", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
		ctx := runRequest(t, p, http.MethodPost, "/v1/audio/speech", "multipart/form-data; boundary=x",
			[]byte("--x--\r\n"), map[string]string{"authorization": "Bearer sk"})
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("multipart bodies are not fingerprinted")
		}
	})

	t.Run("generation validation runs before key generation", func(t *testing.T) {
		t.Parallel()
		p := newTestPlugin(t, map[string]any{"enableRoutingKey": true})
		ctx := runRequest(t, p, http.MethodPost, "/v1/chat/completions", "application/json",
			[]byte(`{bad`), map[string]string{"authorization": "Bearer sk"})
		status, aborted := ctx.CancelStatus()
		if !aborted || status != http.StatusBadRequest {
			t.Fatalf("status = (%d,%v), want 400", status, aborted)
		}
		if _, ok := ctx.LastHeaderValue(smgRoutingKeyHeader); ok {
			t.Fatal("a rejected request must not get a routing key")
		}
	})
}
