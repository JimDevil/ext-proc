package plugin

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/gogf/gf/v2/encoding/gjson"
)

// ConfigSchema describes the known keys of a plugin's private config. A nil
// value is a leaf field; a ConfigSchema value recurses into an object; a
// []ConfigSchema value validates every element of an array of objects.
type ConfigSchema map[string]any

// WarnUnknownConfigFields logs one warning for every key under cfg that the
// schema does not know. Plugin parsers read only the keys they know, so a
// typo (modeltoheader instead of modelToHeader) silently disables a feature
// with no other trace. Warnings rather than errors: newer configs must stay
// loadable by older binaries. Call it once per plugin instance from Init.
func WarnUnknownConfigFields(cfg *gjson.Json, logger *slog.Logger, pluginName string, schema ConfigSchema) {
	if cfg == nil || logger == nil || len(schema) == 0 {
		return
	}
	walkUnknownConfig(pluginName, cfg.Map(), schema, "", func(path string) {
		logger.Warn("unknown config field; it is silently ignored, check for typos",
			slog.String("plugin", pluginName),
			slog.String("field", path))
	})
}

// walkUnknownConfig compares one config object against its schema level.
func walkUnknownConfig(pluginName string, node map[string]any, schema ConfigSchema, prefix string, warn func(string)) {
	for _, k := range slices.Sorted(maps.Keys(node)) {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		expected, known := schema[k]
		if !known {
			warn(path)
			continue
		}
		switch want := expected.(type) {
		case ConfigSchema:
			if obj, ok := node[k].(map[string]any); ok {
				walkUnknownConfig(pluginName, obj, want, path, warn)
			}
		case []ConfigSchema:
			if len(want) == 0 {
				continue
			}
			arr, ok := node[k].([]any)
			if !ok {
				continue
			}
			for i, item := range arr {
				if obj, ok := item.(map[string]any); ok {
					walkUnknownConfig(pluginName, obj, want[0], fmt.Sprintf("%s[%d]", path, i), warn)
				}
			}
		}
	}
}
