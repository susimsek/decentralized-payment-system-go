package config

import (
	"strings"
	"testing"
	"time"
)

func setValidEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("PORT", "9090")
	t.Setenv("DATABASE_URL", "postgres://localhost/payment")
	t.Setenv("EVM_RPC_URL", "http://localhost:8545")
	t.Setenv("EVM_VERIFICATION_RPC_URL", "http://localhost:8546")
	t.Setenv("EVM_CHAIN_ID", "31337")
	t.Setenv("API_KEY", strings.Repeat("k", 32))
	for _, name := range []string{"EVM_CONFIRMATIONS", "RECONCILE_INTERVAL", "EVM_RPC_TIMEOUT", "DB_POOL_MAX_CONNS", "DB_POOL_MAX_IDLE_CONNS", "DB_CONN_MAX_LIFETIME"} {
		t.Setenv(name, "")
	}
}

func TestLoadUsesDefaultsAndParsesSettings(t *testing.T) {
	setValidEnvironment(t)
	settings, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Port != "9090" || settings.DatabaseURL != "postgres://localhost/payment" || settings.EVMRPCURL != "http://localhost:8545" {
		t.Fatalf("connection settings = %#v", settings)
	}
	if settings.EVMChainID != 31337 || settings.Confirmations != 2 || settings.ReconcileInterval != 5*time.Second || settings.RPCTimeout != 5*time.Second {
		t.Fatalf("chain settings = %#v", settings)
	}
	if settings.DBMaxOpenConns != 32 || settings.DBMaxIdleConns != 8 || settings.DBConnMaxLifetime != 30*time.Minute || settings.APIKey != strings.Repeat("k", 32) {
		t.Fatalf("runtime settings = %#v", settings)
	}
}

func TestLoadRejectsMissingRequiredValues(t *testing.T) {
	for _, tc := range []struct{ name, variable, want string }{
		{name: "database URL", variable: "DATABASE_URL", want: "DATABASE_URL is required"},
		{name: "RPC URL", variable: "EVM_RPC_URL", want: "EVM_RPC_URL is required"},
		{name: "verification RPC URL", variable: "EVM_VERIFICATION_RPC_URL", want: "EVM_VERIFICATION_RPC_URL must be set to a distinct endpoint"},
		{name: "chain ID", variable: "EVM_CHAIN_ID", want: "EVM_CHAIN_ID is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnvironment(t)
			t.Setenv(tc.variable, "")
			if _, err := Load(); err == nil || err.Error() != tc.want {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoadRejectsIdenticalRPCEndpoints(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("EVM_VERIFICATION_RPC_URL", "http://localhost:8545")
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted identical endpoints")
	}
}

func TestLoadRejectsInvalidRangesAndFormats(t *testing.T) {
	for _, tc := range []struct{ variable, value, want string }{
		{"EVM_CHAIN_ID", "0", "EVM_CHAIN_ID must be a positive integer"},
		{"EVM_CHAIN_ID", "bad", "EVM_CHAIN_ID must be a positive integer"},
		{"EVM_CONFIRMATIONS", "0", "EVM_CONFIRMATIONS must be a positive integer"},
		{"EVM_CONFIRMATIONS", "bad", "EVM_CONFIRMATIONS must be a positive integer"},
		{"RECONCILE_INTERVAL", "0s", "RECONCILE_INTERVAL must be a positive duration"},
		{"RECONCILE_INTERVAL", "bad", "RECONCILE_INTERVAL must be a positive duration"},
		{"EVM_RPC_TIMEOUT", "-1s", "EVM_RPC_TIMEOUT must be a positive duration"},
		{"EVM_RPC_TIMEOUT", "bad", "EVM_RPC_TIMEOUT must be a positive duration"},
		{"DB_POOL_MAX_CONNS", "0", "DB_POOL_MAX_CONNS must be a positive integer"},
		{"DB_POOL_MAX_CONNS", "bad", "DB_POOL_MAX_CONNS must be a positive integer"},
		{"DB_POOL_MAX_IDLE_CONNS", "0", "DB_POOL_MAX_IDLE_CONNS must be a positive integer"},
		{"DB_POOL_MAX_IDLE_CONNS", "bad", "DB_POOL_MAX_IDLE_CONNS must be a positive integer"},
		{"DB_CONN_MAX_LIFETIME", "0s", "DB_CONN_MAX_LIFETIME must be a positive duration"},
		{"DB_CONN_MAX_LIFETIME", "bad", "DB_CONN_MAX_LIFETIME must be a positive duration"},
		{"API_KEY", strings.Repeat("k", 31), "API_KEY must contain at least 32 characters"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			setValidEnvironment(t)
			t.Setenv(tc.variable, tc.value)
			if _, err := Load(); err == nil || err.Error() != tc.want {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("idle pool exceeds open pool", func(t *testing.T) {
		setValidEnvironment(t)
		t.Setenv("DB_POOL_MAX_CONNS", "4")
		t.Setenv("DB_POOL_MAX_IDLE_CONNS", "5")
		if _, err := Load(); err == nil || err.Error() != "DB_POOL_MAX_IDLE_CONNS must not exceed DB_POOL_MAX_CONNS" {
			t.Fatalf("Load() error = %v", err)
		}
	})
}

func TestHelpers(t *testing.T) {
	t.Setenv("TEST_VALUE", "configured")
	if got := value("TEST_VALUE", "fallback"); got != "configured" {
		t.Fatalf("value() = %q", got)
	}
	t.Setenv("TEST_VALUE", "")
	if got := value("TEST_VALUE", "fallback"); got != "fallback" {
		t.Fatalf("value() fallback = %q", got)
	}
	t.Setenv("TEST_INTEGER", "12")
	if got, err := positiveInt("TEST_INTEGER", 3); err != nil || got != 12 {
		t.Fatalf("positiveInt() = %d, %v", got, err)
	}
	t.Setenv("TEST_INTEGER", "")
	if got, err := positiveInt("TEST_INTEGER", 3); err != nil || got != 3 {
		t.Fatalf("positiveInt() fallback = %d, %v", got, err)
	}
	t.Setenv("TEST_UINT", "14")
	if got, err := positiveUint("TEST_UINT", 3); err != nil || got != 14 {
		t.Fatalf("positiveUint() = %d, %v", got, err)
	}
	t.Setenv("TEST_UINT", "")
	if got, err := positiveUint("TEST_UINT", 3); err != nil || got != 3 {
		t.Fatalf("positiveUint() fallback = %d, %v", got, err)
	}
}
