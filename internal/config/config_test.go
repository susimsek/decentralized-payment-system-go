package config

import (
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
	t.Setenv("PUBLIC_ORIGIN", "https://api.example")
	for _, name := range []string{"ADMIN_KEY_ID", "ADMIN_PUBLIC_KEY", "EVM_MODE", "EVM_LIVE_RPC_URL", "EVM_LIVE_VERIFICATION_RPC_URL", "EVM_LIVE_CHAIN_ID", "EVM_CONFIRMATIONS", "RECONCILE_INTERVAL", "PAYMENT_INTENT_TTL", "EVM_RPC_TIMEOUT", "DB_POOL_MAX_CONNS", "DB_POOL_MAX_IDLE_CONNS", "DB_CONN_MAX_LIFETIME", "RATE_LIMIT_TEST_PER_SECOND", "RATE_LIMIT_LIVE_PER_SECOND", "RATE_LIMIT_TEST_GLOBAL_PER_SECOND", "RATE_LIMIT_AUTH_FAILURES_PER_MINUTE"} {
		t.Setenv(name, "")
	}
	for _, prefix := range []string{"EVM_FORWARDER_", "EVM_LIVE_FORWARDER_"} {
		for _, name := range []string{"FACTORY", "IMPLEMENTATION", "FACTORY_CODE_HASH", "IMPLEMENTATION_CODE_HASH"} {
			t.Setenv(prefix+name, "")
		}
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
	if settings.EVMChainID != 31337 || settings.Confirmations != 2 || settings.ReconcileInterval != 5*time.Second || settings.PaymentIntentTTL != 30*time.Minute || settings.RPCTimeout != 5*time.Second {
		t.Fatalf("chain settings = %#v", settings)
	}
	if settings.RateTestPerSecond != 25 || settings.RateLivePerSecond != 100 || settings.RateTestGlobalPerSecond != 500 || settings.RateAuthFailuresPerMinute != 20 {
		t.Fatalf("rate limits = %#v", settings)
	}
	if settings.DBMaxOpenConns != 32 || settings.DBMaxIdleConns != 8 || settings.DBConnMaxLifetime != 30*time.Minute || settings.EVMLiveChainID != 0 {
		t.Fatalf("runtime settings = %#v", settings)
	}
}

func TestLoadRejectsMissingRequiredValues(t *testing.T) {
	for _, tc := range []struct{ name, variable, want string }{
		{name: "database URL", variable: "DATABASE_URL", want: "DATABASE_URL is required"},
		{name: "RPC URL", variable: "EVM_RPC_URL", want: "EVM_RPC_URL is required"},
		{name: "verification RPC URL", variable: "EVM_VERIFICATION_RPC_URL", want: "EVM_VERIFICATION_RPC_URL must be set to a distinct endpoint"},
		{name: "chain ID", variable: "EVM_CHAIN_ID", want: "EVM_CHAIN_ID is required"},
		{name: "public origin", variable: "PUBLIC_ORIGIN", want: "PUBLIC_ORIGIN is required"},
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

func TestLiveModeConfiguration(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("EVM_LIVE_RPC_URL", "https://primary.invalid")
	t.Setenv("EVM_LIVE_VERIFICATION_RPC_URL", "https://verification.invalid")
	t.Setenv("EVM_LIVE_CHAIN_ID", "1")
	settings, err := Load()
	if err != nil || settings.EVMLiveChainID != 1 {
		t.Fatalf("live chain = %v, %v", settings.EVMLiveChainID, err)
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
		{"PAYMENT_INTENT_TTL", "0s", "PAYMENT_INTENT_TTL must be a positive duration"},
		{"PAYMENT_INTENT_TTL", "bad", "PAYMENT_INTENT_TTL must be a positive duration"},
		{"EVM_RPC_TIMEOUT", "-1s", "EVM_RPC_TIMEOUT must be a positive duration"},
		{"EVM_RPC_TIMEOUT", "bad", "EVM_RPC_TIMEOUT must be a positive duration"},
		{"DB_POOL_MAX_CONNS", "0", "DB_POOL_MAX_CONNS must be a positive integer"},
		{"DB_POOL_MAX_CONNS", "bad", "DB_POOL_MAX_CONNS must be a positive integer"},
		{"DB_POOL_MAX_IDLE_CONNS", "0", "DB_POOL_MAX_IDLE_CONNS must be a positive integer"},
		{"DB_POOL_MAX_IDLE_CONNS", "bad", "DB_POOL_MAX_IDLE_CONNS must be a positive integer"},
		{"RATE_LIMIT_TEST_PER_SECOND", "0", "RATE_LIMIT_TEST_PER_SECOND must be a positive integer"},
		{"RATE_LIMIT_LIVE_PER_SECOND", "bad", "RATE_LIMIT_LIVE_PER_SECOND must be a positive integer"},
		{"RATE_LIMIT_TEST_GLOBAL_PER_SECOND", "0", "RATE_LIMIT_TEST_GLOBAL_PER_SECOND must be a positive integer"},
		{"RATE_LIMIT_AUTH_FAILURES_PER_MINUTE", "0", "RATE_LIMIT_AUTH_FAILURES_PER_MINUTE must be a positive integer"},
		{"DB_CONN_MAX_LIFETIME", "0s", "DB_CONN_MAX_LIFETIME must be a positive duration"},
		{"DB_CONN_MAX_LIFETIME", "bad", "DB_CONN_MAX_LIFETIME must be a positive duration"},
		{"EVM_LIVE_CHAIN_ID", "invalid", "live EVM configuration requires two distinct endpoints and a chain ID"},
		{"EVM_MODE", "live", "EVM_MODE is obsolete; configure test and live chains separately"},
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

func TestLiveChainRequiresDistinctCompleteConfiguration(t *testing.T) {
	for _, tc := range []struct{ name, primary, secondary, chain string }{
		{"missing primary", "", "https://b.invalid", "1"},
		{"missing verification", "https://a.invalid", "", "1"},
		{"missing chain", "https://a.invalid", "https://b.invalid", ""},
		{"same provider", "https://a.invalid", "https://a.invalid", "1"},
		{"same chain", "https://a.invalid", "https://b.invalid", "31337"},
		{"invalid chain", "https://a.invalid", "https://b.invalid", "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnvironment(t)
			t.Setenv("EVM_LIVE_RPC_URL", tc.primary)
			t.Setenv("EVM_LIVE_VERIFICATION_RPC_URL", tc.secondary)
			t.Setenv("EVM_LIVE_CHAIN_ID", tc.chain)
			if _, err := Load(); err == nil {
				t.Fatal("incomplete or unsafe live configuration accepted")
			}
		})
	}
}
