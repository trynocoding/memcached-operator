/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package telemetry

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestTelemetryCreatesReconcileSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	telemetry := New(provider.Tracer(InstrumentationName), noop.NewMeterProvider().Meter(InstrumentationName))

	ctx, observation := telemetry.StartReconcile(context.Background(), "default", "cache-a")
	if err := telemetry.observe(ctx, "memcached.list_pods", nil, func(context.Context) error {
		return nil
	}); err != nil {
		t.Fatalf("observe operation: %v", err)
	}
	observation.End(nil)

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("expected 2 spans, got %d", len(spans))
	}
	if spans[1].Name() != "memcached.reconcile" {
		t.Fatalf("expected root span, got %q", spans[1].Name())
	}
	if spans[0].Name() != "memcached.list_pods" {
		t.Fatalf("expected child span, got %q", spans[0].Name())
	}
	if spans[1].SpanContext().TraceID() != spans[0].SpanContext().TraceID() {
		t.Fatal("expected child and root spans to share a trace ID")
	}
}

func TestSetupRejectsUnknownExporter(t *testing.T) {
	_, err := Setup(context.Background(), Config{
		ServiceName:   defaultServiceName,
		TraceExporter: "invalid",
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported OTEL_TRACES_EXPORTER") {
		t.Fatalf("expected unknown exporter error, got %v", err)
	}
}

func TestSetupWithConsoleExporters(t *testing.T) {
	shutdown, err := Setup(context.Background(), Config{
		ServiceName:    defaultServiceName,
		TraceExporter:  "console",
		MetricExporter: "console",
	})
	if err != nil {
		t.Fatalf("setup console exporters: %v", err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown console exporters: %v", err)
	}
}

func TestSetupRejectsUnsupportedOTLPProtocol(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	_, err := Setup(context.Background(), Config{
		ServiceName:   defaultServiceName,
		TraceExporter: "otlp",
	})
	if err == nil || !strings.Contains(err.Error(), "currently uses grpc exporters") {
		t.Fatalf("expected unsupported protocol error, got %v", err)
	}
}
