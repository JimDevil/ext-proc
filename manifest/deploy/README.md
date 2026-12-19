# Deployment modes

ext-proc supports three layouts; the difference is the listener, the security
boundary and how Envoy discovers it.

| | Same-Pod sidecar (TCP) | Same-Pod sidecar (Unix socket) | Cross-Pod Deployment |
|---|---|---|---|
| Manifests | `sidecar/deployment-patch.yaml` + `sidecar/config.yaml` | `uds/deployment-patch.yaml` + `uds/config.yaml` | `deployment.yaml` |
| `server.bindAddress` | `127.0.0.1` | ignored; set `server.unixSocketPath` | `0.0.0.0` |
| `server.metricsBindAddress` | `127.0.0.1` | `0.0.0.0` (Pod IP probes; no Service) | `0.0.0.0` (scraped by monitoring) |
| Envoy cluster | `127.0.0.1:50051` (h2c) | `address.pipe.path: /var/run/ext-proc/ext-proc.sock` | `ext-proc.<ns>.svc:50051` |
| TLS | Not needed on loopback; terminate at the gateway | Must be disabled (Pod-local socket) | Enable `server.tls`; use `clientCAFile` for mTLS |
| NetworkPolicy | Not needed for ingress | Not needed (Pod-local socket) | Required: only the gateway and monitoring namespaces |
| Scaling | Scales with the gateway Pod | Scales with the gateway Pod | Independent replicas + PDB/HPA |
| Failure domain | Coupled to the gateway Pod | Coupled to the gateway Pod | Independent; recommended for production |

## Sidecar

1. Create a ConfigMap from `sidecar/config.yaml` named `ext-proc-sidecar-config`.
2. Apply `sidecar/deployment-patch.yaml` to the gateway Deployment (or use it
   as a kustomize patch).
3. Point the Envoy ext_proc cluster at `127.0.0.1:50051` with
   `http2_protocol_options` (h2c). No Service is required.

The sidecar still exposes gRPC health on loopback, so the Pod's readiness can
include the gateway and ext-proc probes. `/metrics`, `/healthz` and `/readyz`
are on `127.0.0.1:19090`; scrape them through the Pod annotation or a sidecar
scraper.

## Unix-socket sidecar

A same-Pod sidecar can listen on a Unix domain socket instead of a TCP port.
This avoids exposing a gRPC port and needs no TLS; Envoy and ext-proc share a
writable `emptyDir` mounted at `/var/run/ext-proc`.

1. Create a ConfigMap from `uds/config.yaml` named `ext-proc-uds-config`.
2. Apply `uds/deployment-patch.yaml` to the gateway Deployment (or use it as a
   kustomize patch). The patch sets Pod `fsGroup: 65532` and mounts the shared
   `ext-proc-uds` emptyDir into the ext-proc container. Mount the same volume
   into the gateway's Envoy container at `/var/run/ext-proc`.
3. Point the Envoy ext_proc cluster at the socket with `pipe` and
   `http2_protocol_options` (h2c):

```yaml
- applyTo: CLUSTER
  match:
    context: GATEWAY
  patch:
    operation: ADD
    value:
      name: ext-proc-cluster
      connect_timeout: 2s
      type: STATIC
      http2_protocol_options: {}
      load_assignment:
        cluster_name: ext-proc-cluster
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    pipe:
                      path: /var/run/ext-proc/ext-proc.sock
```

The server creates the socket with mode `0660`, removes a stale socket left by
a crashed process at startup (an active socket or a regular file is never
replaced), and removes its own socket on shutdown. `server.tls.enabled` must
stay `false` with `server.unixSocketPath`; validation rejects the combination.
The metrics/health HTTP listener remains TCP (`metricsBindAddress` in
`uds/config.yaml` is `0.0.0.0` so kubelet HTTP probes can reach it on the Pod
IP; there is no Service in front of it). Kubernetes `grpc` probes cannot target
a Unix socket, so the UDS patch uses HTTP `/healthz` and `/readyz` probes.

## Cross-Pod

1. Create the TLS Secret and set `server.tls.enabled: true`,
   `certFile`/`keyFile` to the mounted paths and `clientCAFile` for mTLS.
2. Apply `deployment.yaml` (adjust the NetworkPolicy namespace/pod labels).
3. Point Envoy's ext_proc cluster at the Service DNS name and configure
   `transport_socket` with the same CA/SAN. Enable `failure_mode_allow: false`
   for auth-critical chains.
4. Keep an HPA/PDB in place; the process drains on SIGTERM after marking
   `/readyz` and the gRPC health check unready.

## Metrics and alerts

The HTTP port exposes `/metrics`, `/healthz`, `/readyz` and (when
`server.enablePprof` is on) `/debug/pprof`. Plugin-level metrics are
`extproc_plugin_duration_seconds{plugin,phase}` and
`extproc_plugin_failures_total{plugin,phase,policy}`; stream-level metrics
include `extproc_streams_total`, `extproc_errored_streams_total`,
`extproc_stream_duration_seconds` and `extproc_panic_recoveries_total`. The
registry also carries the standard `go_*`/`process_*` collectors.

Apply `prometheus-rules.yaml` (Prometheus Operator) and adjust the `job` label
to match your scrape configuration. Import `grafana-dashboard.json` into
Grafana and select the Prometheus datasource; the dashboard uses a `$job`
variable defaulting to `ext-proc`.

## Probes

- **Liveness**: `grpc` on 50051 without a `service` field — the empty health
  service stays SERVING while the process is up, so a graceful-shutdown drain
  can never trigger a kubelet restart.
- **Readiness**: `grpc` on 50051 with `service: ext-proc` — NOT_SERVING from
  the moment SIGTERM starts draining. HTTP `/readyz` on the metrics port
  mirrors it.
- **Unix-socket sidecar**: Kubernetes `grpc` probes cannot target a Unix
  socket; use HTTP `/healthz` and `/readyz` on the metrics listener as in
  `uds/deployment-patch.yaml`. The in-container gRPC health service still
  implements both views for clients that dial the socket.
- Set the Pod `terminationGracePeriodSeconds` above
  `unreadyPropagationDelaySeconds + server.terminationGracePeriodSeconds`.

## Hot reload

Editing the mounted config rebuilds the plugin chain (only the `chain`
section is reloadable). After a ConfigMap change, verify the `config reloaded`
log line; k8s symlink-swap updates occasionally miss the file watcher — send
`SIGHUP` (forces a re-read) or restart the Pod. The full playbook, including
failure modes and memory sizing, lives in [`docs/runbook.md`](../../docs/runbook.md).

## TLS files

The server reads certificate files at startup. Set
`server.tls.reloadIntervalSeconds` (for example `30`) to poll the files and
swap certificate/CA material atomically; a failed reload keeps the previous
material. With `0`, rotate by rolling the Pods after updating the Secret.
