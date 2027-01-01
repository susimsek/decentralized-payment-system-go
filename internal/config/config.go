package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// Forwarder identifies a reviewed factory and implementation on one chain.
type Forwarder struct {
	Factory, Implementation                 common.Address
	FactoryCodeHash, ImplementationCodeHash common.Hash
}

type Settings struct {
	Port                      string
	DatabaseURL               string
	EVMRPCURL                 string
	EVMVerificationRPCURL     string
	EVMChainID                uint64
	EVMLiveRPCURL             string
	EVMLiveVerificationRPCURL string
	EVMLiveChainID            uint64
	EVMForwarder              *Forwarder
	EVMLiveForwarder          *Forwarder
	Confirmations             uint64
	ReconcileInterval         time.Duration
	PaymentIntentTTL          time.Duration
	RPCTimeout                time.Duration
	DBMaxOpenConns            int
	DBMaxIdleConns            int
	DBConnMaxLifetime         time.Duration
	PublicOrigin              string
	AdminKeyID                string
	AdminPublicKey            string
	RateTestPerSecond         int
	RateLivePerSecond         int
	RateTestGlobalPerSecond   int
	RateAuthFailuresPerMinute int
}

func Load() (Settings, error) {
	port := value("PORT", "8080")
	if os.Getenv("EVM_MODE") != "" {
		return Settings{}, fmt.Errorf("EVM_MODE is obsolete; configure test and live chains separately")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return Settings{}, fmt.Errorf("DATABASE_URL is required")
	}
	evm, err := loadEVMSettings()
	if err != nil {
		return Settings{}, err
	}
	interval, err := time.ParseDuration(value("RECONCILE_INTERVAL", "5s"))
	if err != nil || interval <= 0 {
		return Settings{}, fmt.Errorf("RECONCILE_INTERVAL must be a positive duration")
	}
	intentTTL, err := time.ParseDuration(value("PAYMENT_INTENT_TTL", "30m"))
	if err != nil || intentTTL <= 0 {
		return Settings{}, fmt.Errorf("PAYMENT_INTENT_TTL must be a positive duration")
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
	rates, err := loadRateSettings()
	if err != nil {
		return Settings{}, err
	}
	origin, adminID, adminKey, err := loadOperatorSettings()
	if err != nil {
		return Settings{}, err
	}
	return Settings{
		Port: port, DatabaseURL: databaseURL, EVMRPCURL: evm.rpcURL, EVMVerificationRPCURL: evm.verificationRPCURL,
		EVMChainID: evm.chainID, EVMLiveRPCURL: evm.liveRPC, EVMLiveVerificationRPCURL: evm.liveVerification, EVMLiveChainID: evm.liveID, EVMForwarder: evm.testForwarder, EVMLiveForwarder: evm.liveForwarder, Confirmations: evm.confirmations,
		ReconcileInterval: interval, PaymentIntentTTL: intentTTL, RPCTimeout: rpcTimeout, DBMaxOpenConns: dbMaxOpenConns,
		DBMaxIdleConns: dbMaxIdleConns, DBConnMaxLifetime: dbConnMaxLifetime,
		PublicOrigin: origin, AdminKeyID: adminID, AdminPublicKey: adminKey,
		RateTestPerSecond: rates.test, RateLivePerSecond: rates.live, RateTestGlobalPerSecond: rates.global, RateAuthFailuresPerMinute: rates.auth,
	}, nil
}

func loadOperatorSettings() (string, string, string, error) {
	origin := os.Getenv("PUBLIC_ORIGIN")
	if origin == "" {
		return "", "", "", fmt.Errorf("PUBLIC_ORIGIN is required")
	}
	adminID, adminKey := os.Getenv("ADMIN_KEY_ID"), os.Getenv("ADMIN_PUBLIC_KEY")
	if (adminID != "" || adminKey != "") && (adminID == "" || adminKey == "") {
		return "", "", "", fmt.Errorf("PUBLIC_ORIGIN, ADMIN_KEY_ID and ADMIN_PUBLIC_KEY are required together")
	}
	return origin, adminID, adminKey, nil
}

type rateSettings struct{ test, live, global, auth int }

func loadRateSettings() (rateSettings, error) {
	rateTest, err := positiveInt("RATE_LIMIT_TEST_PER_SECOND", 25)
	if err != nil {
		return rateSettings{}, err
	}
	rateLive, err := positiveInt("RATE_LIMIT_LIVE_PER_SECOND", 100)
	if err != nil {
		return rateSettings{}, err
	}
	rateTestGlobal, err := positiveInt("RATE_LIMIT_TEST_GLOBAL_PER_SECOND", 500)
	if err != nil {
		return rateSettings{}, err
	}
	rateAuth, err := positiveInt("RATE_LIMIT_AUTH_FAILURES_PER_MINUTE", 20)
	if err != nil {
		return rateSettings{}, err
	}
	return rateSettings{test: rateTest, live: rateLive, global: rateTestGlobal, auth: rateAuth}, nil
}

type evmSettings struct {
	rpcURL, verificationRPCURL   string
	chainID                      uint64
	liveRPC, liveVerification    string
	liveID                       uint64
	testForwarder, liveForwarder *Forwarder
	confirmations                uint64
}

func loadEVMSettings() (evmSettings, error) {
	rpcURL := os.Getenv("EVM_RPC_URL")
	if rpcURL == "" {
		return evmSettings{}, fmt.Errorf("EVM_RPC_URL is required")
	}
	verificationRPCURL := os.Getenv("EVM_VERIFICATION_RPC_URL")
	if verificationRPCURL == "" || verificationRPCURL == rpcURL {
		return evmSettings{}, fmt.Errorf("EVM_VERIFICATION_RPC_URL must be set to a distinct endpoint")
	}
	chainID, err := positiveUint("EVM_CHAIN_ID", 0)
	if err != nil {
		return evmSettings{}, err
	}
	live, err := loadLiveEVMSettings(chainID)
	if err != nil {
		return evmSettings{}, err
	}
	testForwarder, err := loadForwarder("EVM_FORWARDER_")
	if err != nil {
		return evmSettings{}, err
	}
	liveForwarder, err := loadForwarder("EVM_LIVE_FORWARDER_")
	if err != nil {
		return evmSettings{}, err
	}
	if liveForwarder != nil && live.chainID == 0 {
		return evmSettings{}, fmt.Errorf("live forwarder requires live EVM configuration")
	}
	confirmations, err := positiveUint("EVM_CONFIRMATIONS", 2)
	if err != nil {
		return evmSettings{}, err
	}
	return evmSettings{rpcURL: rpcURL, verificationRPCURL: verificationRPCURL, chainID: chainID, liveRPC: live.rpc, liveVerification: live.verification, liveID: live.chainID, testForwarder: testForwarder, liveForwarder: liveForwarder, confirmations: confirmations}, nil
}

type liveEVMSettings struct {
	rpc, verification string
	chainID           uint64
}

func loadLiveEVMSettings(chainID uint64) (liveEVMSettings, error) {
	liveRPC := os.Getenv("EVM_LIVE_RPC_URL")
	liveVerification := os.Getenv("EVM_LIVE_VERIFICATION_RPC_URL")
	liveIDText := os.Getenv("EVM_LIVE_CHAIN_ID")
	var liveID uint64
	var err error
	if liveRPC != "" || liveVerification != "" || liveIDText != "" {
		if liveRPC == "" || liveVerification == "" || liveRPC == liveVerification || liveIDText == "" {
			return liveEVMSettings{}, fmt.Errorf("live EVM configuration requires two distinct endpoints and a chain ID")
		}
		liveID, err = positiveUint("EVM_LIVE_CHAIN_ID", 0)
		if err != nil {
			return liveEVMSettings{}, err
		}
		if liveID == chainID {
			return liveEVMSettings{}, fmt.Errorf("test and live EVM chain IDs must be different")
		}
	}
	return liveEVMSettings{rpc: liveRPC, verification: liveVerification, chainID: liveID}, nil
}

func loadForwarder(prefix string) (*Forwarder, error) {
	fields := []string{"FACTORY", "IMPLEMENTATION", "FACTORY_CODE_HASH", "IMPLEMENTATION_CODE_HASH"}
	values := make([]string, len(fields))
	configured := 0
	for i, field := range fields {
		values[i] = os.Getenv(prefix + field)
		if values[i] != "" {
			configured++
		}
	}
	if configured == 0 {
		return nil, nil
	}
	if configured != len(fields) {
		return nil, fmt.Errorf("%s configuration requires factory, implementation, and both reviewed runtime code hashes", prefix)
	}
	if !common.IsHexAddress(values[0]) || !common.IsHexAddress(values[1]) {
		return nil, fmt.Errorf("%s factory and implementation must be valid nonzero EVM addresses", prefix)
	}
	factory, implementation := common.HexToAddress(values[0]), common.HexToAddress(values[1])
	if factory == (common.Address{}) || implementation == (common.Address{}) || factory == implementation {
		return nil, fmt.Errorf("%s factory and implementation must be distinct nonzero EVM addresses", prefix)
	}
	if !common.IsHexHash(values[2]) || !common.IsHexHash(values[3]) {
		return nil, fmt.Errorf("%s runtime code hashes must be nonzero 32-byte hex values", prefix)
	}
	factoryHash, implementationHash := common.HexToHash(values[2]), common.HexToHash(values[3])
	if factoryHash == (common.Hash{}) || implementationHash == (common.Hash{}) {
		return nil, fmt.Errorf("%s runtime code hashes must be nonzero 32-byte hex values", prefix)
	}
	return &Forwarder{Factory: factory, Implementation: implementation, FactoryCodeHash: factoryHash, ImplementationCodeHash: implementationHash}, nil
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
