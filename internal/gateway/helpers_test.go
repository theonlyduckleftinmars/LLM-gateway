package gateway

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/telemetry"
)

func newTelemetry(t *testing.T, r *sdkmetric.ManualReader, exp *tracetest.InMemoryExporter) *telemetry.Telemetry {
	t.Helper()
	tel, err := telemetry.New(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(r)), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tel
}

func collect(t *testing.T, r *sdkmetric.ManualReader) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func matches(set attribute.Set, want map[string]string) bool {
	for k, v := range want {
		if got, ok := set.Value(attribute.Key(k)); !ok || got.String() != v {
			return false
		}
	}
	return true
}

func sumInt(t *testing.T, m metricdata.Metrics, want map[string]string) int64 {
	t.Helper()
	for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
		if matches(dp.Attributes, want) {
			return dp.Value
		}
	}
	t.Fatalf("%s: no datapoint %v", m.Name, want)
	return 0
}

func attemptCount(t *testing.T, e *env, target, result string) int64 {
	t.Helper()
	return sumInt(t, collect(t, e.reader)["gateway.attempts"], map[string]string{"target": target, "result": result})
}

func metricAttrs(m metricdata.Metrics) []string {
	var sets []attribute.Set
	switch d := m.Data.(type) {
	case metricdata.Sum[int64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Sum[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Histogram[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	}
	var out []string
	for _, s := range sets {
		out = append(out, attrs(s.ToSlice())...)
	}
	return out
}
