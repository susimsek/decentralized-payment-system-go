package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/config"
	"github.com/susimsek/decentralized-payment-system-go/internal/controller"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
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
		diagnostic.Log(context.Background(), slog.Default(), "application stopped", err)
		os.Exit(1)
	}
}

func run() error {
	return runWith(defaultStartupDependencies())
}

type applicationChain interface {
	service.Chain
	Ready(context.Context) error
	Close()
}

type startupDependencies struct {
	loadSettings   func() (config.Settings, error)
	startTelemetry func(context.Context) (func(context.Context) error, error)
	openDatabase   func(config.Settings) (*gorm.DB, *sql.DB, error)
	dialChain      func(context.Context, config.Settings, *gorm.DB) (applicationChain, error)
	signalContext  func(context.Context) (context.Context, func())
	listen         func(*fiber.App, string) error
	shutdown       func(*fiber.App, context.Context) error
}

func defaultStartupDependencies() startupDependencies {
	return startupDependencies{
		loadSettings: config.Load, startTelemetry: telemetry.Start, openDatabase: openDatabase,
		dialChain: func(ctx context.Context, settings config.Settings, db *gorm.DB) (applicationChain, error) {
			return chain.DialVerified(ctx, settings.EVMRPCURL, settings.EVMVerificationRPCURL, settings.EVMChainID, settings.RPCTimeout, repository.NewCheckpoint(db, settings.EVMChainID))
		},
		signalContext: func(parent context.Context) (context.Context, func()) {
			return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
		},
		listen:   func(app *fiber.App, address string) error { return app.Listen(address) },
		shutdown: func(app *fiber.App, ctx context.Context) error { return app.ShutdownWithContext(ctx) },
	}
}

func openDatabase(settings config.Settings) (*gorm.DB, *sql.DB, error) {
	sqlDB, err := otelsql.Open("pgx", settings.DatabaseURL, otelsql.WithAttributes(semconv.DBSystemNamePostgreSQL))
	if err != nil {
		return nil, nil, fmt.Errorf("open instrumented PostgreSQL connection: %w", err)
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent), TranslateError: true,
		DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("open GORM PostgreSQL connection: %w", err)
	}
	sqlDB.SetMaxOpenConns(settings.DBMaxOpenConns)
	sqlDB.SetMaxIdleConns(settings.DBMaxIdleConns)
	sqlDB.SetConnMaxLifetime(settings.DBConnMaxLifetime)
	return db, sqlDB, nil
}

func runWith(deps startupDependencies) error {
	started := time.Now()
	settings, err := deps.loadSettings()
	if err != nil {
		return diagnostic.Wrap("configuration", "load settings", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	shutdownTelemetry, err := deps.startTelemetry(context.Background())
	if err != nil {
		return diagnostic.Wrap("telemetry", "start telemetry", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(shutdownCtx); err != nil {
			diagnostic.Log(shutdownCtx, logger, "shut down telemetry failed", diagnostic.Wrap("telemetry", "shut down telemetry", err))
		}
	}()
	logger = slog.Default()
	telemetry.RecordApplicationStartedTime(time.Since(started))

	ctx, stop := deps.signalContext(context.Background())
	defer stop()

	db, sqlDB, err := deps.openDatabase(settings)
	if err != nil {
		return diagnostic.Wrap("postgresql", "open database", err)
	}
	defer func() { _ = sqlDB.Close() }()
	poolMetrics, err := otelsql.RegisterDBStatsMetrics(sqlDB)
	if err != nil {
		return diagnostic.Wrap("postgresql", "register database pool metrics", err)
	}
	defer func(registration metric.Registration) {
		if err := registration.Unregister(); err != nil {
			diagnostic.Log(context.Background(), logger, "unregister database metrics failed", diagnostic.Wrap("postgresql", "unregister database pool metrics", err))
		}
	}(poolMetrics)

	startupCtx, cancelStartup := context.WithTimeout(ctx, 5*time.Second)
	if err := sqlDB.PingContext(startupCtx); err != nil {
		cancelStartup()
		return diagnostic.Wrap("postgresql", "connect to PostgreSQL", err)
	}
	chainClient, err := deps.dialChain(startupCtx, settings, db)
	cancelStartup()
	if err != nil {
		return diagnostic.Wrap("evm_rpc", "connect to EVM RPC", err)
	}
	telemetry.RecordApplicationReadyTime(time.Since(started))
	defer chainClient.Close()
	checkpointDone := make(chan struct{})
	go func() {
		defer close(checkpointDone)
		worker.NewCheckpointMonitor(chainClient, 10*time.Minute, logger).Run(ctx)
	}()
	defer func() {
		stop()
		<-checkpointDone
	}()

	payments := service.NewPayments(repository.NewPayments(db), chainClient, settings.EVMChainID, settings.Confirmations)
	idempotencyService := service.NewIdempotency(repository.NewIdempotency(db))
	prunerDone := make(chan struct{})
	go func() {
		defer close(prunerDone)
		idempotencyService.RunPruner(ctx)
	}()
	defer func() {
		stop()
		<-prunerDone
	}()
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
	app := controller.NewServer(payments, settings.APIKey, ready, idempotencyService).Handler()
	listenErr := make(chan error, 1)
	go func() {
		if err := deps.listen(app, ":"+settings.Port); err != nil && !errors.Is(err, http.ErrServerClosed) {
			listenErr <- err
		}
	}()
	logger.Info("payment API started", "port", settings.Port, "chain_id", settings.EVMChainID)
	select {
	case <-ctx.Done():
	case err := <-listenErr:
		return diagnostic.Wrap("http", "serve HTTP API", err)
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelShutdown()
	if err := deps.shutdown(app, shutdownCtx); err != nil {
		return diagnostic.Wrap("http", "shut down HTTP API", err)
	}
	return nil
}
