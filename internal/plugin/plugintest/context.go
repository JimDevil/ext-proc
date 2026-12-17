// Package plugintest provides an in-memory implementation of plugin.Context
// for plugin unit tests; it records every operation a plugin performs so tests
// can assert on them.
package plugintest

import (
	"context"

	extproc "github.com/JimDevil/ext-proc/sdk"

	"github.com/JimDevil/ext-proc/internal/plugin"
)

// HeaderOp records one header operation.
type HeaderOp struct {
	// Action is one of append / overwrite / remove.
	Action string
	Name   string
	Value  string
}

// MockContext is the in-memory plugin.Context implementation (tests only).
type MockContext struct {
	ops           []HeaderOp
	body          []byte
	bodySet       bool
	values        map[string]any
	eos           bool
	aborted       bool
	cancelStatus  int32
	cancelBody    string
	cancelHeaders map[string]extproc.HeaderValue
	ctx           context.Context
	requestInfo   plugin.RequestInfo

	routeCacheCleared bool
	responseStatus    int32
	responseStatusSet bool
	responseBuffered  bool
	checkpoint        mockCheckpoint
	hasCheckpoint     bool
}

// mockCheckpoint is the opaque snapshot used by BeginPlugin/RollbackPlugin.
type mockCheckpoint struct {
	ops               []HeaderOp
	body              []byte
	bodySet           bool
	values            map[string]any
	eos               bool
	aborted           bool
	cancelStatus      int32
	cancelBody        string
	cancelHeaders     map[string]extproc.HeaderValue
	routeCacheCleared bool
	responseStatus    int32
	responseStatusSet bool
	responseBuffered  bool
}

// NewMockContext builds an empty mock context.
func NewMockContext() *MockContext {
	return &MockContext{values: map[string]any{}, ctx: context.Background()}
}

// WithContext sets the stream context returned by Context (chainable).
func (m *MockContext) WithContext(ctx context.Context) *MockContext {
	m.ctx = ctx
	return m
}

// RouteCacheCleared reports whether ClearRouteCache was called.
func (m *MockContext) RouteCacheCleared() bool { return m.routeCacheCleared }

// ResponseStatus returns the upstream status the plugin overwrote; false when
// it was never changed.
func (m *MockContext) ResponseStatus() (int32, bool) { return m.responseStatus, m.responseStatusSet }

// ResponseBodyBuffered reports whether BufferResponseBody was called.
func (m *MockContext) ResponseBodyBuffered() bool { return m.responseBuffered }

// WithEndOfStream sets the EndOfStream return value (chainable).
func (m *MockContext) WithEndOfStream(v bool) *MockContext {
	m.eos = v
	return m
}

// HeaderOps returns all recorded header operations, in order.
func (m *MockContext) HeaderOps() []HeaderOp {
	return append([]HeaderOp(nil), m.ops...)
}

// LastHeaderValue returns the most recent set/append value for a header;
// false when the header was never operated on.
func (m *MockContext) LastHeaderValue(name string) (string, bool) {
	for i := len(m.ops) - 1; i >= 0; i-- {
		op := m.ops[i]
		if op.Action != "remove" && op.Name == name {
			return op.Value, true
		}
	}
	return "", false
}

// RemovedHeaders returns the names of removed headers.
func (m *MockContext) RemovedHeaders() []string {
	var out []string
	for _, op := range m.ops {
		if op.Action == "remove" {
			out = append(out, op.Name)
		}
	}
	return out
}

// Body returns the last ReplaceBody content; false when never replaced.
func (m *MockContext) Body() ([]byte, bool) {
	return m.body, m.bodySet
}

// CancelStatus returns the short-circuit status code; false when not aborted.
func (m *MockContext) CancelStatus() (int32, bool) {
	return m.cancelStatus, m.aborted
}

// CancelBody returns the short-circuit response body.
func (m *MockContext) CancelBody() string { return m.cancelBody }

// CancelHeaders returns the headers attached to the short-circuit response.
func (m *MockContext) CancelHeaders() map[string]extproc.HeaderValue { return m.cancelHeaders }

// ---- plugin.Context implementation ----

func (m *MockContext) ContinueRequest() error { return nil }

func (m *MockContext) CancelRequest(status int32, headers map[string]extproc.HeaderValue, body string) error {
	m.aborted = true
	m.cancelStatus = status
	m.cancelBody = body
	m.cancelHeaders = headers
	return nil
}

func (m *MockContext) AppendHeader(name string, hv extproc.HeaderValue) error {
	m.ops = append(m.ops, HeaderOp{Action: "append", Name: name, Value: hv.Value})
	return nil
}

func (m *MockContext) OverwriteHeader(name string, hv extproc.HeaderValue) error {
	m.ops = append(m.ops, HeaderOp{Action: "overwrite", Name: name, Value: hv.Value})
	return nil
}

func (m *MockContext) RemoveHeader(name string) error {
	m.ops = append(m.ops, HeaderOp{Action: "remove", Name: name})
	return nil
}

func (m *MockContext) ReplaceBody(body []byte) error {
	m.body = body
	m.bodySet = true
	return nil
}

func (m *MockContext) EndOfStream() bool { return m.eos }

func (m *MockContext) SetValue(name string, val any) error {
	m.values[name] = val
	return nil
}

func (m *MockContext) GetValue(name string) (any, bool) {
	v, ok := m.values[name]
	return v, ok
}

func (m *MockContext) Aborted() bool { return m.aborted }

// WithRequestInfo sets the metadata returned by RequestInfo (chainable).
func (m *MockContext) WithRequestInfo(info plugin.RequestInfo) *MockContext {
	m.requestInfo = info
	return m
}

func (m *MockContext) RequestInfo() plugin.RequestInfo { return m.requestInfo }

func (m *MockContext) Context() context.Context {
	if m.ctx == nil {
		return context.Background()
	}
	return m.ctx
}

func (m *MockContext) ClearRouteCache() { m.routeCacheCleared = true }

func (m *MockContext) OverwriteResponseStatus(status int32) error {
	if err := extproc.ValidateStatus(status); err != nil {
		return err
	}
	m.responseStatus = status
	m.responseStatusSet = true
	return nil
}

func (m *MockContext) BufferResponseBody() { m.responseBuffered = true }

func (m *MockContext) BeginPlugin() {
	values := make(map[string]any, len(m.values))
	for k, v := range m.values {
		values[k] = v
	}
	m.checkpoint = mockCheckpoint{
		ops:               append([]HeaderOp(nil), m.ops...),
		body:              append([]byte(nil), m.body...),
		bodySet:           m.bodySet,
		values:            values,
		eos:               m.eos,
		aborted:           m.aborted,
		cancelStatus:      m.cancelStatus,
		cancelBody:        m.cancelBody,
		cancelHeaders:     m.cancelHeaders,
		routeCacheCleared: m.routeCacheCleared,
		responseStatus:    m.responseStatus,
		responseStatusSet: m.responseStatusSet,
		responseBuffered:  m.responseBuffered,
	}
	m.hasCheckpoint = true
}

func (m *MockContext) RollbackPlugin() {
	if !m.hasCheckpoint {
		return
	}
	c := m.checkpoint
	m.ops = append([]HeaderOp(nil), c.ops...)
	m.body = append([]byte(nil), c.body...)
	m.bodySet = c.bodySet
	m.values = make(map[string]any, len(c.values))
	for k, v := range c.values {
		m.values[k] = v
	}
	m.eos = c.eos
	m.aborted = c.aborted
	m.cancelStatus = c.cancelStatus
	m.cancelBody = c.cancelBody
	m.cancelHeaders = c.cancelHeaders
	m.routeCacheCleared = c.routeCacheCleared
	m.responseStatus = c.responseStatus
	m.responseStatusSet = c.responseStatusSet
	m.responseBuffered = c.responseBuffered
	m.hasCheckpoint = false
}

// Compile-time check that the mock implements the narrow plugin interface.
var _ plugin.Context = (*MockContext)(nil)
