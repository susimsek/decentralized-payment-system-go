package tenancy

import (
	"errors"
	"testing"
)

func TestKeyFormat(t *testing.T) {
	for _, kind := range []KeyKind{SecretKey, RestrictedKey} {
		for _, live := range []bool{false, true} {
			assertKeyFormat(t, KeyFormat{Kind: kind, LiveMode: live})
		}
	}
	if _, err := NewKey(KeyFormat{Kind: "unknown"}); !errors.Is(err, ErrInvalidKey) {
		t.Fatal("unknown kind accepted")
	}
	if got := checksum("123456789"); got != "3jZRME" {
		t.Fatalf("checksum = %q", got)
	}
}

func assertKeyFormat(t *testing.T, want KeyFormat) {
	t.Helper()
	first, err := NewKey(want)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewKey(want)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || KeyHash(first) == KeyHash(second) {
		t.Fatal("generated credentials are identical")
	}
	got, err := ParseKey(first)
	if err != nil || got != want {
		t.Fatalf("ParseKey = %+v, %v", got, err)
	}
	last := byte('0')
	if first[len(first)-1] == last {
		last = '1'
	}
	for _, bad := range []string{first[:len(first)-1] + string(last), first + "x", "Bearer " + first, ""} {
		if _, err := ParseKey(bad); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid key accepted: %v", err)
		}
	}
}
