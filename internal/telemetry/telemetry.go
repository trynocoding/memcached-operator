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
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	// InstrumentationName identifies the code that creates the telemetry.
	InstrumentationName = "github.com/example/memcached-operator"
	defaultServiceName  = "memcached-operator"
)

// Config controls the SDK setup. Exporters intentionally default to none so
// that an unavailable observability backend cannot prevent the operator from
// starting or reconciling resources.
type Config struct {
	ServiceName    string
	ServiceVersion string
	TraceExporter  string
	MetricExporter string
}

// ConfigFromEnvironment reads the project-specific defaults while keeping the
// standard OpenTelemetry exporter selection variables familiar to users.
func ConfigFromEnvironment() Config {
	return Config{
		ServiceName:    envOrDefault("OTEL_SERVICE_NAME", defaultServiceName),
		ServiceVersion: os.Getenv("OTEL_SERVICE_VERSION"),
		TraceExporter:  strings.ToLower(envOrDefault("OTEL_TRACES_EXPORTER", "none")),
		MetricExporter: strings.ToLower(envOrDefault("OTEL_METRICS_EXPORTER", "none")),
	}
}

// Setup installs the configured global providers and returns a shutdown
// function that flushes pending telemetry. The function is deliberately
// fail-open at runtime: exporter initialization errors are returned to the
// caller, while a collector becoming unavailable later only affects export.
func Setup(ctx context.Context, cfg Config) (func(context.Context) error, error) {
	if cfg.ServiceName == "" {
		cfg.ServiceName = defaultServiceName
	}
	if cfg.TraceExporter == "" {
		cfg.TraceExporter = "none"
	}
	if cfg.MetricExporter == "" {
		cfg.MetricExporter = "none"
	}
	if err := validateExporterProtocol(cfg); err != nil {
		return nil, err
	}

	res, err := newResource(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create OpenTelemetry resource: %w", err)
	}

	var shutdowns []func(context.Context) error

	if cfg.TraceExporter != "none" {
		exporter, err := newTraceExporter(ctx, cfg.TraceExporter)
		if err != nil {
			return nil, err
		}
		provider := sdktrace.NewTracerProvider(
			sdktrace.WithResource(res),
			sdktrace.WithBatcher(exporter),
		)
		otel.SetTracerProvider(provider)
		shutdowns = append(shutdowns, provider.Shutdown)
	}

	if cfg.MetricExporter != "none" {
		exporter, err := newMetricExporter(ctx, cfg.MetricExporter)
		if err != nil {
			return nil, err
		}
		reader := sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithInterval(10*time.Second))
		provider := sdkmetric.NewMeterProvider(
			sdkmetric.WithResource(res),
			sdkmetric.WithReader(reader),
		)
		otel.SetMeterProvider(provider)
		shutdowns = append(shutdowns, provider.Shutdown)
	}

	return func(shutdownCtx context.Context) error {
		var errs []error
		for i := len(shutdowns) - 1; i >= 0; i-- {
			if err := shutdowns[i](shutdownCtx); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}, nil
}

func validateExporterProtocol(cfg Config) error {
	if cfg.TraceExporter != "otlp" && cfg.MetricExporter != "otlp" {
		return nil
	}
	protocol := strings.ToLower(envOrDefault("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc"))
	if protocol != "grpc" {
		return fmt.Errorf("unsupported OTEL_EXPORTER_OTLP_PROTOCOL %q; this project currently uses grpc exporters", protocol)
	}
	return nil
}

func newResource(ctx context.Context, cfg Config) (*resource.Resource, error) {
	attrs := []attribute.KeyValue{
		attribute.String("service.name", cfg.ServiceName),
	}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", cfg.ServiceVersion))
	}

	return resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithAttributes(attrs...),
		resource.WithTelemetrySDK(),
		resource.WithProcess(),
		resource.WithOS(),
	)
}

func newTraceExporter(ctx context.Context, name string) (sdktrace.SpanExporter, error) {
	switch name {
	case "otlp":
		return otlptracegrpc.New(ctx)
	case "console":
		return stdouttrace.New(stdouttrace.WithPrettyPrint())
	default:
		return nil, fmt.Errorf("unsupported OTEL_TRACES_EXPORTER %q; use none, otlp, or console", name)
	}
}

func newMetricExporter(ctx context.Context, name string) (sdkmetric.Exporter, error) {
	switch name {
	case "otlp":
		return otlpmetricgrpc.New(ctx)
	case "console":
		return stdoutmetric.New(stdoutmetric.WithPrettyPrint())
	default:
		return nil, fmt.Errorf("unsupported OTEL_METRICS_EXPORTER %q; use none, otlp, or console", name)
	}
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// Telemetry contains the application-level instruments used by the
// controller. It accepts providers explicitly so tests can use an in-memory
// recorder without changing global OpenTelemetry state.
type Telemetry struct {
	tracer            trace.Tracer
	reconcileOutcomes metric.Int64Counter
	deploymentActions metric.Int64Counter
	statusUpdates     metric.Int64Counter
	reconcileDuration metric.Float64Histogram
}

// ReconcileObservation is the application-facing view of one reconciliation.
// It keeps OpenTelemetry details out of the controller's business branches.
type ReconcileObservation interface {
	SetRequestedReplicas(size int32)
	MemcachedNotFound()
	DeploymentCreated()
	DeploymentScaled(size int32)
	StatusNodesUpdated(count int)
	End(error)
}

// ReconcileObserver starts observations for controller reconciles. Controllers
// depend on this small contract instead of the OpenTelemetry SDK directly.
type ReconcileObserver interface {
	StartReconcile(context.Context, string, string) (context.Context, ReconcileObservation)
}

type reconcileObservation struct {
	telemetry *Telemetry
	ctx       context.Context
	span      trace.Span
	start     time.Time
	outcome   string
	ended     bool
}

var _ ReconcileObserver = (*Telemetry)(nil)

func New(tracer trace.Tracer, meter metric.Meter) *Telemetry {
	if tracer == nil {
		tracer = otel.Tracer(InstrumentationName)
	}
	if meter == nil {
		meter = otel.Meter(InstrumentationName)
	}

	reconcileOutcomes, _ := meter.Int64Counter(
		"memcached.operator.reconcile.outcomes",
		metric.WithDescription("Number of Memcached reconciliation outcomes."),
	)
	deploymentActions, _ := meter.Int64Counter(
		"memcached.operator.deployment.actions",
		metric.WithDescription("Number of Deployment actions taken by the controller."),
	)
	statusUpdates, _ := meter.Int64Counter(
		"memcached.operator.status.updates",
		metric.WithDescription("Number of Memcached status updates."),
	)
	reconcileDuration, _ := meter.Float64Histogram(
		"memcached.operator.reconcile.duration",
		metric.WithDescription("Duration of Memcached reconciliation in seconds."),
		metric.WithUnit("s"),
	)

	return &Telemetry{
		tracer:            tracer,
		reconcileOutcomes: reconcileOutcomes,
		deploymentActions: deploymentActions,
		statusUpdates:     statusUpdates,
		reconcileDuration: reconcileDuration,
	}
}

func (t *Telemetry) StartReconcile(ctx context.Context, namespace, name string) (context.Context, ReconcileObservation) {
	ctx, span := t.tracer.Start(ctx, "memcached.reconcile")
	span.SetAttributes(
		attribute.String("operator.controller", "memcached"),
		attribute.String("k8s.namespace.name", namespace),
		attribute.String("k8s.resource.name", name),
	)
	return ctx, &reconcileObservation{
		telemetry: t,
		ctx:       ctx,
		span:      span,
		start:     time.Now(),
		outcome:   "success",
	}
}

func (o *reconcileObservation) SetRequestedReplicas(size int32) {
	o.span.SetAttributes(attribute.Int("memcached.requested.replicas", int(size)))
}

func (o *reconcileObservation) MemcachedNotFound() {
	o.outcome = "not_found"
	o.span.AddEvent("memcached.not_found")
}

func (o *reconcileObservation) DeploymentCreated() {
	o.telemetry.RecordDeploymentAction(o.ctx, "created")
	o.span.AddEvent("deployment.created")
}

func (o *reconcileObservation) DeploymentScaled(size int32) {
	o.telemetry.RecordDeploymentAction(o.ctx, "scaled")
	o.span.AddEvent("deployment.scaled", trace.WithAttributes(
		attribute.Int("memcached.requested.replicas", int(size)),
	))
}

func (o *reconcileObservation) StatusNodesUpdated(count int) {
	o.telemetry.RecordStatusUpdate(o.ctx)
	o.span.AddEvent("status.nodes_updated", trace.WithAttributes(
		attribute.Int("memcached.status.nodes_count", count),
	))
}

func (o *reconcileObservation) End(err error) {
	if o.ended {
		return
	}
	o.ended = true
	if err != nil {
		o.outcome = "error"
		o.span.RecordError(err)
		o.span.SetStatus(codes.Error, err.Error())
	}
	o.telemetry.RecordReconcile(o.ctx, o.outcome, time.Since(o.start))
	o.span.End()
}

func (t *Telemetry) RecordReconcile(ctx context.Context, outcome string, duration time.Duration) {
	attrs := metric.WithAttributes(attribute.String("result", outcome))
	t.reconcileOutcomes.Add(ctx, 1, attrs)
	t.reconcileDuration.Record(ctx, duration.Seconds(), attrs)
}

func (t *Telemetry) RecordDeploymentAction(ctx context.Context, action string) {
	t.deploymentActions.Add(ctx, 1, metric.WithAttributes(attribute.String("action", action)))
}

func (t *Telemetry) RecordStatusUpdate(ctx context.Context) {
	t.statusUpdates.Add(ctx, 1)
}
