package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Settings struct {
	Port                  string
	DatabaseURL           string
	EVMRPCURL             string
	EVMVerificationRPCURL string
	EVMChainID            uint64
	Confirmations         uint64
	ReconcileInterval     time.Duration
	RPCTimeout            time.Duration
	DBMaxOpenConns        int
	DBMaxIdleConns        int
	DBConnMaxLifetime     time.Duration
	APIKey                string
}

func Load() (Settings, error) {
	port := value("PORT", "8080")
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return Settings{}, fmt.Errorf("DATABASE_URL is required")
	}
	rpcURL := os.Getenv("EVM_RPC_URL")
	if rpcURL == "" {
		return Settings{}, fmt.Errorf("EVM_RPC_URL is required")
	}
	verificationRPCURL := os.Getenv("EVM_VERIFICATION_RPC_URL")
	if verificationRPCURL == "" || verificationRPCURL == rpcURL {
		return Settings{}, fmt.Errorf("EVM_VERIFICATION_RPC_URL must be set to a distinct endpoint")
	}
	chainID, err := positiveUint("EVM_CHAIN_ID", 0)
	if err != nil {
		return Settings{}, err
	}
	confirmations, err := positiveUint("EVM_CONFIRMATIONS", 2)
	if err != nil {
		return Settings{}, err
	}
	interval, err := time.ParseDuration(value("RECONCILE_INTERVAL", "5s"))
	if err != nil || interval <= 0 {
		return Settings{}, fmt.Errorf("RECONCILE_INTERVAL must be a positive duration")
	}
	rpcTimeout, err := time.ParseDuration(value("EVM_RPC_TIMEOUT", "5s"))
	if err != nil || rpcTimeout <= 0 {
		return Settings{}, fmt.Errorf("EVM_RPC_TIMEOUT must be a positive duration")
	}
	dbMaxOpenConns, err := positiveInt("DB_POOL_MAX_CONNS", 32)
	if err != nil {
		return Settings{}, err
	}
	dbMaxIdleConns, err := positiveInt("DB_POOL_MAX_IDLE_CONNS", 8)
	if err != nil {
		return Settings{}, err
	}
	if dbMaxIdleConns > dbMaxOpenConns {
		return Settings{}, fmt.Errorf("DB_POOL_MAX_IDLE_CONNS must not exceed DB_POOL_MAX_CONNS")
	}
	dbConnMaxLifetime, err := time.ParseDuration(value("DB_CONN_MAX_LIFETIME", "30m"))
	if err != nil || dbConnMaxLifetime <= 0 {
		return Settings{}, fmt.Errorf("DB_CONN_MAX_LIFETIME must be a positive duration")
	}
	apiKey := os.Getenv("API_KEY")
	if len(apiKey) < 32 {
		return Settings{}, fmt.Errorf("API_KEY must contain at least 32 characters")
	}
	return Settings{
		Port: port, DatabaseURL: databaseURL, EVMRPCURL: rpcURL, EVMVerificationRPCURL: verificationRPCURL,
		EVMChainID: chainID, Confirmations: confirmations,
		ReconcileInterval: interval, RPCTimeout: rpcTimeout, DBMaxOpenConns: dbMaxOpenConns,
		DBMaxIdleConns: dbMaxIdleConns, DBConnMaxLifetime: dbConnMaxLifetime, APIKey: apiKey,
	}, nil
}

func positiveInt(name string, fallback int) (int, error) {
	configured := os.Getenv(name)
	if configured == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(configured)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return parsed, nil
}

func value(name, fallback string) string {
	if configured := os.Getenv(name); configured != "" {
		return configured
	}
	return fallback
}

func positiveUint(name string, fallback uint64) (uint64, error) {
	configured := os.Getenv(name)
	if configured == "" {
		if fallback > 0 {
			return fallback, nil
		}
		return 0, fmt.Errorf("%s is required", name)
	}
	parsed, err := strconv.ParseUint(configured, 10, 64)
	if err != nil || parsed == 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return parsed, nil
}
