package modelrouter

import (
	"crypto/sha256"
	"testing"

	"github.com/tidwall/gjson"
)

// FuzzRawJSONObjectField checks the hand-written JSON scanner against the
// canonical parser on VALID JSON: whenever the scanner reports a field, gjson
// must be able to find it too. On invalid JSON the scanner's result is
// intentionally undefined — the routing-key path only consumes its output as
// hash input, so garbage in, garbage hash out is harmless. The reverse
// direction (gjson finds, scanner misses) is not required either: the scanner
// is lenient about shapes gjson accepts for other reasons.
func FuzzRawJSONObjectField(f *testing.F) {
	f.Add(`{"system":"s","messages":[{"role":"user","content":"hi"}]}`)
	f.Add(`{"a":{"b":"c"},"x":[1,2,{"y":"z"}]}`)
	f.Add(`{"a":"\"quoted\"","b":"unterminated`)
	f.Add(`{"a":1e309,"b":"x"}`)
	f.Add(`{"dup":1,"dup":2}`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, body string) {
		if !gjson.Valid(body) {
			return
		}
		for _, name := range []string{"system", "messages", "input", "instructions", "model", "x"} {
			_, ok := rawJSONObjectField(body, name)
			if !ok {
				continue
			}
			if !gjson.Get(body, name).Exists() {
				t.Fatalf("scanner found field %q but gjson does not; body: %q", name, body)
			}
		}
	})
}

// FuzzWriteSessionFingerprint exercises the routing-key hasher with arbitrary
// bodies: no input may panic or hang, for any protocol path.
func FuzzWriteSessionFingerprint(f *testing.F) {
	f.Add(`{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`)
	f.Add(`{"system":"top","messages":[{"role":"user","content":[{"type":"text","text":"rich"}]}]}`)
	f.Add(`{"instructions":"i","input":"plain"}`)
	f.Add(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"t"}]}]}`)
	f.Add(`{"messages":[]}`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, body string) {
		for _, protocol := range []string{protocolOpenAIChat, protocolAnthropic, protocolResponses, "unknown"} {
			h := sha256.New()
			// Must terminate for every input; the bounded writes are the guard
			// against pathological sizes.
			writeSessionFingerprint(h, body, protocol)
		}
	})
}

// FuzzIsModelNotFoundResponse keeps the 404 classifier panic-free: it gates a
// response rewrite on client-influenced bytes.
func FuzzIsModelNotFoundResponse(f *testing.F) {
	f.Add(`{"error":{"code":"model_not_found","message":"The model x does not exist."}}`)
	f.Add(`{"error":{"type":"NotFoundError","message":"The model x does not exist."}}`)
	f.Add(`{"error":{"param":"model"}}`)
	f.Add(`{`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, body string) {
		if isModelNotFoundResponse([]byte(body)) {
			if !gjson.Get(body, "error").IsObject() {
				t.Fatalf("classifier accepted a body without an error object: %q", body)
			}
		}
	})
}
