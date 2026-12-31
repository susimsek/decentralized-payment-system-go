package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	otelruntime "go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

var (
	applicationStartedTimeMs atomic.Int64
	applicationReadyTimeMs   atomic.Int64
	transitions              metric.Int64Counter
	reconciliations          metric.Int64Counter
	checkpointIssues         metric.Int64Counter
	reconciliationDuration   metric.Float64Histogram
)

// Start configures OTLP trace, metric, and log exporters for the API process.
func Start(ctx context.Context) (func(context.Context) error, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		if err := os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318"); err != nil {
			return nil, err
		}
	}
	if os.Getenv("OTEL_METRIC_EXPORT_INTERVAL") == "" {
		if err := os.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "5000"); err != nil {
			return nil, err
		}
	}
	serviceName := os.Getenv("OTEL_SERVICE_NAME")
	if serviceName == "" {
		serviceName = "decentralized-payment-api"
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", serviceName)),
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		return nil, fmt.Errorf("create telemetry resource: %w", err)
	}
	traces, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("create trace exporter: %w", err)
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		_ = traces.Shutdown(ctx)
		return nil, fmt.Errorf("create metric exporter: %w", err)
	}
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		_ = traces.Shutdown(ctx)
		_ = metrics.Shutdown(ctx)
		return nil, fmt.Errorf("create log exporter: %w", err)
	}
	sampler, err := configuredSampler()
	if err != nil {
		_ = traces.Shutdown(ctx)
		_ = metrics.Shutdown(ctx)
		_ = logs.Shutdown(ctx)
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(traces), sdktrace.WithResource(res), sdktrace.WithSampler(sampler))
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics, sdkmetric.WithProducer(otelruntime.NewProducer()))),
		sdkmetric.WithResource(res),
	)
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(logs)), sdklog.WithResource(res))
	applicationStartedTimeMs.Store(0)
	applicationReadyTimeMs.Store(0)
	if err := registerMetrics(mp); err != nil {
		_ = tp.Shutdown(ctx)
		_ = mp.Shutdown(ctx)
		_ = lp.Shutdown(ctx)
		return nil, fmt.Errorf("register application metrics: %w", err)
	}
	previousLogger, previousOutput := slog.Default(), log.Writer()
	shutdown := func(ctx context.Context) error {
		slog.SetDefault(previousLogger)
		log.SetOutput(previousOutput)
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
	}
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	// Exporter failures go directly to stderr to avoid recursive telemetry.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { _, _ = fmt.Fprintln(os.Stderr, "OpenTelemetry:", err) }))
	if err := otelruntime.Start(otelruntime.WithMeterProvider(mp)); err != nil {
		_ = shutdown(ctx)
		return nil, fmt.Errorf("start runtime metrics: %w", err)
	}
	otelHandler := otelslog.NewHandler("decentralized-payment-system-go", otelslog.WithLoggerProvider(lp))
	slog.SetDefault(slog.New(logHandler{local: slog.NewJSONHandler(os.Stderr, nil), otel: otelHandler}))
	bridge := slog.NewLogLogger(otelHandler, slog.LevelInfo)
	log.SetOutput(io.MultiWriter(os.Stderr, bridge.Writer()))
	return shutdown, nil
}

func configuredSampler() (sdktrace.Sampler, error) {
	name := os.Getenv("OTEL_TRACES_SAMPLER")
	if name == "" {
		name = "parentbased_traceidratio"
	}
	argument := os.Getenv("OTEL_TRACES_SAMPLER_ARG")
	if argument == "" {
		argument = "1.0"
	}
	ratio, err := strconv.ParseFloat(argument, 64)
	if err != nil || ratio < 0 || ratio > 1 {
		return nil, fmt.Errorf("OTEL_TRACES_SAMPLER_ARG must be between 0 and 1")
	}
	switch name {
	case "always_on":
		return sdktrace.AlwaysSample(), nil
	case "always_off":
		return sdktrace.NeverSample(), nil
	case "traceidratio":
		return sdktrace.TraceIDRatioBased(ratio), nil
	case "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), nil
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample()), nil
	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio)), nil
	default:
		return nil, fmt.Errorf("unsupported OTEL_TRACES_SAMPLER %q", name)
	}
}

func RecordApplicationStartedTime(duration time.Duration) {
	applicationStartedTimeMs.Store(duration.Milliseconds())
}

func RecordApplicationReadyTime(duration time.Duration) {
	applicationReadyTimeMs.Store(duration.Milliseconds())
}

// RecordPaymentTransition accepts only bounded state names; payment identifiers and addresses are excluded.
func RecordPaymentTransition(from, to string) {
	if transitions != nil {
		transitions.Add(context.Background(), 1, metric.WithAttributes(
			attribute.String("from_status", from), attribute.String("to_status", to),
		))
	}
}

// RecordReconciliation records bounded outcome and elapsed-time measurements.
func RecordReconciliation(ctx context.Context, outcome string, duration time.Duration) {
	attrs := metric.WithAttributes(attribute.String("outcome", outcome))
	if reconciliations != nil {
		reconciliations.Add(ctx, 1, attrs)
	}
	if reconciliationDuration != nil {
		reconciliationDuration.Record(ctx, duration.Seconds(), attrs)
	}
}

func RecordCheckpointIssue(ctx context.Context, outcome string) {
	if checkpointIssues != nil {
		checkpointIssues.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
	}
}

func registerMetrics(provider *sdkmetric.MeterProvider) error {
	meter := provider.Meter("github.com/susimsek/decentralized-payment-system-go/internal/telemetry")
	started, err := meter.Int64ObservableGauge("application.started.time", metric.WithDescription("Time taken to start the application."), metric.WithUnit("ms"))
	if err != nil {
		return err
	}
	ready, err := meter.Int64ObservableGauge("application.ready.time", metric.WithDescription("Time taken for the application to be ready."), metric.WithUnit("ms"))
	if err != nil {
		return err
	}
	if _, err := meter.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		if value := applicationStartedTimeMs.Load(); value > 0 {
			observer.ObserveInt64(started, value)
		}
		if value := applicationReadyTimeMs.Load(); value > 0 {
			observer.ObserveInt64(ready, value)
		}
		return nil
	}, started, ready); err != nil {
		return err
	}
	transitions, err = meter.Int64Counter("payment_state_transitions", metric.WithDescription("Payment state transitions by bounded status pair."))
	if err != nil {
		return err
	}
	reconciliations, err = meter.Int64Counter("payment_reconciliations", metric.WithDescription("Payment chain reconciliation outcomes."))
	if err != nil {
		return err
	}
	checkpointIssues, err = meter.Int64Counter("payment_checkpoint_issues", metric.WithDescription("Finalized checkpoint verification failures."))
	if err != nil {
		return err
	}
	reconciliationDuration, err = meter.Float64Histogram("payment_reconciliation_duration", metric.WithDescription("Duration of payment chain reconciliation."), metric.WithUnit("s"))
	return err
}
