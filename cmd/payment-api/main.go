package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/config"
	"github.com/susimsek/decentralized-payment-system-go/internal/controller"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/telemetry"
	"github.com/susimsek/decentralized-payment-system-go/internal/worker"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func main() {
	if err := run(); err != nil {
		slog.Error("application stopped", "error_type", fmt.Sprintf("%T", err))
		os.Exit(1)
	}
}

func run() error {
	started := time.Now()
	settings, err := config.Load()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	shutdownTelemetry, err := telemetry.Start(context.Background())
	if err != nil {
		return fmt.Errorf("start telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(shutdownCtx); err != nil {
			logger.Error("shut down telemetry", "error_type", fmt.Sprintf("%T", err))
		}
	}()
	telemetry.RecordApplicationStartedTime(time.Since(started))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sqlDB, err := otelsql.Open("pgx", settings.DatabaseURL, otelsql.WithAttributes(semconv.DBSystemNamePostgreSQL))
	if err != nil {
		return fmt.Errorf("open instrumented PostgreSQL connection: %w", err)
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent), TranslateError: true,
		DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		return fmt.Errorf("open GORM PostgreSQL connection: %w", err)
	}
	sqlDB.SetMaxOpenConns(settings.DBMaxOpenConns)
	sqlDB.SetMaxIdleConns(settings.DBMaxIdleConns)
	sqlDB.SetConnMaxLifetime(settings.DBConnMaxLifetime)
	defer func() { _ = sqlDB.Close() }()
	poolMetrics, err := otelsql.RegisterDBStatsMetrics(sqlDB)
	if err != nil {
		return fmt.Errorf("register PostgreSQL pool metrics: %w", err)
	}
	defer func(registration metric.Registration) {
		if err := registration.Unregister(); err != nil {
			logger.Error("unregister PostgreSQL pool metrics", "error_type", fmt.Sprintf("%T", err))
		}
	}(poolMetrics)

	startupCtx, cancelStartup := context.WithTimeout(ctx, 5*time.Second)
	if err := sqlDB.PingContext(startupCtx); err != nil {
		cancelStartup()
		return fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	chainClient, err := chain.Dial(startupCtx, settings.EVMRPCURL, settings.EVMChainID, settings.RPCTimeout)
	cancelStartup()
	if err != nil {
		return err
	}
	telemetry.RecordApplicationReadyTime(time.Since(started))
	defer chainClient.Close()

	payments := service.NewPayments(repository.NewPayments(db), chainClient, settings.EVMChainID, settings.Confirmations)
	reconciler := worker.NewReconciler(payments, settings.ReconcileInterval, logger)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		reconciler.Run(ctx)
	}()
	defer func() {
		stop()
		<-workerDone
	}()

	ready := func(ctx context.Context) error {
		if err := sqlDB.PingContext(ctx); err != nil {
			return fmt.Errorf("PostgreSQL is not ready: %w", err)
		}
		if err := chainClient.Ready(ctx); err != nil {
			return fmt.Errorf("EVM RPC is not ready: %w", err)
		}
		return nil
	}
	app := controller.NewServer(payments, settings.APIKey, ready).Handler()
	listenErr := make(chan error, 1)
	go func() {
		if err := app.Listen(":" + settings.Port); err != nil && !errors.Is(err, http.ErrServerClosed) {
			listenErr <- err
		}
	}()
	logger.Info("payment API started", "port", settings.Port, "chain_id", settings.EVMChainID)
	select {
	case <-ctx.Done():
	case err := <-listenErr:
		return fmt.Errorf("serve HTTP API: %w", err)
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := app.ShutdownWithContext(shutdownCtx); err != nil {
		return fmt.Errorf("shut down HTTP API: %w", err)
	}
	return nil
}
