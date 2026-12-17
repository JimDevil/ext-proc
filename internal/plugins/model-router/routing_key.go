package modelrouter

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

// Protocol identifiers select the fingerprint extraction path; they mirror the
// path-suffix to API-name mapping of the gateway's AI proxy.
const (
	protocolOpenAIChat = "openai-chat"
	protocolAnthropic  = "anthropic"
	protocolResponses  = "responses"
)

const (
	smgRoutingKeyHeader = "x-smg-routing-key"

	// Segmented fingerprint budget (total content <= 4 KB).
	maxSystemHeadBytes = 1024
	maxSystemTailBytes = 1024
	maxFirstUserBytes  = 2048
)

// detectProtocol determines the request protocol from the path suffix.
func detectProtocol(path string) string {
	switch {
	case strings.HasSuffix(path, "/v1/responses"):
		return protocolResponses
	case strings.HasSuffix(path, "/v1/messages"):
		return protocolAnthropic
	default:
		return protocolOpenAIChat
	}
}

// generateSMGRoutingKey produces a SHA-256 hex digest from the API key
// concatenated with a bounded session fingerprint. Returns false when no user
// message is present, indicating the header should not be set.
func generateSMGRoutingKey(apiKey string, body []byte, protocol string) (string, bool) {
	h := sha256.New()
	h.Write([]byte(apiKey))
	// Zero-copy string view of body to avoid allocating the full request.
	if !writeSessionFingerprint(h, bytesToString(body), protocol) {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// bytesToString creates a read-only string view of b without copying.
// The caller must ensure b is not modified while the returned string is in use.
func bytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// writeSessionFingerprint writes bounded content from the first system and
// first user messages to the hash. Returns true if a user message was found.
func writeSessionFingerprint(h hash.Hash, body string, protocol string) bool {
	switch protocol {
	case protocolResponses:
		return writeFromResponsesInput(h, body)
	case protocolAnthropic:
		// Anthropic may have a top-level "system" field.
		return writeFromMessages(h, body, true)
	default:
		// OpenAI Chat keeps the system prompt inside messages[], so skip the
		// O(body) top-level scan for a field that does not exist there.
		return writeFromMessages(h, body, false)
	}
}

// writeFromMessages handles the messages[] array shared by OpenAI Chat and
// Anthropic Messages protocols.
func writeFromMessages(h hash.Hash, body string, checkTopLevelSystem bool) bool {
	messages := gjson.Get(body, "messages")
	if !messages.IsArray() {
		return false
	}

	systemWritten := false
	hasUser := false

	if checkTopLevelSystem {
		if sys, ok := rawJSONObjectField(body, "system"); ok {
			writeRoleMarker(h, "system")
			writeSystemContent(h, sys)
			systemWritten = true
		}
	}

	messages.ForEach(func(_, msg gjson.Result) bool {
		if !msg.IsObject() {
			return true
		}
		switch msg.Get("role").Raw {
		case `"system"`, `"developer"`:
			if !systemWritten {
				writeRoleMarker(h, "system")
				if content, ok := rawJSONObjectField(msg.Raw, "content"); ok {
					writeSystemContent(h, content)
				}
				systemWritten = true
			}
		case `"user"`:
			if !hasUser {
				writeRoleMarker(h, "user")
				if content, ok := rawJSONObjectField(msg.Raw, "content"); ok {
					writeBoundedContent(h, content, maxFirstUserBytes)
				}
				hasUser = true
			}
		}
		// Stop once the first user message is found: later turns must not
		// change the routing key.
		return !hasUser
	})

	return hasUser
}

// writeFromResponsesInput handles the Responses API input field, which may be
// a plain string (implicitly a user message) or an array of input items. The
// top-level "instructions" field acts as the system prompt.
func writeFromResponsesInput(h hash.Hash, body string) bool {
	input, inputFound := rawJSONObjectField(body, "input")
	if !inputFound {
		return false
	}

	systemWritten := false

	if instr, ok := rawJSONObjectField(body, "instructions"); ok {
		writeRoleMarker(h, "system")
		writeSystemContent(h, instr)
		systemWritten = true
	}

	if input.Type == gjson.String {
		writeRoleMarker(h, "user")
		writeBoundedContent(h, input, maxFirstUserBytes)
		return true
	}

	if !input.IsArray() {
		return false
	}

	hasUser := false

	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		typ := item.Get("type")
		if typ.Exists() && typ.Raw != `"message"` {
			return true
		}
		switch item.Get("role").Raw {
		case `"system"`, `"developer"`:
			if !systemWritten {
				writeRoleMarker(h, "system")
				if content, ok := rawJSONObjectField(item.Raw, "content"); ok {
					writeSystemContent(h, content)
				}
				systemWritten = true
			}
		case `"user"`:
			if !hasUser {
				writeRoleMarker(h, "user")
				if content, ok := rawJSONObjectField(item.Raw, "content"); ok {
					writeBoundedContent(h, content, maxFirstUserBytes)
				}
				hasUser = true
			}
		}
		return !hasUser
	})

	return hasUser
}

// writeRoleMarker writes a role label followed by a NUL separator so that
// role/content concatenations cannot collide.
func writeRoleMarker(h hash.Hash, role string) {
	h.Write([]byte(role))
	h.Write([]byte{0})
}

// writeBoundedContent writes at most maxBytes of raw JSON string content to
// the hash. JSON escapes are intentionally left encoded so no body-sized
// decoded string needs to be allocated.
func writeBoundedContent(h hash.Hash, content gjson.Result, maxBytes int) {
	if maxBytes <= 0 {
		return
	}
	remaining := maxBytes
	forEachRawContentText(content, func(text string) bool {
		if remaining <= 0 {
			return false
		}
		remaining -= writeStringPrefix(h, text, remaining)
		return remaining > 0
	})
}

// writeSystemContent writes the first and last portions of raw JSON string
// content. Array content is scanned twice so multiple text blocks can be
// treated as one logical sequence without concatenating them.
func writeSystemContent(h hash.Hash, content gjson.Result) {
	total := maxSystemHeadBytes + maxSystemTailBytes
	contentBytes := 0
	forEachRawContentText(content, func(text string) bool {
		contentBytes += len(text)
		return true
	})
	if contentBytes <= total {
		forEachRawContentText(content, func(text string) bool {
			writeRawString(h, text)
			return true
		})
		return
	}

	headRemaining := maxSystemHeadBytes
	tailStart := contentBytes - maxSystemTailBytes
	offset := 0
	forEachRawContentText(content, func(text string) bool {
		if headRemaining > 0 {
			n := min(headRemaining, len(text))
			writeRawString(h, text[:n])
			headRemaining -= n
		}
		end := offset + len(text)
		if end > tailStart {
			start := max(0, tailStart-offset)
			writeRawString(h, text[start:])
		}
		offset = end
		return true
	})
}

// forEachRawContentText visits the original bytes inside JSON string quotes.
// The returned strings are views into the request body and retain JSON escapes.
func forEachRawContentText(content gjson.Result, fn func(string) bool) {
	if text, ok := rawJSONStringContent(content); ok {
		fn(text)
		return
	}
	if !content.IsArray() {
		return
	}
	content.ForEach(func(_, block gjson.Result) bool {
		switch block.Get("type").Raw {
		case `"text"`, `"input_text"`, `"output_text"`:
			textResult, found := rawJSONObjectField(block.Raw, "text")
			if text, ok := rawJSONStringContent(textResult); found && ok {
				return fn(text)
			}
		}
		return true
	})
}

func rawJSONStringContent(result gjson.Result) (string, bool) {
	raw := result.Raw
	if result.Type != gjson.String || len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	return raw[1 : len(raw)-1], true
}

// rawJSONObjectField locates a direct child without asking GJSON to
// materialize Result.Str. GJSON unescapes matched string values eagerly, even
// when callers only read Result.Raw, which would otherwise allocate for the
// full prompt.
func rawJSONObjectField(object, name string) (gjson.Result, bool) {
	pos := skipRawJSONSpace(object, 0)
	if pos >= len(object) || object[pos] != '{' {
		return gjson.Result{}, false
	}
	pos++
	for {
		pos = skipRawJSONSpace(object, pos)
		if pos >= len(object) || object[pos] == '}' {
			return gjson.Result{}, false
		}
		keyStart := pos
		keyEnd, ok := rawJSONStringEnd(object, keyStart)
		if !ok {
			return gjson.Result{}, false
		}
		pos = skipRawJSONSpace(object, keyEnd)
		if pos >= len(object) || object[pos] != ':' {
			return gjson.Result{}, false
		}
		valueStart := skipRawJSONSpace(object, pos+1)
		valueEnd, ok := rawJSONValueEnd(object, valueStart)
		if !ok {
			return gjson.Result{}, false
		}
		if keyEnd-keyStart == len(name)+2 && object[keyStart+1:keyEnd-1] == name {
			return rawJSONResult(object[valueStart:valueEnd]), true
		}
		pos = skipRawJSONSpace(object, valueEnd)
		if pos >= len(object) || object[pos] != ',' {
			return gjson.Result{}, false
		}
		pos++
	}
}

func rawJSONResult(raw string) gjson.Result {
	result := gjson.Result{Raw: raw}
	if len(raw) == 0 {
		return result
	}
	switch raw[0] {
	case '"':
		result.Type = gjson.String
	case '{', '[':
		result.Type = gjson.JSON
	case 't':
		result.Type = gjson.True
	case 'f':
		result.Type = gjson.False
	case 'n':
		result.Type = gjson.Null
	default:
		result.Type = gjson.Number
	}
	return result
}

func skipRawJSONSpace(json string, pos int) int {
	for pos < len(json) {
		switch json[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func rawJSONStringEnd(json string, pos int) (int, bool) {
	if pos >= len(json) || json[pos] != '"' {
		return pos, false
	}
	for pos++; pos < len(json); pos++ {
		switch json[pos] {
		case '"':
			return pos + 1, true
		case '\\':
			pos++
			if pos >= len(json) {
				return pos, false
			}
		}
	}
	return pos, false
}

func rawJSONValueEnd(json string, pos int) (int, bool) {
	if pos >= len(json) {
		return pos, false
	}
	if json[pos] == '"' {
		return rawJSONStringEnd(json, pos)
	}
	if json[pos] != '{' && json[pos] != '[' {
		for pos < len(json) {
			switch json[pos] {
			case ',', '}', ' ', '\t', '\r', '\n':
				return pos, true
			default:
				pos++
			}
		}
		return pos, true
	}

	braces, brackets := 0, 0
	for pos < len(json) {
		switch json[pos] {
		case '"':
			end, ok := rawJSONStringEnd(json, pos)
			if !ok {
				return pos, false
			}
			pos = end
			continue
		case '{':
			braces++
		case '}':
			braces--
		case '[':
			brackets++
		case ']':
			brackets--
		}
		pos++
		if braces == 0 && brackets == 0 {
			return pos, true
		}
		if braces < 0 || brackets < 0 {
			return pos, false
		}
	}
	return pos, false
}

// writeStringPrefix writes at most maxBytes of s to the hash and returns the
// number of bytes written.
func writeStringPrefix(h hash.Hash, s string, maxBytes int) int {
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	writeRawString(h, s)
	return len(s)
}

// writeRawString exposes a read-only byte view to hash.Hash.Write. The hash
// consumes the bytes before returning, so the request-backed string stays valid.
func writeRawString(h hash.Hash, s string) {
	if len(s) == 0 {
		return
	}
	h.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
}

// stripBearerPrefix removes a leading "Bearer " (case-insensitive) so that the
// raw API key is used as the routing key input.
func stripBearerPrefix(auth string) string {
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return auth[7:]
	}
	return auth
}
