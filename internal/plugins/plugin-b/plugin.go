// Package pluginb is a demo plugin that logs the configured word in every
// phase of the ext_proc lifecycle.
package pluginb

import (
	"log/slog"

	extproc "github.com/JimDevil/ext-proc/sdk"
	gfjson "github.com/gogf/gf/v2/encoding/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
)

// PluginB is the demo plugin. Instances are rebuilt whole on config hot reload,
// so they are immutable at runtime.
type PluginB struct {
	plugin.BasePlugin
	config *Config
	logger *slog.Logger
}

// New is the plugin factory.
func New() plugin.Plugin { return &PluginB{} }

// init self-registers the plugin.
func init() { plugin.Register("plugin-b", New) }

// Name implements plugin.Plugin.
func (p *PluginB) Name() string { return "plugin-b" }

// Init implements plugin.Plugin: parses the plugin-private config.
func (p *PluginB) Init(cfg *gfjson.Json, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	c, err := parseConfig(cfg, logger)
	if err != nil {
		return err
	}
	p.config = c
	p.logger = logger.With(slog.String("plugin", p.Name()))
	return nil
}

// log writes one phase log line with the configured word and route identity.
func (p *PluginB) log(ctx plugin.Context, msg string) {
	p.logger.Info(msg,
		slog.String("word", p.config.Word),
		slog.String("route", ctx.RequestInfo().RouteName))
}

// OnRequestHeaders implements plugin.Plugin.
func (p *PluginB) OnRequestHeaders(ctx plugin.Context, _ extproc.AllHeaders) error {
	p.log(ctx, "plugin-b handler request header")
	return nil
}

// OnRequestBody implements plugin.Plugin.
func (p *PluginB) OnRequestBody(ctx plugin.Context, _ []byte) error {
	p.log(ctx, "plugin-b handler request body")
	return nil
}

// OnRequestTrailers implements plugin.Plugin.
func (p *PluginB) OnRequestTrailers(ctx plugin.Context, _ extproc.AllHeaders) error {
	p.log(ctx, "plugin-b handler request trailers")
	return nil
}

// OnResponseHeaders implements plugin.Plugin.
func (p *PluginB) OnResponseHeaders(ctx plugin.Context, _ extproc.AllHeaders) error {
	p.log(ctx, "plugin-b handler response header")
	return nil
}

// OnResponseBody implements plugin.Plugin.
func (p *PluginB) OnResponseBody(ctx plugin.Context, _ []byte) error {
	p.log(ctx, "plugin-b handler response body")
	return nil
}

// OnResponseTrailers implements plugin.Plugin.
func (p *PluginB) OnResponseTrailers(ctx plugin.Context, _ extproc.AllHeaders) error {
	p.log(ctx, "plugin-b handler response trailers")
	return nil
}
