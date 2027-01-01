// Package admin authenticates operator requests using HTTP message signatures.
package admin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dunglas/httpsfv"
	"github.com/yaronf/httpsign"
)

var ErrInvalidSignature = errors.New("invalid operator signature")
var ErrReplayed = errors.New("operator signature was already used")

type ReplayStore interface {
	Claim(context.Context, [32]byte) (bool, error)
}

type Verifier struct {
	origin    string
	keyID     string
	publicKey ed25519.PublicKey
	replays   ReplayStore
}

func NewVerifier(origin, keyID, encodedKey string, replays ReplayStore) (*Verifier, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("invalid public origin")
	}
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != ed25519.PublicKeySize || keyID == "" || replays == nil {
		return nil, errors.New("invalid operator verification configuration")
	}
	u.Path = ""
	return &Verifier{origin: strings.TrimSuffix(u.String(), "/"), keyID: keyID, publicKey: ed25519.PublicKey(key), replays: replays}, nil
}

// Verify binds the configured public origin, exact body, method, and optional
// idempotency header before consuming a single-use signature in durable storage.
func (v *Verifier) Verify(ctx context.Context, request *http.Request) error {
	if request == nil || request.URL == nil || request.Body == nil {
		return ErrInvalidSignature
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return ErrInvalidSignature
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	target := v.origin + request.URL.RequestURI()
	signed, err := http.NewRequestWithContext(ctx, request.Method, target, bytes.NewReader(body)) // #nosec G704 -- request is constructed only for signature verification; it is never sent.
	if err != nil {
		return ErrInvalidSignature
	}
	signed.Header = request.Header.Clone()
	if len(signed.Header.Values("Content-Digest")) != 1 || len(signed.Header.Values("Idempotency-Key")) > 1 {
		return ErrInvalidSignature
	}
	if err := httpsign.ValidateContentDigestHeader(signed.Header.Values("Content-Digest"), &signed.Body, []string{httpsign.DigestSha256}, httpsign.NewDigestOptions().SetMaxBodySize(1<<20)); err != nil {
		return ErrInvalidSignature
	}
	inputs, err := httpsfv.UnmarshalDictionary(signed.Header.Values("Signature-Input"))
	if err != nil {
		return ErrInvalidSignature
	}
	signatures, err := httpsfv.UnmarshalDictionary(signed.Header.Values("Signature"))
	if err != nil {
		return ErrInvalidSignature
	}
	fields := []string{"@method", "@target-uri", "content-digest"}
	if signed.Header.Get("Idempotency-Key") != "" {
		fields = append(fields, "idempotency-key")
	}
	cfg := httpsign.NewVerifyConfig().SetKeyID(v.keyID).SetNotOlderThan(5 * time.Minute).SetNotNewerThan(5 * time.Minute).SetMaxBodySize(1 << 20)
	verifier, err := httpsign.NewEd25519Verifier(v.publicKey, cfg, httpsign.Headers(fields...))
	if err != nil {
		return fmt.Errorf("configure operator verification: %w", err)
	}
	return v.verifySignatures(ctx, signed, verifier, inputs, signatures, fields)
}

func (v *Verifier) verifySignatures(ctx context.Context, signed *http.Request, verifier *httpsign.Verifier, inputs, signatures *httpsfv.Dictionary, fields []string) error {
	for _, label := range inputs.Names() {
		member, _ := inputs.Get(label)
		input, ok := member.(httpsfv.InnerList)
		if !ok || !validInput(input, fields, v.keyID) {
			continue
		}
		signature := signatureValue(signatures, label)
		if signature == nil {
			continue
		}
		if err := httpsign.VerifyRequest(label, *verifier, signed); err != nil {
			continue
		}
		accepted, err := v.replays.Claim(ctx, sha256.Sum256(signature))
		if err != nil {
			return err
		}
		if !accepted {
			return ErrReplayed
		}
		return nil
	}
	return ErrInvalidSignature
}

func signatureValue(signatures *httpsfv.Dictionary, label string) []byte {
	member, ok := signatures.Get(label)
	if !ok {
		return nil
	}
	item, ok := member.(httpsfv.Item)
	if !ok || (item.Params != nil && len(item.Params.Names()) != 0) {
		return nil
	}
	signature, ok := item.Value.([]byte)
	if !ok || len(signature) != ed25519.SignatureSize {
		return nil
	}
	return signature
}

func validInput(input httpsfv.InnerList, fields []string, keyID string) bool {
	if len(input.Items) != len(fields) || input.Params == nil {
		return false
	}
	if !inputFieldsMatch(input, fields) {
		return false
	}
	kid, ok := input.Params.Get("keyid")
	if !ok || kid != keyID {
		return false
	}
	created, ok := input.Params.Get("created")
	if !ok {
		return false
	}
	if _, ok := created.(int64); !ok {
		return false
	}
	for _, name := range input.Params.Names() {
		if name != "created" && name != "keyid" && name != "alg" {
			return false
		}
	}
	if algorithm, ok := input.Params.Get("alg"); ok && algorithm != "ed25519" {
		return false
	}
	return true
}

func inputFieldsMatch(input httpsfv.InnerList, fields []string) bool {
	for i, item := range input.Items {
		name, ok := item.Value.(string)
		if !ok || name != fields[i] || (item.Params != nil && len(item.Params.Names()) != 0) {
			return false
		}
	}
	return true
}
