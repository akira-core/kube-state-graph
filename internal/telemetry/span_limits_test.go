package telemetry

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// TestNewTracerProvider_BoundsAttributeValues reads the attribute back from a
// span that is never ended, so the exporter is never asked to send anything.
func TestNewTracerProvider_BoundsAttributeValues(t *testing.T) {
	const sent = 10_000
	for _, tc := range []struct {
		name, spanVar, sharedVar string
		want                     int
	}{
		{name: "default", want: 2048},
		{name: "span variable", spanVar: "64", want: 64},
		{name: "shared variable", sharedVar: "4096", want: 4096},
		{name: "negative means unlimited", spanVar: "-1", want: sent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", tc.spanVar)
			t.Setenv("OTEL_ATTRIBUTE_VALUE_LENGTH_LIMIT", tc.sharedVar)

			tp, err := newTracerProvider(context.Background(), resource.Empty())
			require.NoError(t, err)
			t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

			_, span := tp.Tracer("test").Start(context.Background(), "GET /v1/graph")
			span.SetAttributes(attribute.String("url.query", strings.Repeat("x", sent)))

			ro, ok := span.(sdktrace.ReadOnlySpan)
			require.True(t, ok)
			require.Len(t, ro.Attributes(), 1)
			require.Len(t, ro.Attributes()[0].Value.AsString(), tc.want)
		})
	}
}
