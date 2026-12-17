package plugin

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/gogf/gf/v2/encoding/gjson"
)

// TestWarnUnknownConfigFields verifies the typo detector: unknown top-level,
// nested and array-element fields each produce one warning with the full
// path; known fields stay silent.
func TestWarnUnknownConfigFields(t *testing.T) {
	t.Parallel()

	cfg := gjson.New(map[string]any{
		"modelKey":      "model",
		"modeltoheader": "typo", // wrong case: silently ignored by the plugin
		"autoRouting": map[string]any{
			"enable": true,
			// A typo'd key is reported as a whole; elements of correctly named
			// arrays are validated per element.
			"ruls":  []any{map[string]any{"pattern": "a"}},
			"rules": []any{map[string]any{"pattern": "a", "model": "m", "extra": 1}},
		},
	})
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	WarnUnknownConfigFields(cfg, logger, "test-plugin", ConfigSchema{
		"modelKey": nil,
		"autoRouting": ConfigSchema{
			"enable": nil,
			"rules":  []ConfigSchema{{"pattern": nil, "model": nil}},
		},
	})

	out := buf.String()
	for _, want := range []string{"modeltoheader", "autoRouting.ruls", "autoRouting.rules[0].extra"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected a warning mentioning %q, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "modelKey") || strings.Contains(out, "autoRouting.enable") {
		t.Fatalf("known fields must not be reported:\n%s", out)
	}
	if strings.Count(out, "unknown config field") != 3 {
		t.Fatalf("expected exactly three warnings, got:\n%s", out)
	}
}

func TestWarnUnknownConfigFieldsNilSafe(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	WarnUnknownConfigFields(nil, logger, "p", ConfigSchema{"a": nil})
	WarnUnknownConfigFields(gjson.New(map[string]any{"a": 1}), nil, "p", ConfigSchema{"a": nil})
	if buf.Len() != 0 {
		t.Fatalf("nil inputs must not log: %s", buf.String())
	}
}
