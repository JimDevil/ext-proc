package extproc

import (
	"context"
	"sync"
	"sync/atomic"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hpb "google.golang.org/grpc/health/grpc_health_v1"
)

// ReadinessServiceName is the gRPC health service name that follows the
// runtime serving state (SERVING normally, NOT_SERVING during graceful
// shutdown). Kubernetes readiness probes must set
// `readinessProbe.grpc.service` to this name.
const ReadinessServiceName = "ext-proc"

// HealthServer implements the standard gRPC health-check protocol with two
// deliberately different views:
//
//   - The empty service name (the overall server per the protocol, which is
//     also what a Kubernetes `grpc` probe without a `service` field asks
//     for) always reports SERVING while the process is alive. This is the
//     liveness view: a pod draining its last streams is still alive and must
//     not be restarted by the kubelet mid-drain.
//   - ReadinessServiceName follows the runtime state: SERVING normally,
//     NOT_SERVING from the moment graceful shutdown marks the server
//     unready. This is the readiness view (mirrored on the HTTP metrics
//     port as /readyz).
//
// Unknown service names return codes.NotFound, as the protocol recommends.
type HealthServer struct {
	hpb.UnimplementedHealthServer
	status atomic.Int32
	// readinessService is the service name that follows the runtime state;
	// empty disables the named view (every non-empty name then 404s).
	readinessService string

	mu       sync.Mutex
	watchers map[healthWatcher]struct{}
}

// healthWatcher is one Watch stream registered for a service name.
type healthWatcher struct {
	ch      chan hpb.HealthCheckResponse_ServingStatus
	service string
}

func NewHealthServer() *HealthServer {
	return newHealthServer(hpb.HealthCheckResponse_NOT_SERVING, ReadinessServiceName)
}

// NewReadyHealthServer starts as SERVING (the normal case). readinessService
// selects the named readiness view; ReadinessServiceName is the right value
// for production deployments.
func NewReadyHealthServer(readinessService string) *HealthServer {
	return newHealthServer(hpb.HealthCheckResponse_SERVING, readinessService)
}

func newHealthServer(s hpb.HealthCheckResponse_ServingStatus, readinessService string) *HealthServer {
	hs := &HealthServer{
		readinessService: readinessService,
		watchers:         make(map[healthWatcher]struct{}),
	}
	hs.status.Store(int32(s))
	return hs
}

func (s *HealthServer) set(v hpb.HealthCheckResponse_ServingStatus) {
	s.status.Store(int32(v))
	s.mu.Lock()
	for w := range s.watchers {
		// Only the named readiness view transitions; the empty (liveness)
		// service is fixed and its watchers must not observe drain events.
		if w.service == "" || w.service != s.readinessService {
			continue
		}
		select {
		case w.ch <- v:
		default:
			// The watcher is slow; it will observe the latest value on its
			// next receive. Never block the health state transition.
		}
	}
	s.mu.Unlock()
}

// GetStatus returns the runtime (readiness) state; the HTTP /readyz handler
// mirrors it.
func (s *HealthServer) GetStatus() hpb.HealthCheckResponse_ServingStatus {
	return hpb.HealthCheckResponse_ServingStatus(s.status.Load())
}

// MarkReady flags ready (accept new streams again).
func (s *HealthServer) MarkReady() {
	s.set(hpb.HealthCheckResponse_SERVING)
}

// MarkUnready flags unready (no new streams; existing streams continue).
func (s *HealthServer) MarkUnready() {
	s.set(hpb.HealthCheckResponse_NOT_SERVING)
}

// Check implements grpc_health_v1.HealthServer.
func (s *HealthServer) Check(_ context.Context, req *hpb.HealthCheckRequest) (*hpb.HealthCheckResponse, error) {
	switch service := req.GetService(); {
	case service == "":
		// Liveness view: fixed SERVING while the process is up.
		return &hpb.HealthCheckResponse{Status: hpb.HealthCheckResponse_SERVING}, nil
	case service == s.readinessService:
		return &hpb.HealthCheckResponse{Status: s.GetStatus()}, nil
	default:
		return nil, status.Errorf(codes.NotFound, "unknown health service %q", service)
	}
}

// Watch implements grpc_health_v1.HealthServer: it sends the current view
// immediately and then every transition of that view (readiness watchers see
// the drain transition on graceful shutdown; liveness watchers see none).
func (s *HealthServer) Watch(req *hpb.HealthCheckRequest, srv hpb.Health_WatchServer) error {
	service := req.GetService()
	if service != "" && service != s.readinessService {
		return status.Errorf(codes.NotFound, "unknown health service %q", service)
	}
	current := func() hpb.HealthCheckResponse_ServingStatus {
		if service == "" {
			return hpb.HealthCheckResponse_SERVING
		}
		return s.GetStatus()
	}
	w := healthWatcher{ch: make(chan hpb.HealthCheckResponse_ServingStatus, 1), service: service}
	s.mu.Lock()
	s.watchers[w] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.watchers, w)
		s.mu.Unlock()
	}()

	if err := srv.Send(&hpb.HealthCheckResponse{Status: current()}); err != nil {
		return err
	}
	for {
		select {
		case <-srv.Context().Done():
			return nil
		case st := <-w.ch:
			if err := srv.Send(&hpb.HealthCheckResponse{Status: st}); err != nil {
				return err
			}
		}
	}
}
