package observability

import (
	"context"
	"slices"

	"azugo.io/opentelemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// callerAddressFree keeps the caller's address out of the trace store. The
// framework's tracing middleware starts every server span with client.address,
// network.peer.address and network.peer.port: personal data, which the request
// log already holds (source.ip) where an operator needs it. The framework has no
// setting for it, so the tracers it is given drop the three from a server span
// as it starts. Spans of other kinds pass through untouched: there the peer is
// the service called, not a caller.
//
// The provider behind them is the global one, which the framework's tracing sets
// up before it asks for a tracer.
func callerAddressFree() opentelemetry.Option {
	return opentelemetry.TracerProvider(addressFreeProvider{})
}

type addressFreeProvider struct {
	embedded.TracerProvider
}

func (addressFreeProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return addressFreeTracer{next: otel.GetTracerProvider().Tracer(name, opts...)}
}

type addressFreeTracer struct {
	embedded.Tracer

	next trace.Tracer
}

func (t addressFreeTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	cfg := trace.NewSpanStartConfig(opts...)
	if cfg.SpanKind() != trace.SpanKindServer {
		return t.next.Start(ctx, name, opts...)
	}

	// A start option cannot be edited, so the span is started from what the
	// options say, without the three attributes.
	kept := []trace.SpanStartOption{
		trace.WithSpanKind(cfg.SpanKind()),
		trace.WithAttributes(slices.DeleteFunc(slices.Clone(cfg.Attributes()), isCallerAddress)...),
		trace.WithLinks(cfg.Links()...),
	}
	if cfg.NewRoot() {
		kept = append(kept, trace.WithNewRoot())
	}
	if !cfg.Timestamp().IsZero() {
		kept = append(kept, trace.WithTimestamp(cfg.Timestamp()))
	}

	return t.next.Start(ctx, name, kept...)
}

func isCallerAddress(a attribute.KeyValue) bool {
	switch a.Key {
	case semconv.ClientAddressKey, semconv.NetworkPeerAddressKey, semconv.NetworkPeerPortKey:
		return true
	default:
		return false
	}
}
