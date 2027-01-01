package admin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dunglas/httpsfv"
	"github.com/yaronf/httpsign"
)

type memoryReplays struct {
	hashes map[[32]byte]bool
	err    error
}

func (m *memoryReplays) Claim(_ context.Context, value [32]byte) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	if m.hashes[value] {
		return false, nil
	}
	m.hashes[value] = true
	return true, nil
}

func signedRequest(t *testing.T, private ed25519.PrivateKey, target, body string, idem bool) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := httpsign.GenerateContentDigestHeader(&req.Body, []string{httpsign.DigestSha256})
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Digest", digest)
	fields := []string{"@method", "@target-uri", "content-digest"}
	if idem {
		req.Header.Set("Idempotency-Key", "idem")
		fields = append(fields, "idempotency-key")
	}
	signer, err := httpsign.NewEd25519Signer(private, httpsign.NewSignConfig().SetKeyID("operator"), httpsign.Headers(fields...))
	if err != nil {
		t.Fatal(err)
	}
	input, signature, err := httpsign.SignRequest("sig1", *signer, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Signature-Input", input)
	req.Header.Set("Signature", signature)
	return req
}

func TestVerifyOperatorSignatureAndReplay(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryReplays{hashes: make(map[[32]byte]bool)}
	v, err := NewVerifier("https://api.example", "operator", base64.StdEncoding.EncodeToString(public), store)
	if err != nil {
		t.Fatal(err)
	}
	req := signedRequest(t, private, "https://api.example/v1/admin/accounts?x=1", `{"name":"example"}`, true)
	if err := v.Verify(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(context.Background(), req); !errors.Is(err, ErrReplayed) {
		t.Fatalf("replay = %v", err)
	}
}

func TestRejectTamperedOperatorRequests(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	for _, tc := range []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"body", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(`{"name":"other"}`)) }},
		{"target", func(r *http.Request) { r.URL.Path = "/v1/admin/other" }},
		{"method", func(r *http.Request) { r.Method = http.MethodDelete }},
		{"idempotency", func(r *http.Request) { r.Header.Set("Idempotency-Key", "different") }},
		{"missing signature", func(r *http.Request) { r.Header.Del("Signature") }},
		{"duplicate digest", func(r *http.Request) { r.Header.Add("Content-Digest", r.Header.Get("Content-Digest")) }},
		{"duplicate idempotency key", func(r *http.Request) { r.Header.Add("Idempotency-Key", "duplicate") }},
		{"malformed signature input", func(r *http.Request) { r.Header.Set("Signature-Input", "not a dictionary=") }},
		{"malformed signature", func(r *http.Request) { r.Header.Set("Signature", "not a dictionary=") }},
		{"signature is not bytes", func(r *http.Request) { r.Header.Set("Signature", "sig1=1") }},
		{"signature length", func(r *http.Request) { r.Header.Set("Signature", "sig1=:YQ==:") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &memoryReplays{hashes: make(map[[32]byte]bool)}
			v, _ := NewVerifier("https://api.example", "operator", base64.StdEncoding.EncodeToString(public), store)
			req := signedRequest(t, private, "https://api.example/v1/admin/accounts", `{}`, true)
			tc.mutate(req)
			if err := v.Verify(context.Background(), req); !errors.Is(err, ErrInvalidSignature) {
				t.Fatalf("verification = %v", err)
			}
			if len(store.hashes) != 0 {
				t.Fatal("invalid signature consumed replay slot")
			}
		})
	}
}

func TestOperatorConfigurationAndStorageFailure(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	encoded := base64.StdEncoding.EncodeToString(public)
	store := &memoryReplays{hashes: make(map[[32]byte]bool), err: errors.New("unavailable")}
	for _, origin := range []string{"", "https://user:pass@example.org", "https://example.org/path", "ftp://example.org", "https://example.org?x=1"} {
		if _, err := NewVerifier(origin, "operator", encoded, store); err == nil {
			t.Fatalf("accepted origin %q", origin)
		}
	}
	if _, err := NewVerifier("https://example.org", "", encoded, store); err == nil {
		t.Fatal("accepted missing key ID")
	}
	v, err := NewVerifier("https://api.example", "operator", encoded, store)
	if err != nil {
		t.Fatal(err)
	}
	req := signedRequest(t, private, "https://api.example/v1/admin/accounts", `{}`, false)
	if err := v.Verify(context.Background(), req); !errors.Is(err, store.err) {
		t.Fatalf("storage failure = %v", err)
	}
	if err := v.Verify(context.Background(), nil); !errors.Is(err, ErrInvalidSignature) {
		t.Fatal(err)
	}
	tooLarge := signedRequest(t, private, "https://api.example/v1/admin/accounts", `{}`, false)
	tooLarge.Body = io.NopCloser(bytes.NewReader(make([]byte, (1<<20)+1)))
	if err := v.Verify(context.Background(), tooLarge); !errors.Is(err, ErrInvalidSignature) {
		t.Fatal(err)
	}
}

func TestSignatureInputPolicy(t *testing.T) {
	fields := []string{"@method", "@target-uri", "content-digest"}
	cases := []struct {
		name, input string
		valid       bool
	}{
		{"valid", `sig1=("@method" "@target-uri" "content-digest");created=1;keyid="operator";alg="ed25519"`, true},
		{"missing key id", `sig1=("@method" "@target-uri" "content-digest");created=1`, false},
		{"wrong key id", `sig1=("@method" "@target-uri" "content-digest");created=1;keyid="other"`, false},
		{"missing created", `sig1=("@method" "@target-uri" "content-digest");keyid="operator"`, false},
		{"invalid created", `sig1=("@method" "@target-uri" "content-digest");created="1";keyid="operator"`, false},
		{"unexpected parameter", `sig1=("@method" "@target-uri" "content-digest");created=1;keyid="operator";nonce="x"`, false},
		{"wrong algorithm", `sig1=("@method" "@target-uri" "content-digest");created=1;keyid="operator";alg="rsa"`, false},
		{"wrong fields", `sig1=("@method" "content-digest" "@target-uri");created=1;keyid="operator"`, false},
		{"extra item parameter", `sig1=("@method";foo=1 "@target-uri" "content-digest");created=1;keyid="operator"`, false},
		{"missing field", `sig1=("@method" "content-digest");created=1;keyid="operator"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dict, err := httpsfv.UnmarshalDictionary([]string{tc.input})
			if err != nil {
				t.Fatal(err)
			}
			member, ok := dict.Get("sig1")
			if !ok {
				t.Fatal("signature label missing")
			}
			input, ok := member.(httpsfv.InnerList)
			if !ok {
				t.Fatal("signature input is not a list")
			}
			if got := validInput(input, fields, "operator"); got != tc.valid {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}
