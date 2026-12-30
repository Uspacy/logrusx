package logrusx

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// TraceHeaders returns the names of the W3C Trace Context headers, traceparent and tracestate.
// Queue messages carry them as attributes. An SQS consumer has to request them by name in
// MessageAttributeNames.
func TraceHeaders() []string {
	return propagation.TraceContext{}.Fields()
}

// ContextWithRequestTrace returns ctx with the trace of the request headers, where
// Logging.WithContext finds it. It returns ctx itself when the headers hold no valid trace.
func ContextWithRequestTrace(ctx context.Context, header http.Header) context.Context {
	return propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(header))
}

// TraceMiddleware puts the trace of the request headers into the request context.
func TraceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(ContextWithRequestTrace(r.Context(), r.Header)))
	})
}

// ContextWithMessageTrace returns ctx with the trace a queue message carries in its attributes.
// A trace that ctx already has is replaced.
//
// A message without a valid trace gets one computed from its ID (see ContextWithComputedTrace), so
// all attempts to process the message share one trace.
func ContextWithMessageTrace(ctx context.Context, attributes map[string]string, messageID string) context.Context {
	// Extracted into an empty context to tell the trace of the message from the one of ctx
	message := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier(attributes))
	if span := trace.SpanContextFromContext(message); span.IsValid() {
		return trace.ContextWithRemoteSpanContext(ctx, span)
	}
	return ContextWithComputedTrace(ctx, messageID)
}

// ContextWithComputedTrace returns ctx with a trace computed from key: the same key always gives
// the same trace. It is for work that has no trace to continue, but has a stable ID.
// It returns ctx itself when key is empty.
//
// The trace ID is the first 16 bytes of the SHA-256 of key, the span ID is the next 8. Services in
// other languages compute it the same way, so the algorithm must not change.
func ContextWithComputedTrace(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	sum := sha256.Sum256([]byte(key))
	return trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID(sum[:16]),
		SpanID:     trace.SpanID(sum[16:24]),
		TraceFlags: trace.FlagsSampled,
	}))
}

// SNSAttributes returns the string attributes of an SNS message in the form a Lambda function
// receives them (events.SNSEntity.MessageAttributes).
func SNSAttributes(attributes map[string]any) map[string]string {
	values := make(map[string]string, len(attributes))
	for name, attribute := range attributes {
		if fields, ok := attribute.(map[string]any); ok {
			if value, ok := fields["Value"].(string); ok {
				values[name] = value
			}
		}
	}
	return values
}

// SNSBodyAttributes returns the string attributes of an SNS message delivered through SQS: SNS
// writes them into the message body. The result is empty when the body is not an SNS envelope, for
// example with raw message delivery, where they are attributes of the SQS message itself.
func SNSBodyAttributes(body string) map[string]string {
	var envelope struct {
		MessageAttributes map[string]any
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		return map[string]string{}
	}
	return SNSAttributes(envelope.MessageAttributes)
}

// InjectTrace writes the trace of ctx into the headers of an outgoing request. It does nothing
// when ctx has no trace or header is nil.
func InjectTrace(ctx context.Context, header http.Header) {
	if header == nil {
		return
	}
	propagation.TraceContext{}.Inject(ctx, propagation.HeaderCarrier(header))
}

// TraceAttributes returns the trace of ctx as attributes of a message to publish. The result is
// empty when ctx has no trace.
func TraceAttributes(ctx context.Context) map[string]string {
	attributes := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, attributes)
	return attributes
}

// TraceTransport returns a RoundTripper that adds the trace of the request context to every request
// and sends it with base, http.DefaultTransport if base is nil.
//
// Use it only in clients of your own services, so that trace IDs are not sent to third parties.
func TraceTransport(base http.RoundTripper) http.RoundTripper {
	return traceTransport{base: base}
}

type traceTransport struct {
	base http.RoundTripper
}

func (t traceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if trace.SpanContextFromContext(req.Context()).IsValid() {
		req = req.Clone(req.Context()) // a RoundTripper must not modify the request
		InjectTrace(req.Context(), req.Header)
	}
	if t.base == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return t.base.RoundTrip(req)
}
