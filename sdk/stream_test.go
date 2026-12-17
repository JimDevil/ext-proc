package extproc

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	epb "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
)

// cancelProcessor rejects in the request-headers phase so the access log
// capture and the route-identity propagation can be asserted end to end.
type cancelProcessor struct {
	opts    *ProcessingOptions
	route   *string
	gotAttr *map[string]string
}

func (p *cancelProcessor) GetName() string                { return "cancel-test" }
func (p *cancelProcessor) GetOptions() *ProcessingOptions { return p.opts }
func (p *cancelProcessor) ProcessRequestHeaders(rc *RequestContext, _ AllHeaders) error {
	*p.route = rc.RouteName
	*p.gotAttr = rc.Attributes
	return rc.CancelRequest(403, nil, "denied")
}
func (p *cancelProcessor) ProcessRequestBody(*RequestContext, []byte) error          { return nil }
func (p *cancelProcessor) ProcessRequestTrailers(*RequestContext, AllHeaders) error  { return nil }
func (p *cancelProcessor) ProcessResponseHeaders(*RequestContext, AllHeaders) error  { return nil }
func (p *cancelProcessor) ProcessResponseBody(*RequestContext, []byte) error         { return nil }
func (p *cancelProcessor) ProcessResponseTrailers(*RequestContext, AllHeaders) error { return nil }
func (p *cancelProcessor) ErrorHandler(*RequestContext, int, error)                  {}
func (p *cancelProcessor) Close(int32) error                                         { return nil }

// syncBuffer is a mutex-guarded bytes.Buffer: the access log is written by
// the server's stream goroutine while the test polls for it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestAccessLogAndRouteIdentity drives one full stream against an in-process
// server: the processor sees the xds.route_name attribute and the access log
// line records the short-circuit with its status.
func TestAccessLogAndRouteIdentity(t *testing.T) {
	t.Parallel()

	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, nil))
	var route string
	attrs := map[string]string{}

	lis := bufconn.Listen(1024 * 1024)
	s := grpc.NewServer()
	srv := &GenericExtProcServer{
		processor: &cancelProcessor{
			opts:    NewDefaultProcessingOptions(),
			route:   &route,
			gotAttr: &attrs,
		},
		options:   NewDefaultProcessingOptions(),
		metrics:   NewEmptyMetrics(),
		logger:    logger,
		accessLog: true,
	}
	epb.RegisterExternalProcessorServer(s, srv)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("failed to create the client connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	routeValue, err := structpb.NewStruct(map[string]any{"value": "default/llm-ingress"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := epb.NewExternalProcessorClient(conn).Process(ctx)
	if err != nil {
		t.Fatalf("failed to open the stream: %v", err)
	}
	if err := stream.Send(&epb.ProcessingRequest{
		Attributes: map[string]*structpb.Struct{routeNameAttribute: routeValue},
		Request: &epb.ProcessingRequest_RequestHeaders{
			RequestHeaders: &epb.HttpHeaders{
				Headers: &corev3.HeaderMap{
					Headers: []*corev3.HeaderValue{{Key: ":path", Value: "/v1/chat/completions"}},
				},
				EndOfStream: true,
			},
		},
	}); err != nil {
		t.Fatalf("failed to send the request: %v", err)
	}

	resp, err := stream.Recv()
	if err != nil {
		t.Fatalf("expected an immediate response, got: %v", err)
	}
	ir := resp.GetImmediateResponse()
	if ir == nil || int(ir.GetStatus().GetCode()) != 403 {
		t.Fatalf("expected a 403 immediate response, got: %v", resp)
	}
	_ = stream.CloseSend()

	// The processor must have seen the flattened route identity.
	if route != "default/llm-ingress" || attrs[routeNameAttribute] != "default/llm-ingress" {
		t.Fatalf("route identity propagation mismatch: route=%q attrs=%v", route, attrs)
	}

	// The access log line is written when the stream goroutine returns; poll
	// briefly for it.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("access log line never appeared, log so far:\n%s", logBuf.String())
		}
		if strings.Contains(logBuf.String(), "request stream finished") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	out := logBuf.String()
	for _, want := range []string{"shortCircuited=true", "shortCircuitStatus=403", "errored=false", "requestId="} {
		if !strings.Contains(out, want) {
			t.Fatalf("access log missing %q, got:\n%s", want, out)
		}
	}
}
