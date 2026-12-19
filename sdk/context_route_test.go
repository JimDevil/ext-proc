package extproc

import (
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

// TestSetAttributesExtractsRouteName verifies the attribute flattening
// (Envoy wraps scalar attributes as {"value": ...}) and the derived route
// identity used for route-level plugin binding.
func TestSetAttributesExtractsRouteName(t *testing.T) {
	t.Parallel()

	rc := NewRequestContext()
	value := func(s string) *structpb.Struct {
		st, err := structpb.NewStruct(map[string]any{"value": s})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	rc.setAttributes(map[string]*structpb.Struct{
		"xds.route_name": value("default/llm-ingress"),
		"request.path":   value("/v1/chat"),
		"nonstring":      nil, // nil structs are skipped
	})
	if rc.RouteName != "default/llm-ingress" {
		t.Fatalf("route name mismatch: %q", rc.RouteName)
	}
	if rc.Attributes["request.path"] != "/v1/chat" {
		t.Fatalf("attribute flatten mismatch: %v", rc.Attributes)
	}
	if _, ok := rc.Attributes["nonstring"]; ok {
		t.Fatal("nil attribute must be skipped")
	}

	// Envoy's actual wire shape groups request attributes under the filter
	// namespace, with attribute names as fields of the nested Struct.
	nested, err := structpb.NewStruct(map[string]any{
		"xds.route_name": "llm-d-demo/llm-d-sim",
		"request.path":   "/v1/models",
		"nonstring":      42,
	})
	if err != nil {
		t.Fatal(err)
	}
	grouped := NewRequestContext()
	grouped.setAttributes(map[string]*structpb.Struct{
		"envoy.filters.http.ext_proc": nested,
	})
	if grouped.RouteName != "llm-d-demo/llm-d-sim" {
		t.Fatalf("grouped route name mismatch: %q", grouped.RouteName)
	}
	if grouped.Attributes["request.path"] != "/v1/models" {
		t.Fatalf("grouped attribute flatten mismatch: %v", grouped.Attributes)
	}
	if _, ok := grouped.Attributes["nonstring"]; ok {
		t.Fatal("non-string grouped attribute must be skipped")
	}

	// No attributes at all: the identity stays empty (rules on the ingress
	// dimension then never match).
	empty := NewRequestContext()
	empty.setAttributes(nil)
	if empty.RouteName != "" || empty.Attributes != nil {
		t.Fatalf("empty attributes must not populate the context: %v %q", empty.Attributes, empty.RouteName)
	}
}

// TestCancelRequestRejectedInTrailersPhases locks the fail-loud contract:
// the protocol has no immediate response in the trailers phases, so
// CancelRequest must return an error instead of silently continuing.
func TestCancelRequestRejectedInTrailersPhases(t *testing.T) {
	t.Parallel()

	for _, phase := range []int{REQUEST_PHASE_REQUEST_TRAILERS, REQUEST_PHASE_RESPONSE_TRAILERS} {
		rc := NewRequestContext()
		rc.setPhase(phase)
		if err := rc.CancelRequest(403, nil, "denied"); err == nil {
			t.Fatalf("CancelRequest in %s must return an error", RequestPhaseToString(phase))
		}
	}

	// Headers and body phases keep working.
	for _, phase := range []int{REQUEST_PHASE_REQUEST_HEADERS, REQUEST_PHASE_RESPONSE_BODY} {
		rc := NewRequestContext()
		rc.setPhase(phase)
		if err := rc.CancelRequest(403, nil, "denied"); err != nil {
			t.Fatalf("CancelRequest in %s must succeed: %v", RequestPhaseToString(phase), err)
		}
	}
}

// TestBufferResponseBodyRequestedFlag verifies the observability flag behind
// extproc_buffer_response_body_requests_total.
func TestBufferResponseBodyRequestedFlag(t *testing.T) {
	t.Parallel()

	rc := NewRequestContext()
	if rc.ModeOverrideRequested() {
		t.Fatal("fresh context must not be flagged")
	}
	rc.BufferResponseBody()
	if !rc.ModeOverrideRequested() {
		t.Fatal("BufferResponseBody must set the flag")
	}
}
