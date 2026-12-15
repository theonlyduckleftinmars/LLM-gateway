package telemetry

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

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

func sumInt(t *testing.T, m metricdata.Metrics, kv map[string]string) int64 {
	t.Helper()
	for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
		if match(dp.Attributes.ToSlice(), kv) {
			return dp.Value
		}
	}
	t.Fatalf("%s: no datapoint %v", m.Name, kv)
	return 0
}

func TestRecordsMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	tel, err := New(tp, mp, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tel.Request(ctx, "explain", "answered")
	tel.Attempt(ctx, AttemptRecord{Feature: "explain", Target: "haiku", Result: "ok", Seconds: 0.8, TokensIn: 500, TokensOut: 120, CostMicros: 110})
	tel.Attempt(ctx, AttemptRecord{Feature: "explain", Target: "haiku", Result: "timeout"})
	tel.Verdict(ctx, "explain", "haiku", "move")

	ms := collect(t, reader)
	if got := sumInt(t, ms["gateway.requests"], map[string]string{"feature": "explain", "outcome": "answered"}); got != 1 {
		t.Errorf("requests = %d", got)
	}
	if got := sumInt(t, ms["gateway.attempts"], map[string]string{"feature": "explain", "target": "haiku", "result": "ok"}); got != 1 {
		t.Errorf("attempts = %d", got)
	}
	if got := sumInt(t, ms["gateway.tokens"], map[string]string{"target": "haiku", "direction": "in"}); got != 500 {
		t.Errorf("tokens in = %d", got)
	}
	if got := sumInt(t, ms["gateway.tokens"], map[string]string{"target": "haiku", "direction": "out"}); got != 120 {
		t.Errorf("tokens out = %d", got)
	}
	cost := ms["gateway.cost.usd"].Data.(metricdata.Sum[float64])
	if len(cost.DataPoints) != 1 || cost.DataPoints[0].Value != 0.00011 || !cost.IsMonotonic {
		t.Errorf("cost = %+v", cost)
	}
	h := ms["gateway.attempt.duration"]
	if h.Unit != "s" {
		t.Errorf("unit = %q", h.Unit)
	}
	hd := h.Data.(metricdata.Histogram[float64])
	if len(hd.DataPoints) != 1 || hd.DataPoints[0].Count != 2 {
		t.Errorf("histogram = %+v", hd)
	}
	if got := sumInt(t, ms["gateway.verdicts"], map[string]string{"feature": "explain", "target": "haiku", "verdict": "move"}); got != 1 {
		t.Errorf("verdicts = %d", got)
	}
	if tel.Tracer == nil {
		t.Error("nil tracer")
	}
}

func TestSetupWithoutEndpointIsNoop(t *testing.T) {
	tel, err := Setup(context.Background(), func(string) string { return "" })
	if err != nil || tel == nil {
		t.Fatalf("Setup = %v, %v", tel, err)
	}
	tel.Request(context.Background(), "explain", "answered")
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSetupWithEndpointBuildsExportersAndShutsDown(t *testing.T) {
	env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:1"}
	tel, err := Setup(context.Background(), func(k string) string { return env[k] })
	if err != nil || tel == nil {
		t.Fatalf("Setup = %v, %v", tel, err)
	}
	_ = tel.Shutdown(context.Background()) // export to a dead port may error; only construction matters
}

func match(attrs []attribute.KeyValue, kv map[string]string) bool {
	if len(attrs) != len(kv) {
		return false
	}
	for _, a := range attrs {
		if kv[string(a.Key)] != a.Value.AsString() {
			return false
		}
	}
	return true
}
