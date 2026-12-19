// Package plugina is a demo plugin that logs the configured word in every
// phase of the ext_proc lifecycle.
package plugina

import (
	"log/slog"

	extproc "github.com/JimDevil/ext-proc/sdk"
	gfjson "github.com/gogf/gf/v2/encoding/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
)

// PluginA is the demo plugin. Instances are rebuilt whole on config hot reload,
// so they are immutable at runtime.
type PluginA struct {
	plugin.BasePlugin
	config *Config
	logger *slog.Logger
}

// New is the plugin factory.
func New() plugin.Plugin { return &PluginA{} }

// init self-registers the plugin.
func init() { plugin.Register("plugin-a", New) }

// Name implements plugin.Plugin.
func (p *PluginA) Name() string { return "plugin-a" }

// Init implements plugin.Plugin: parses the plugin-private config.
func (p *PluginA) Init(cfg *gfjson.Json, logger *slog.Logger) error {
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

// OnRequestHeaders implements plugin.Plugin.
func (p *PluginA) OnRequestHeaders(_ plugin.Context, _ extproc.AllHeaders) error {
	p.logger.Info("plugin-a handler request header", slog.String("word", p.config.Word))
	return nil
}

// OnRequestBody implements plugin.Plugin.
func (p *PluginA) OnRequestBody(_ plugin.Context, _ []byte) error {
	p.logger.Info("plugin-a handler request body", slog.String("word", p.config.Word))
	return nil
}

// OnRequestTrailers implements plugin.Plugin.
func (p *PluginA) OnRequestTrailers(_ plugin.Context, _ extproc.AllHeaders) error {
	p.logger.Info("plugin-a handler request trailers", slog.String("word", p.config.Word))
	return nil
}

// OnResponseHeaders implements plugin.Plugin.
func (p *PluginA) OnResponseHeaders(_ plugin.Context, _ extproc.AllHeaders) error {
	p.logger.Info("plugin-a handler response header", slog.String("word", p.config.Word))
	return nil
}

// OnResponseBody implements plugin.Plugin.
func (p *PluginA) OnResponseBody(_ plugin.Context, _ []byte) error {
	p.logger.Info("plugin-a handler response body", slog.String("word", p.config.Word))
	return nil
}

// OnResponseTrailers implements plugin.Plugin.
func (p *PluginA) OnResponseTrailers(_ plugin.Context, _ extproc.AllHeaders) error {
	p.logger.Info("plugin-a handler response trailers", slog.String("word", p.config.Word))
	return nil
}
