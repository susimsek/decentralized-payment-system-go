package tenancy

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"hash/crc32"
	"strings"
)

const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var ErrInvalidKey = errors.New("invalid API key")

type KeyKind string

const (
	SecretKey     KeyKind = "secret"
	RestrictedKey KeyKind = "restricted"
)

type KeyFormat struct {
	Kind     KeyKind
	LiveMode bool
}

func keyPrefix(format KeyFormat) (string, error) {
	var kind string
	switch format.Kind {
	case SecretKey:
		kind = "sk"
	case RestrictedKey:
		kind = "rk"
	default:
		return "", ErrInvalidKey
	}
	mode := "test"
	if format.LiveMode {
		mode = "live"
	}
	return "pay_" + kind + "_" + mode + "_", nil
}

func checksum(value string) string {
	n := crc32.ChecksumIEEE([]byte(value))
	var result [6]byte
	for i := len(result) - 1; i >= 0; i-- {
		result[i] = alphabet[n%62]
		n /= 62
	}
	return string(result[:])
}

// NewKey returns a random credential; only its digest should be persisted.
func NewKey(format KeyFormat) (string, error) {
	prefix, err := keyPrefix(format)
	if err != nil {
		return "", err
	}
	body := make([]byte, 0, len(prefix)+43)
	body = append(body, prefix...)
	var random [64]byte
	for len(body) < len(prefix)+43 {
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		for _, b := range random {
			if b < 248 && len(body) < len(prefix)+43 {
				body = append(body, alphabet[int(b)%62])
			}
		}
	}
	value := string(body)
	return value + checksum(value), nil
}

func ParseKey(key string) (KeyFormat, error) {
	for _, kind := range []KeyKind{SecretKey, RestrictedKey} {
		for _, live := range []bool{false, true} {
			format := KeyFormat{Kind: kind, LiveMode: live}
			if matched, err := parseKeyFormat(key, format); matched {
				if err != nil {
					return KeyFormat{}, err
				}
				return format, nil
			}
		}
	}
	return KeyFormat{}, ErrInvalidKey
}

func parseKeyFormat(key string, format KeyFormat) (bool, error) {
	prefix, _ := keyPrefix(format)
	if !strings.HasPrefix(key, prefix) || len(key) != len(prefix)+49 {
		return false, nil
	}
	for _, c := range key[len(prefix):] {
		if !strings.ContainsRune(alphabet, c) {
			return true, ErrInvalidKey
		}
	}
	body := key[:len(key)-6]
	if subtle.ConstantTimeCompare([]byte(checksum(body)), []byte(key[len(key)-6:])) != 1 {
		return true, ErrInvalidKey
	}
	return true, nil
}

func KeyHash(key string) [32]byte { return sha256.Sum256([]byte(key)) }
