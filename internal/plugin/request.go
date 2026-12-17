package plugin

// RequestInfo is the request metadata captured from the request-headers
// phase. Body/trailer phases cannot read headers, so the bridge keeps this
// available for the whole stream.
type RequestInfo struct {
	Scheme    string
	Authority string
	Method    string
	Path      string
	FullPath  string
	RequestID string
	TraceID   string
	SpanID    string
	// RouteName is the matched Envoy route name (attribute xds.route_name,
	// sent when the ext_proc filter lists it under request_attributes). For
	// Higress-managed ingress routes the format is "<namespace>/<ingress-name>",
	// the same identity higress WasmPlugin matchRules bind by. Empty when the
	// Envoy side does not forward the attribute.
	RouteName string
}
