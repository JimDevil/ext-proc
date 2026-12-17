package extproc

import (
	"strings"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
)

// FuzzValidateHeaderValue checks the acceptance invariant: a value that
// passes validation never contains a control character outside HTAB.
func FuzzValidateHeaderValue(f *testing.F) {
	f.Add([]byte("Bearer abc123"))
	f.Add([]byte("value\r\nInjected: 1"))
	f.Add([]byte("tab\tallowed"))
	f.Add([]byte("\x7f"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, value []byte) {
		if err := ValidateHeaderValue(value); err == nil {
			for i, b := range value {
				if b != '\t' && (b < 0x20 || b == 0x7f) {
					t.Fatalf("accepted value with control byte %#x at %d", b, i)
				}
			}
		}
	})
}

// FuzzValidateHeaderName checks the token-grammar invariant for accepted
// names, plus the protected namespaces.
func FuzzValidateHeaderName(f *testing.F) {
	f.Add(":status")
	f.Add("host")
	f.Add("x-envoy-internal")
	f.Add("X-Api-Key")
	f.Add("")
	f.Add("bad name")
	f.Fuzz(func(t *testing.T, name string) {
		err := ValidateHeaderName(name)
		if err == nil {
			for i := 0; i < len(name); i++ {
				if !isTokenChar(name[i]) {
					t.Fatalf("accepted invalid token char %#x in %q", name[i], name)
				}
			}
			if strings.HasPrefix(name, ":") {
				t.Fatalf("accepted a pseudo header %q", name)
			}
		}
		if err == nil {
			if strings.EqualFold(name, "host") || strings.HasPrefix(strings.ToLower(name), "x-envoy-") {
				// The grammar-level validator allows Envoy-protected names; the
				// mutable validator layered on top must reject them.
				if err := ValidateMutableHeaderName(name); err == nil {
					t.Fatalf("ValidateMutableHeaderName accepted a protected header %q", name)
				}
			}
		}
	})
}

// FuzzParseTraceparent checks the accepted-format invariants of the W3C
// traceparent parser.
func FuzzParseTraceparent(f *testing.F) {
	f.Add("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	f.Add("00-00000000000000000000000000000000-00f067aa0ba902b7-01")
	f.Add("ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	f.Add("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra")
	f.Add("")
	f.Add("garbage")
	f.Fuzz(func(t *testing.T, value string) {
		traceID, spanID, ok := parseTraceparent(value)
		if !ok {
			return
		}
		if len(traceID) != 32 || len(spanID) != 16 {
			t.Fatalf("accepted malformed ids: %q %q", traceID, spanID)
		}
		if !isLowerHex(traceID) || !isLowerHex(spanID) {
			t.Fatalf("accepted non-hex ids: %q %q", traceID, spanID)
		}
		if allZero(traceID) || allZero(spanID) {
			t.Fatalf("accepted all-zero ids: %q %q", traceID, spanID)
		}
	})
}

// FuzzGenHeaders drives the header-map conversion with arbitrary name/value
// pairs: no input may panic, and accepted pairs must round-trip.
func FuzzGenHeaders(f *testing.F) {
	f.Add("name\x00value")
	f.Add("Set-Cookie\x00a=1")
	f.Add("x\x00")
	f.Add("\x00value")
	f.Add("UPPER\x00Case")
	f.Fuzz(func(t *testing.T, pair string) {
		name, value, _ := strings.Cut(pair, "\x00")
		hm := &corev3.HeaderMap{Headers: []*corev3.HeaderValue{{Key: name, RawValue: []byte(value)}}}
		h, err := genHeaders(hm)
		if err != nil {
			return
		}
		if got, ok := h.Get(name); ok && got != value {
			t.Fatalf("round-trip mismatch for %q: got %q", name, got)
		}
	})
}
