package pluginb

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	extproc "github.com/JimDevil/ext-proc/sdk"
	"github.com/gogf/gf/v2/encoding/gjson"

	"github.com/JimDevil/ext-proc/internal/plugin/plugintest"
)

func newTestPlugin(t *testing.T, cfg map[string]any) (*PluginB, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	p := New()
	var node *gjson.Json
	if cfg != nil {
		node = gjson.New(cfg)
	}
	if err := p.Init(node, logger); err != nil {
		t.Fatalf("plugin init failed: %v", err)
	}
	return p.(*PluginB), &buf
}

func TestConfigWord(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{name: "nil config falls back to the default", cfg: nil, want: defaultWord},
		{name: "empty config falls back to the default", cfg: map[string]any{}, want: defaultWord},
		{name: "configured word is used", cfg: map[string]any{"word": "demo"}, want: "demo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, _ := newTestPlugin(t, tt.cfg)
			if p.config.Word != tt.want {
				t.Fatalf("word mismatch: got %q, want %q", p.config.Word, tt.want)
			}
		})
	}
}

func TestEveryPhaseLogsWord(t *testing.T) {
	t.Parallel()

	headers := extproc.AllHeaders{
		Headers:    map[string][]string{},
		RawHeaders: map[string][][]byte{},
	}
	tests := []struct {
		name   string
		phase  string
		invoke func(p *PluginB, ctx *plugintest.MockContext) error
	}{
		{
			name:  "request headers",
			phase: "plugin-b handler request header",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnRequestHeaders(ctx, headers)
			},
		},
		{
			name:  "request body",
			phase: "plugin-b handler request body",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnRequestBody(ctx, []byte("{}"))
			},
		},
		{
			name:  "request trailers",
			phase: "plugin-b handler request trailers",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnRequestTrailers(ctx, headers)
			},
		},
		{
			name:  "response headers",
			phase: "plugin-b handler response header",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnResponseHeaders(ctx, headers)
			},
		},
		{
			name:  "response body",
			phase: "plugin-b handler response body",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnResponseBody(ctx, []byte("{}"))
			},
		},
		{
			name:  "response trailers",
			phase: "plugin-b handler response trailers",
			invoke: func(p *PluginB, ctx *plugintest.MockContext) error {
				return p.OnResponseTrailers(ctx, headers)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, buf := newTestPlugin(t, map[string]any{"word": "demo"})
			if err := tt.invoke(p, plugintest.NewMockContext()); err != nil {
				t.Fatalf("phase failed: %v", err)
			}
			out := buf.String()
			if !strings.Contains(out, tt.phase) {
				t.Fatalf("log output missing phase message %q: %q", tt.phase, out)
			}
			if !strings.Contains(out, "word=demo") {
				t.Fatalf("log output missing the configured word: %q", out)
			}
		})
	}
}

func TestNilLoggerFallsBackToDefault(t *testing.T) {
	t.Parallel()

	p := New()
	if err := p.Init(nil, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if p.Name() != "plugin-b" {
		t.Fatalf("name mismatch: %q", p.Name())
	}
}
