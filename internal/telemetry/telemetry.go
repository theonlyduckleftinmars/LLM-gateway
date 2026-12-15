// Package telemetry records OpenTelemetry traces and metrics. It only accepts
// bounded labels (feature, target, outcome, result, direction, verdict); no API
// here can carry prompt or answer text, URLs or headers.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const (
	scope       = "llm-gateway"
	serviceName = "llm-gateway"
	endpointEnv = "OTEL_EXPORTER_OTLP_ENDPOINT"
)

// Telemetry holds the tracer and the gateway metric instruments.
type Telemetry struct {
	Tracer   trace.Tracer
	requests metric.Int64Counter
	attempts metric.Int64Counter
	duration metric.Float64Histogram
	tokens   metric.Int64Counter
	cost     metric.Float64Counter
	verdicts metric.Int64Counter
	shutdown func(context.Context) error
}

// New builds a Telemetry from the given providers. shutdown may be nil.
func New(tp trace.TracerProvider, mp metric.MeterProvider, shutdown func(context.Context) error) (*Telemetry, error) {
	m := mp.Meter(scope)
	t := &Telemetry{Tracer: tp.Tracer(scope), shutdown: shutdown}
	var errs []error
	mk := func(c metric.Int64Counter, err error) metric.Int64Counter {
		errs = append(errs, err)
		return c
	}
	t.requests = mk(m.Int64Counter("gateway.requests"))
	t.attempts = mk(m.Int64Counter("gateway.attempts"))
	t.tokens = mk(m.Int64Counter("gateway.tokens"))
	t.verdicts = mk(m.Int64Counter("gateway.verdicts"))
	var err error
	t.duration, err = m.Float64Histogram("gateway.attempt.duration", metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60))
	errs = append(errs, err)
	t.cost, err = m.Float64Counter("gateway.cost.usd")
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("telemetry: create instruments: %w", err)
	}
	return t, nil
}

// Setup uses OTLP/HTTP exporters (configured by the standard OTEL_EXPORTER_OTLP_*
// variables, read by the exporters themselves) when OTEL_EXPORTER_OTLP_ENDPOINT
// is non-empty, else no-op providers. The endpoint and headers are never logged or returned.
func Setup(ctx context.Context, getenv func(string) string) (*Telemetry, error) {
	if getenv(endpointEnv) == "" {
		return New(tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider(), nil)
	}
	// SDK errors embed the endpoint URL and the collector's response body; log a fixed code only.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {
		slog.Error("telemetry_export_failed")
	}))
	res := resource.NewSchemaless(semconv.ServiceName(serviceName))
	te, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, errors.New("telemetry: create trace exporter")
	}
	me, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, errors.New("telemetry: create metric exporter")
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(te), sdktrace.WithResource(res))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me)), sdkmetric.WithResource(res))
	shutdown := func(ctx context.Context) error {
		if errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx)) != nil {
			return errors.New("telemetry_shutdown_failed")
		}
		return nil
	}
	t, err := New(tp, mp, shutdown)
	if err != nil {
		_ = shutdown(ctx)
		return nil, err
	}
	return t, nil
}

// Shutdown flushes and stops the exporters; a no-op for no-op setups.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t.shutdown == nil {
		return nil
	}
	return t.shutdown(ctx)
}

// Request counts one finished request.
func (t *Telemetry) Request(ctx context.Context, feature, outcome string) {
	t.requests.Add(ctx, 1, metric.WithAttributes(
		attribute.String("feature", feature), attribute.String("outcome", outcome)))
}

// AttemptRecord describes one provider attempt. It carries no text.
type AttemptRecord struct {
	Feature, Target, Result string
	Seconds                 float64
	TokensIn, TokensOut     int
	CostMicros              int64
}

// Attempt records an attempt; tokens and cost only when above zero.
func (t *Telemetry) Attempt(ctx context.Context, r AttemptRecord) {
	target := attribute.String("target", r.Target)
	t.attempts.Add(ctx, 1, metric.WithAttributes(
		attribute.String("feature", r.Feature), target, attribute.String("result", r.Result)))
	if !strings.HasPrefix(r.Result, "skipped_") { // a skip made no call, so it has no latency
		t.duration.Record(ctx, r.Seconds, metric.WithAttributes(target))
	}
	if r.TokensIn > 0 {
		t.tokens.Add(ctx, int64(r.TokensIn), metric.WithAttributes(target, attribute.String("direction", "in")))
	}
	if r.TokensOut > 0 {
		t.tokens.Add(ctx, int64(r.TokensOut), metric.WithAttributes(target, attribute.String("direction", "out")))
	}
	if r.CostMicros > 0 {
		t.cost.Add(ctx, float64(r.CostMicros)/1e6, metric.WithAttributes(
			attribute.String("feature", r.Feature), target))
	}
}

// Verdict counts a judge verdict.
func (t *Telemetry) Verdict(ctx context.Context, feature, target, verdict string) {
	t.verdicts.Add(ctx, 1, metric.WithAttributes(
		attribute.String("feature", feature), attribute.String("target", target), attribute.String("verdict", verdict)))
}
