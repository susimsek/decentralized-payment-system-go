// Package idempotency coordinates durable request ownership and response replay.
package idempotency

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

var ErrOwnershipLost = errors.New("idempotency key is no longer owned by the request")

type Response struct {
	Status      int    `json:"status"`
	Body        []byte `json:"body"`
	Location    string `json:"location,omitempty"`
	ContentType string `json:"contentType"`
}

type Claim struct {
	Key      string
	Owner    uuid.UUID
	Render   func(entity.Payment) (Response, error)
	Response *Response
	NoChange bool
}

type claimKey struct{}

func WithClaim(ctx context.Context, claim *Claim) context.Context {
	return context.WithValue(ctx, claimKey{}, claim)
}

func FromContext(ctx context.Context) *Claim {
	claim, _ := ctx.Value(claimKey{}).(*Claim)
	return claim
}

func Fingerprint(method, target string, body []byte) [32]byte {
	data := make([]byte, 0, len(method)+len(target)+len(body)+2)
	data = append(data, method...)
	data = append(data, 0)
	data = append(data, target...)
	data = append(data, 0)
	data = append(data, body...)
	return sha256.Sum256(data)
}

type Outcome int

const (
	Claimed Outcome = iota
	Replay
	InUse
	DifferentRequest
)

type Store interface {
	Acquire(context.Context, string, [32]byte, uuid.UUID) (Outcome, *Response, error)
	Save(context.Context, *Claim, Response) (bool, error)
	Release(context.Context, *Claim) error
	Prune(context.Context) error
}
