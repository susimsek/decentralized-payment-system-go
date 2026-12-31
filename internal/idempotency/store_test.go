package idempotency

import "testing"

func TestFingerprintIncludesMethodTargetAndExactBody(t *testing.T) {
	base := Fingerprint("POST", "/v1/payments", []byte(`{}`))
	if base != Fingerprint("POST", "/v1/payments", []byte(`{}`)) {
		t.Fatal("same request changed fingerprint")
	}
	for _, different := range [][32]byte{
		Fingerprint("PUT", "/v1/payments", []byte(`{}`)),
		Fingerprint("POST", "/v1/payments?mode=1", []byte(`{}`)),
		Fingerprint("POST", "/v1/payments", []byte(`{ }`)),
	} {
		if base == different {
			t.Fatal("different request has the same fingerprint")
		}
	}
}
