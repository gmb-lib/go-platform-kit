package observability

import (
	"context"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// A server span loses the three address attributes and keeps everything else it
// was started with; a client span keeps the address of the service it called.
func TestAddressFreeTracer(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	tracer := addressFreeProvider{}.Tracer("test")
	address := []attribute.KeyValue{
		attribute.String("client.address", "192.0.2.7"),
		attribute.String("network.peer.address", "192.0.2.8"),
		attribute.Int("network.peer.port", 4711),
	}
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	linked := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})

	parent, outer := tracer.Start(context.Background(), "outer")
	_, server := tracer.Start(parent, "server",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(address...),
		trace.WithAttributes(attribute.String("url.path", "/a")),
		trace.WithNewRoot(),
		trace.WithLinks(trace.Link{SpanContext: linked}),
		trace.WithTimestamp(started),
	)
	server.End()
	_, client := tracer.Start(parent, "client", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(address...))
	client.End()
	outer.End()

	spans := exporter.GetSpans()
	qt.Assert(t, qt.HasLen(spans, 3))

	qt.Check(t, qt.DeepEquals(attrs(spans[0]), map[attribute.Key]string{"url.path": "/a"}))
	qt.Check(t, qt.Equals(spans[0].SpanKind, trace.SpanKindServer))
	qt.Check(t, qt.IsFalse(spans[0].Parent.IsValid()))
	qt.Check(t, qt.HasLen(spans[0].Links, 1))
	qt.Check(t, qt.IsTrue(spans[0].StartTime.Equal(started)))

	qt.Check(t, qt.HasLen(spans[1].Attributes, 3))
	qt.Check(t, qt.Equals(spans[1].Parent.SpanID(), outer.SpanContext().SpanID()))
}
