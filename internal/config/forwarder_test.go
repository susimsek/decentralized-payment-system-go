package config

import (
	"strings"
	"testing"
)

func setForwarder(t *testing.T, prefix string) {
	t.Helper()
	t.Setenv(prefix+"FACTORY", "0x1111111111111111111111111111111111111111")
	t.Setenv(prefix+"IMPLEMENTATION", "0x2222222222222222222222222222222222222222")
	t.Setenv(prefix+"FACTORY_CODE_HASH", "0x"+strings.Repeat("a", 64))
	t.Setenv(prefix+"IMPLEMENTATION_CODE_HASH", "0x"+strings.Repeat("b", 64))
}

func TestForwarderConfiguration(t *testing.T) {
	setValidEnvironment(t)
	for _, prefix := range []string{"EVM_FORWARDER_", "EVM_LIVE_FORWARDER_"} {
		for _, field := range []string{"FACTORY", "IMPLEMENTATION", "FACTORY_CODE_HASH", "IMPLEMENTATION_CODE_HASH"} {
			t.Setenv(prefix+field, "")
		}
	}
	settings, err := Load()
	if err != nil || settings.EVMForwarder != nil || settings.EVMLiveForwarder != nil {
		t.Fatalf("default configuration = %#v, %v", settings, err)
	}
	setForwarder(t, "EVM_FORWARDER_")
	settings, err = Load()
	if err != nil || settings.EVMForwarder == nil {
		t.Fatalf("test configuration = %#v, %v", settings.EVMForwarder, err)
	}
	setForwarder(t, "EVM_LIVE_FORWARDER_")
	if _, err = Load(); err == nil {
		t.Fatal("live forwarder accepted without live chain")
	}
	t.Setenv("EVM_LIVE_RPC_URL", "https://primary.invalid")
	t.Setenv("EVM_LIVE_VERIFICATION_RPC_URL", "https://secondary.invalid")
	t.Setenv("EVM_LIVE_CHAIN_ID", "1")
	settings, err = Load()
	if err != nil || settings.EVMLiveForwarder == nil {
		t.Fatalf("live configuration = %#v, %v", settings.EVMLiveForwarder, err)
	}
}

func TestForwarderRejectsPartialAndInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"IMPLEMENTATION", ""},
		{"FACTORY", "invalid"},
		{"FACTORY", "0x0000000000000000000000000000000000000000"},
		{"IMPLEMENTATION", "0x1111111111111111111111111111111111111111"},
		{"FACTORY_CODE_HASH", "bad"},
		{"IMPLEMENTATION_CODE_HASH", "0x" + strings.Repeat("0", 64)},
	} {
		t.Run(tc.field+tc.value, func(t *testing.T) {
			setValidEnvironment(t)
			setForwarder(t, "EVM_FORWARDER_")
			t.Setenv("EVM_FORWARDER_"+tc.field, tc.value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid forwarder accepted")
			}
		})
	}
}
