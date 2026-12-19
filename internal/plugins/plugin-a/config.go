package plugina

import (
	"log/slog"

	gfjson "github.com/gogf/gf/v2/encoding/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin"
)

// defaultWord is the word logged when the config leaves it empty.
const defaultWord = "hello"

// Config is the plugin-private config.
type Config struct {
	// Word is the message logged in each lifecycle phase.
	Word string
}

// parseConfig parses the plugin config from its config node; a nil cfg
// (missing section) means all defaults.
func parseConfig(cfg *gfjson.Json, logger *slog.Logger) (*Config, error) {
	c := &Config{Word: defaultWord}
	if cfg == nil {
		return c, nil
	}
	if v := cfg.Get("word").String(); v != "" {
		c.Word = v
	}
	plugin.WarnUnknownConfigFields(cfg, logger, "plugin-a", plugin.ConfigSchema{
		"word": nil,
	})
	return c, nil
}
