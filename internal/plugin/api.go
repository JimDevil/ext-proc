// Package plugin defines the plugin contract for this ext_proc server
// (filter-chain pattern).
//
// Every plugin implements the Plugin interface and self-registers in its
// package init(); at runtime a Chain invokes enabled plugins in the configured
// order at each processing phase, and the first plugin that short-circuits
// stops the chain. Plugins have zero coupling to each other, own their own
// config section, and support individual switches plus hot reload.
package plugin

import (
	"context"
	"log/slog"

	extproc "github.com/JimDevil/ext-proc/sdk"
	"github.com/gogf/gf/v2/encoding/gjson"
)

// ChainConfig is the orchestration config for one chain (defined here, in the
// consuming package, and referenced by config.Config). Plugin-private configs
// are not part of the typed struct: BuildRouteTable extracts each plugin's
// config node from the raw config tree by plugin position.
type ChainConfig struct {
	// FailurePolicy is the unified policy for plugin execution failures:
	// fail_closed (default, abort the request) / fail_open (skip and continue).
	FailurePolicy string         `json:"failurePolicy" yaml:"failurePolicy"`
	Plugins       []PluginConfig `json:"plugins"       yaml:"plugins"`
}

// MatchRule scopes ONE plugin to a set of routes (the higress wasmPlugin
// matchRules model, but owned per plugin). A rule matches when ALL of its
// dimensions match; rules are evaluated in order and the FIRST match wins;
// requests matching no rule use the plugin's global config.
//
// The ingress dimension requires the Envoy ext_proc filter to forward the
// route identity: add "xds.route_name" to the filter's request_attributes
// (see manifest/envoyfilter-demo.yaml). A rule with ingress entries never
// matches when the route identity is unknown.
type MatchRule struct {
	// Domain matches the request authority: exact name, "*.example.com" style
	// wildcards, or "*" for any. The port is stripped and the match is
	// case-insensitive.
	Domain []string `json:"domain" yaml:"domain"`
	// Ingress matches the Envoy route name — for Higress-managed ingress
	// routes "<namespace>/<ingress-name>", the same values higress WasmPlugin
	// matchRules bind by. Requires "xds.route_name" in the filter's
	// request_attributes; an empty route identity never matches this
	// dimension.
	Ingress []string `json:"ingress" yaml:"ingress"`
	// PathPrefix matches the request path by prefix; empty matches all paths.
	PathPrefix string `json:"pathPrefix" yaml:"pathPrefix"`
	// Disable turns THIS plugin off for the matched routes (other plugins are
	// unaffected). The rule's config override is ignored when disabled.
	Disable bool `json:"disable" yaml:"disable"`
}

// PluginConfig is the orchestration entry for a single plugin (one item of
// chain.plugins in config.yaml). The plugin-private `config` child node and
// its `matchRules` config overrides are intentionally not typed beyond the
// match dimensions: BuildRouteTable extracts the raw config nodes from the
// config tree and hands them to the plugin's own Init, keeping every plugin's
// configuration modular by construction.
type PluginConfig struct {
	// Name must match the plugin's registered name.
	Name string `json:"name" yaml:"name"`
	// Enabled is the individual switch. A missing key means enabled; set
	// enabled: false to disable a plugin. The pointer distinguishes an absent
	// key from an explicit false, so a typo cannot silently disable traffic.
	Enabled *bool `json:"enabled" yaml:"enabled"`
	// Order defines chain position, ascending; equal orders keep the order
	// they appear in the config file.
	Order int `json:"order" yaml:"order"`
	// FailurePolicy optionally overrides chain.failurePolicy for THIS plugin:
	// fail_closed aborts the request when the plugin errors, fail_open logs
	// and skips it. Empty inherits the chain-level policy. MatchRule variants
	// inherit the resolved policy of their plugin entry.
	FailurePolicy string `json:"failurePolicy" yaml:"failurePolicy"`
	// MatchRules optionally scope THIS plugin to routes: the first matching
	// rule wins (its config overrides the plugin's global config, or Disable
	// switches the plugin off for those routes); requests matching no rule use
	// the global config. Each plugin owns its rules independently — one
	// plugin's rule has no effect on the others.
	MatchRules []MatchRule `json:"matchRules" yaml:"matchRules"`
}

// IsEnabled reports whether the plugin entry participates in the chain.
// Missing enabled defaults to true.
func (p PluginConfig) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

// Context is the narrow interface plugins use to operate on the current
// request. The production implementation bridges the SDK's RequestContext
// (internal/processor); the test implementation lives in
// internal/plugin/plugintest. Plugins depend on this interface only — never on
// SDK stream state directly.
type Context interface {
	// ContinueRequest lets the request through (clears any immediate response).
	// The SDK generates the continue response after the chain finishes, so
	// plugins rarely need to call this explicitly.
	ContinueRequest() error
	// CancelRequest short-circuits: terminates the request with a local reply;
	// the rest of this phase and all later phases are skipped. It returns an
	// error in the trailers phases — the protocol has no immediate response
	// there, so a rejection must happen in an earlier phase.
	CancelRequest(status int32, headers map[string]extproc.HeaderValue, body string) error
	// AppendHeader appends a header (keeps existing values with the same name).
	AppendHeader(name string, hv extproc.HeaderValue) error
	// OverwriteHeader replaces a header.
	OverwriteHeader(name string, hv extproc.HeaderValue) error
	// RemoveHeader removes a header (:method/:authority/host/x-envoy-* are
	// protected by Envoy and will be rejected there).
	RemoveHeader(name string) error
	// ReplaceBody replaces the current body wholesale (requires Envoy's
	// request_body_mode to be BUFFERED).
	ReplaceBody(body []byte) error
	// EndOfStream reports whether the current body message is the last chunk
	// (always true under BUFFERED).
	EndOfStream() bool
	// SetValue writes request-scoped state shared across plugins and phases
	// (unique per stream).
	SetValue(name string, val any) error
	// GetValue reads request-scoped shared state; returns false when absent.
	GetValue(name string) (any, bool)
	// Aborted reports whether the request has been short-circuited (some
	// plugin called CancelRequest).
	Aborted() bool
	// Context returns the stream context. It is canceled when Envoy cancels
	// the stream or its message timeout expires; plugins that call downstream
	// services should pass it along and honor cancellation.
	Context() context.Context
	// RequestInfo returns the request metadata parsed in the headers phase
	// (method, path, authority, request id, W3C trace id).
	RequestInfo() RequestInfo
	// ClearRouteCache asks Envoy to re-evaluate the route after the plugin
	// changed a header that routing depends on.
	ClearRouteCache()
	// OverwriteResponseStatus rewrites the upstream response status. It only
	// takes effect in a response-headers phase.
	OverwriteResponseStatus(status int32) error
	// BufferResponseBody asks Envoy to switch this request's response body to
	// BUFFERED so a later response-body phase can replace it wholesale. It is
	// only honoured in a response-headers phase, when the Envoy filter sets
	// allow_mode_override: true. Do not use it for streaming responses.
	BufferResponseBody()
	// BeginPlugin marks the start of one plugin invocation. The framework
	// calls it before every plugin so it can roll partial mutations and
	// request-scoped state back if that plugin fails under fail_open.
	BeginPlugin()
	// RollbackPlugin restores the phase mutations and request-scoped state
	// captured by BeginPlugin. It is only called by the framework on a failed
	// fail_open plugin.
	RollbackPlugin()
}

// Plugin is the contract every plugin implements. Embed BasePlugin and only
// override the phases you care about.
type Plugin interface {
	// Name matches chain.plugins[].name in config.yaml.
	Name() string
	// Init is called once when the chain is built / hot-reloaded.
	// cfg is this plugin's config node (nil when the section is absent —
	// provide defaults; individual fields may also be missing, check via
	// Get(...).String() style accessors). Returning an error fails startup
	// (fail fast).
	Init(cfg *gjson.Json, logger *slog.Logger) error
	// Close releases plugin resources. It is called on graceful shutdown and
	// for a hot-reload generation once its last in-flight stream has finished,
	// so plugins may own per-generation resources (connections, caches) as long
	// as they release them here. Close must be idempotent.
	Close() error

	// The six phase callbacks. header/trailer keys are lower cased (guaranteed
	// by the SDK); pseudo headers (:path/:method/:authority...) are only
	// visible in the corresponding headers phase.
	OnRequestHeaders(ctx Context, headers extproc.AllHeaders) error
	OnRequestBody(ctx Context, body []byte) error
	OnRequestTrailers(ctx Context, trailers extproc.AllHeaders) error
	OnResponseHeaders(ctx Context, headers extproc.AllHeaders) error
	OnResponseBody(ctx Context, body []byte) error
	OnResponseTrailers(ctx Context, trailers extproc.AllHeaders) error
}

// BasePlugin provides empty defaults for every phase and the lifecycle; embed
// it and override only what you need.
type BasePlugin struct{}

func (BasePlugin) Init(*gjson.Json, *slog.Logger) error                 { return nil }
func (BasePlugin) Close() error                                         { return nil }
func (BasePlugin) OnRequestHeaders(Context, extproc.AllHeaders) error   { return nil }
func (BasePlugin) OnRequestBody(Context, []byte) error                  { return nil }
func (BasePlugin) OnRequestTrailers(Context, extproc.AllHeaders) error  { return nil }
func (BasePlugin) OnResponseHeaders(Context, extproc.AllHeaders) error  { return nil }
func (BasePlugin) OnResponseBody(Context, []byte) error                 { return nil }
func (BasePlugin) OnResponseTrailers(Context, extproc.AllHeaders) error { return nil }

// Factory creates a plugin instance.
type Factory func() Plugin
