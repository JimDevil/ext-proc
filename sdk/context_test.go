package extproc

import (
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocconfigv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
)

func TestOverwriteResponseStatus(t *testing.T) {
	t.Parallel()

	rc := NewRequestContext()
	if err := rc.ResetPhase(); err != nil {
		t.Fatal(err)
	}
	if err := rc.OverwriteResponseStatus(42); err == nil {
		t.Fatal("status outside 100..599 must be rejected")
	}

	if err := rc.OverwriteResponseStatus(400); err != nil {
		t.Fatalf("OverwriteResponseStatus(400) = %v", err)
	}
	resp, err := rc.GetResponse(REQUEST_PHASE_RESPONSE_HEADERS)
	if err != nil {
		t.Fatal(err)
	}
	setHeaders := resp.GetResponseHeaders().GetResponse().GetHeaderMutation().GetSetHeaders()
	if len(setHeaders) != 1 {
		t.Fatalf("got %d header mutations, want 1", len(setHeaders))
	}
	option := setHeaders[0]
	if option.GetHeader().GetKey() != ":status" {
		t.Fatalf("key = %q, want :status", option.GetHeader().GetKey())
	}
	if got := string(option.GetHeader().GetRawValue()); got != "400" {
		t.Fatalf("value = %q, want 400", got)
	}
	if option.GetAppendAction() != corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD {
		t.Fatalf("action = %v, want OVERWRITE_IF_EXISTS_OR_ADD", option.GetAppendAction())
	}
}

func TestBufferResponseBody(t *testing.T) {
	t.Parallel()

	rc := NewRequestContext()
	if err := rc.ResetPhase(); err != nil {
		t.Fatal(err)
	}
	rc.BufferResponseBody()

	resp, err := rc.GetResponse(REQUEST_PHASE_RESPONSE_HEADERS)
	if err != nil {
		t.Fatal(err)
	}
	mode := resp.GetModeOverride()
	if mode == nil {
		t.Fatal("response must carry mode_override")
	}
	if mode.GetResponseBodyMode() != extprocconfigv3.ProcessingMode_BUFFERED {
		t.Fatalf("response body mode = %v, want BUFFERED", mode.GetResponseBodyMode())
	}

	if err := rc.ResetPhase(); err != nil {
		t.Fatal(err)
	}
	resp, err = rc.GetResponse(REQUEST_PHASE_RESPONSE_HEADERS)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetModeOverride() != nil {
		t.Fatal("mode_override must not leak into the next phase")
	}
}

func TestPhaseSnapshotRestoresModeOverride(t *testing.T) {
	t.Parallel()

	rc := NewRequestContext()
	if err := rc.ResetPhase(); err != nil {
		t.Fatal(err)
	}
	snapshot := rc.SnapshotPhase()
	rc.BufferResponseBody()
	rc.RestorePhase(snapshot)

	resp, err := rc.GetResponse(REQUEST_PHASE_RESPONSE_HEADERS)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetModeOverride() != nil {
		t.Fatal("mode_override must be rolled back with the phase mutations")
	}
}
