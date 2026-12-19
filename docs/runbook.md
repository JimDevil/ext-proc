# Runbook

Operational playbook for running ext-proc in production. Configuration
reference lives in `manifest/config/config.yaml` comments; metrics and alerts
in [`docs/metrics.md`](metrics.md).

## Failure modes

### ext-proc down or unreachable → gateway 503

With `failure_mode_allow: false` (the recommended posture for auth/routing
plugins) every request through a patched gateway fails with
`status_on_error` (503 by default) when the ext_proc gRPC stream cannot be
established.

1. Check the pod is Running and Ready: `kubectl get pods -l app=ext-proc -n <ns>`.
2. Check recent logs: `kubectl logs -l app=ext-proc -n <ns> --tail=100`
   (bootstrap failures print a single clear cause and exit).
3. Check reachability from the gateway side: the ext_proc cluster must be
   `http2_protocol_options: {}` (gRPC); verify the Service selector and
   NetworkPolicy allow the gateway namespace on port 50051. For a Unix-socket
   sidecar, verify both containers mount the same `emptyDir` at the socket
   directory, the socket file exists with mode `0660`, and the gateway
   container has the shared `fsGroup`; a stale socket is replaced on startup,
   while an active socket or a regular file is never overwritten.
4. Degradation lever: setting `failure_mode_allow: true` lets traffic bypass
   the plugins during an outage. Decide per environment — for auth plugins
   (apikey-extract with `required: true`) bypassing means serving unauthenticated
   traffic.

### Plugin errors → per-plugin failure policy

- `fail_closed` (default): the request aborts; the access log shows
  `shortCircuited=true` only for plugin-initiated rejections, while
  `errored=true` marks policy escalations. `extproc_plugin_failures_total`
  carries the plugin/phase/policy labels.
- `fail_open`: the plugin's mutations are rolled back and the request
  continues without its effect.

A plugin that MUST always reject (auth) uses `ctx.CancelRequest`; a plain
error only escalates through the policy and Envoy still holds the final say
via `failure_mode_allow`.

### OOM / memory pressure

Worst-case buffered body memory is `maxRecvMsgSize x maxConcurrentStreams`
(one full body per stream). Startup warns past 2 GiB and refuses > 64 GiB.
If `process_resident_memory_bytes` approaches the container limit:

1. Lower `maxConcurrentStreams` first (largest lever).
2. Lower `maxRecvMsgSize` only in lockstep with the Envoy filter's body
   buffer configuration.
3. Inspect live allocations via `go_heap_inuse_bytes`, or enable
   `server.enablePprof` and capture `/debug/pprof/heap`.

### Zombie streams (lost peers)

Half-open TCP connections (LB/NAT dropped the peer without RST) used to pin
goroutines and retired plugin generations forever. gRPC keepalive is enabled
by default (`server.keepAlive`, 60s/20s/30s); if `go_goroutines` still grows
linearly with `extproc_active_streams` while traffic drops, check for
intermediate proxies that strip HTTP/2 PING frames.

## Graceful shutdown & probes

SIGTERM: mark unready → wait `unreadyPropagationDelaySeconds` → drain streams
up to `terminationGracePeriodSeconds` → force stop.

- Liveness probe: `grpc` without a `service` field (always SERVING while the
  process is up — a drain never triggers a restart).
- Readiness probe: `grpc` with `service: ext-proc` (NOT_SERVING during drain).
- Unix-socket sidecar: Kubernetes `grpc` probes cannot target a Unix socket;
  use HTTP `/healthz` and `/readyz` on the metrics listener instead.
- Set the pod's `terminationGracePeriodSeconds` larger than
  `unreadyPropagationDelaySeconds + server.terminationGracePeriodSeconds`.

## Hot reload

Editing the config file rebuilds the plugin chain; in-flight streams keep the
old generation until they finish. Verify after an edit:

```sh
kubectl logs -f deploy/ext-proc -n <ns> | grep --line-buffered "config reloaded"
```

If nothing appears (k8s ConfigMap updates replace the watched file via an
atomic symlink swap, which some watchers miss), send SIGHUP as the operator
fallback — on hosts with a shell:

```sh
kubectl exec deploy/ext-proc -- /bin/kill -HUP 1   # scratch image: no shell, use ephemeral debug container
kubectl debug -it deploy/ext-proc --image=busybox -- /bin/kill -HUP 1
```

Only `chain` (plugins and their configs) is hot-reloadable; `app`, `logger`
and `server` changes are rejected and keep the previous generation.

## Route-level (ingress) plugin binding

Plugins scope globally or per route through their `matchRules`
(`domain` / `ingress` / `pathPrefix` dimensions; first match wins; rule
config deep-merges over the global config; `disable: true` switches the
plugin off for those routes).

The `ingress` dimension matches the Envoy route name — for Higress ingress
routes `<namespace>/<ingress-name>`, the same values a higress WasmPlugin
`matchRules.ingress` binds by. It requires the Envoy filter to forward the
identity (`request_attributes: [xds.route_name]`, included in
[`manifest/envoyfilter-demo.yaml`](../manifest/envoyfilter-demo.yaml)).

Find the route name of a live route from the gateway config dump:

```sh
kubectl exec -n <gateway-ns> deploy/<gateway> -- \
  curl -s localhost:15000/config_dump | jq -r '.. | .name? // empty' | grep -i <ingress-name>
```

When the attribute is absent the dimension never matches and the global
config applies — a rule that "does nothing" usually means the EnvoyFilter
misses `request_attributes`.

## Access log

One info-level line per finished stream (`request stream finished`):
request/trace IDs, method, query-free path, authority, duration, and the
outcome flags (`shortCircuited` + status, `canceled`, `errored`). Disable
with `server.accessLog: false`. Raw headers, bodies and query strings are
never logged.
