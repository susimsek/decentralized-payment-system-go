package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestConfiguredSampler(t *testing.T) {
	for _, tc := range []struct {
		name, argument, want string
		valid                bool
	}{
		{"always_on", "1", "AlwaysOnSampler", true},
		{"always_off", "0", "AlwaysOffSampler", true},
		{"traceidratio", "0.5", "TraceIDRatioBased", true},
		{"parentbased_always_on", "1", "ParentBased", true},
		{"parentbased_always_off", "0", "ParentBased", true},
		{"parentbased_traceidratio", "1.0", "ParentBased", true},
		{"", "", "ParentBased", true},
		{"unsupported", "0.5", "", false},
		{"always_on", "1.1", "", false},
		{"always_on", "bad", "", false},
	} {
		t.Run(tc.name+"/"+tc.argument, func(t *testing.T) {
			t.Setenv("OTEL_TRACES_SAMPLER", tc.name)
			t.Setenv("OTEL_TRACES_SAMPLER_ARG", tc.argument)
			sampler, err := configuredSampler()
			if tc.valid && err != nil {
				t.Fatalf("configuredSampler() error = %v", err)
			}
			if !tc.valid && err == nil {
				t.Fatal("configuredSampler() accepted invalid settings")
			}
			if tc.valid && !strings.Contains(sampler.Description(), tc.want) {
				t.Fatalf("sampler description = %q, want %q", sampler.Description(), tc.want)
			}
		})
	}
}

func TestStartRejectsInvalidSamplerBeforeInstallingProviders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_TRACES_SAMPLER", "unsupported")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.5")
	if _, err := Start(context.Background()); err == nil || !strings.Contains(err.Error(), "unsupported OTEL_TRACES_SAMPLER") {
		t.Fatalf("Start() error = %v", err)
	}
}

func TestStartRejectsInvalidResourceAttributes(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "invalid")
	if _, err := Start(context.Background()); err == nil || !strings.Contains(err.Error(), "resource") {
		t.Fatalf("Start() error = %v, want invalid resource attributes", err)
	}
}

func TestStartUsesDefaultTelemetrySettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", server.URL)
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "1")
	shutdown, err := Start(context.Background())
	if err != nil {
		t.Fatalf("Start() with defaults: %v", err)
	}
	if got := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); got != "http://127.0.0.1:4318" {
		t.Fatalf("default OTLP endpoint = %q", got)
	}
	if got := os.Getenv("OTEL_METRIC_EXPORT_INTERVAL"); got != "5000" {
		t.Fatalf("default metric export interval = %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown telemetry: %v", err)
	}
}

func TestStartRegistersTelemetryAndShutdownRestoresLoggers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "60000")
	t.Setenv("OTEL_SERVICE_NAME", "payment-test")
	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "1.0")
	previousLogger, previousOutput := slog.Default(), log.Writer()
	shutdown, err := Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	RecordApplicationStartedTime(10 * time.Millisecond)
	RecordApplicationReadyTime(20 * time.Millisecond)
	RecordPaymentTransition("pending", "submitted")
	RecordReconciliation(context.Background(), "confirmed", 5*time.Millisecond)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown telemetry: %v", err)
	}
	if slog.Default() != previousLogger || log.Writer() != previousOutput {
		t.Fatal("shutdown did not restore process loggers")
	}
}

type failingHandler struct{}

func (failingHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (failingHandler) Handle(context.Context, slog.Record) error { return errors.New("handler failed") }
func (failingHandler) WithAttrs([]slog.Attr) slog.Handler        { return failingHandler{} }
func (failingHandler) WithGroup(string) slog.Handler             { return failingHandler{} }

func TestLogHandlerForwardsRecordsAndCombinesErrors(t *testing.T) {
	var localOutput, otelOutput bytes.Buffer
	local := slog.NewTextHandler(&localOutput, &slog.HandlerOptions{Level: slog.LevelInfo})
	remote := slog.NewTextHandler(&otelOutput, &slog.HandlerOptions{Level: slog.LevelInfo})
	handler := logHandler{local: local, otel: remote}
	if !handler.Enabled(context.Background(), slog.LevelInfo) || handler.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("Enabled() did not combine child handler levels")
	}
	if err := handler.WithAttrs([]slog.Attr{slog.String("service", "payment")}).WithGroup("request").Handle(context.Background(), slog.NewRecord(time.Now(), slog.LevelInfo, "record", 0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(localOutput.String(), "record") || !strings.Contains(otelOutput.String(), "record") {
		t.Fatalf("forwarded log output local=%q remote=%q", localOutput.String(), otelOutput.String())
	}
	if err := (logHandler{local: failingHandler{}, otel: failingHandler{}}).Handle(context.Background(), slog.Record{}); err == nil || !strings.Contains(err.Error(), "handler failed") {
		t.Fatalf("combined handler error = %v", err)
	}
	if (logHandler{local: local, otel: failingHandler{}}).Enabled(context.Background(), slog.LevelInfo) == false {
		t.Fatal("Enabled() ignored an enabled child handler")
	}
}
