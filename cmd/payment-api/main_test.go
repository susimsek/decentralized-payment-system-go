package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/config"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type startupChain struct {
	readyErr error
	closed   bool
}

func (*startupChain) VerifyTransfer(context.Context, string, string, string, string) error {
	return nil
}

func (*startupChain) Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error) {
	return entity.PaymentSubmitted, "", "", &checkpoint.State{Initialized: true}, nil
}

func (c *startupChain) Ready(context.Context) error { return c.readyErr }
func (c *startupChain) Close()                      { c.closed = true }

func TestMainExitsWithFailureWhenConfigurationIsInvalid(t *testing.T) {
	if os.Getenv("PAYMENT_MAIN_HELPER") == "1" {
		t.Setenv("DATABASE_URL", "")
		main()
		return
	}
	command := exec.Command(os.Args[0], "-test.run=^TestMainExitsWithFailureWhenConfigurationIsInvalid$") // #nosec G204 G702 -- executes this test binary only
	command.Env = append(os.Environ(), "PAYMENT_MAIN_HELPER=1")
	err := command.Run()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 1 {
		t.Fatalf("main process error = %v, want exit code 1", err)
	}
}

func TestRunReturnsConfigurationErrorBeforeOpeningDependencies(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	if err := run(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Fatalf("run() error = %v, want missing database configuration", err)
	}
}

func TestRunWithReportsStartupFailures(t *testing.T) {
	settings := startupSettings()
	for _, test := range []struct {
		name      string
		configure func(*startupDependencies)
		want      string
	}{
		{
			name: "telemetry",
			configure: func(deps *startupDependencies) {
				deps.startTelemetry = func(context.Context) (func(context.Context) error, error) {
					return nil, errors.New("telemetry unavailable")
				}
			},
			want: "start telemetry",
		},
		{
			name: "database initialization",
			configure: func(deps *startupDependencies) {
				deps.openDatabase = func(config.Settings) (*gorm.DB, *sql.DB, error) {
					return nil, nil, errors.New("database setup failed")
				}
			},
			want: "database setup failed",
		},
		{
			name: "database ping",
			configure: func(deps *startupDependencies) {
				setMockDB(deps, t, errors.New("ping failed"))
			},
			want: "connect to PostgreSQL",
		},
		{
			name: "chain dial",
			configure: func(deps *startupDependencies) {
				setMockDB(deps, t, nil)
				deps.dialChain = func(context.Context, config.Settings, *gorm.DB) (applicationChain, error) {
					return nil, errors.New("rpc unavailable")
				}
			},
			want: "rpc unavailable",
		},
		{
			name: "HTTP listener",
			configure: func(deps *startupDependencies) {
				setMockDB(deps, t, nil)
				deps.listen = func(*fiber.App, string) error { return errors.New("listen failed") }
			},
			want: "serve HTTP API",
		},
		{
			name: "HTTP shutdown",
			configure: func(deps *startupDependencies) {
				setMockDB(deps, t, nil)
				var cancel context.CancelFunc
				deps.signalContext = func(parent context.Context) (context.Context, func()) {
					ctx, stop := context.WithCancel(parent)
					cancel = stop
					return ctx, stop
				}
				deps.listen = func(*fiber.App, string) error {
					cancel()
					return http.ErrServerClosed
				}
				deps.shutdown = func(*fiber.App, context.Context) error { return errors.New("shutdown failed") }
			},
			want: "shut down HTTP API",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			deps, restoreLogger := testDependencies(t, settings)
			defer restoreLogger()
			test.configure(&deps)
			if err := runWith(deps); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("runWith() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRunWithShutsDownAfterCancellation(t *testing.T) {
	deps, restoreLogger := testDependencies(t, startupSettings())
	defer restoreLogger()
	chainClient := &startupChain{}
	deps.dialChain = func(context.Context, config.Settings, *gorm.DB) (applicationChain, error) { return chainClient, nil }
	var cancel context.CancelFunc
	deps.signalContext = func(parent context.Context) (context.Context, func()) {
		ctx, stop := context.WithCancel(parent)
		cancel = stop
		return ctx, stop
	}
	shutdownCalled := false
	deps.listen = func(*fiber.App, string) error {
		cancel()
		return http.ErrServerClosed
	}
	deps.shutdown = func(*fiber.App, context.Context) error {
		shutdownCalled = true
		return nil
	}
	if err := runWith(deps); err != nil {
		t.Fatalf("runWith() error = %v", err)
	}
	if !shutdownCalled || !chainClient.closed {
		t.Fatalf("shutdownCalled=%t, chainClosed=%t", shutdownCalled, chainClient.closed)
	}
}

func TestOpenDatabaseCreatesLazyPoolWithoutConnecting(t *testing.T) {
	db, sqlDB, err := openDatabase(startupSettings())
	if err != nil {
		t.Fatalf("openDatabase() error = %v", err)
	}
	if db == nil || sqlDB == nil {
		t.Fatal("openDatabase() returned a nil database handle")
	}
	if got := sqlDB.Stats().MaxOpenConnections; got != startupSettings().DBMaxOpenConns {
		t.Fatalf("max open connections = %d", got)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close lazy database handle: %v", err)
	}
}

func startupSettings() config.Settings {
	return config.Settings{
		Port: "8080", DatabaseURL: "postgres://127.0.0.1:1/payment?sslmode=disable",
		EVMRPCURL: "http://127.0.0.1:8545", EVMChainID: 31337, Confirmations: 2,
		ReconcileInterval: time.Hour, RPCTimeout: time.Second, DBMaxOpenConns: 12,
		DBMaxIdleConns: 3, DBConnMaxLifetime: time.Minute, APIKey: strings.Repeat("k", 32),
	}
}

func testDependencies(t *testing.T, settings config.Settings) (startupDependencies, func()) {
	previousLogger, previousOutput := slog.Default(), log.Writer()
	deps := defaultStartupDependencies()
	deps.loadSettings = func() (config.Settings, error) { return settings, nil }
	deps.startTelemetry = func(context.Context) (func(context.Context) error, error) {
		return func(context.Context) error { return nil }, nil
	}
	setMockDB(&deps, t, nil)
	deps.dialChain = func(context.Context, config.Settings, *gorm.DB) (applicationChain, error) {
		return &startupChain{}, nil
	}
	deps.listen = func(*fiber.App, string) error { return http.ErrServerClosed }
	return deps, func() {
		slog.SetDefault(previousLogger)
		log.SetOutput(previousOutput)
	}
}

func setMockDB(deps *startupDependencies, t *testing.T, pingErr error) {
	deps.openDatabase = func(config.Settings) (*gorm.DB, *sql.DB, error) {
		db, sqlDB, mock := mockedDatabase(t)
		if pingErr != nil {
			mock.ExpectPing().WillReturnError(pingErr)
		} else {
			mock.ExpectPing()
		}
		return db, sqlDB, nil
	}
}

func mockedDatabase(t *testing.T) (*gorm.DB, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db, sqlDB, mock
}
