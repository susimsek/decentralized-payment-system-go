package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
)

type TreasuryChain interface {
	TreasuryIsContract(context.Context, common.Address) (bool, error)
	VerifyTreasury(context.Context, common.Address, string, []byte) (checkpoint.State, error)
}
type TreasuryStore interface {
	CreateChallenge(context.Context, entity.TreasuryChallenge) (treasury.ChallengeView, error)
	FindChallenge(context.Context, uint64, string) (entity.TreasuryChallenge, error)
	AcceptTreasury(context.Context, entity.TreasuryChallenge, checkpoint.State) (treasury.View, error)
	GetTreasury(context.Context, uint64, uuid.UUID) (treasury.View, error)
	ListTreasuries(context.Context, uint64, int, *uuid.UUID, *uuid.UUID, string) (treasury.Page, error)
	CancelTreasury(context.Context, uint64, uuid.UUID) (treasury.View, error)
}

type Treasuries struct {
	store   TreasuryStore
	chain   TreasuryChain
	chainID uint64
	origin  *url.URL
	now     func() time.Time
}

func NewTreasuries(store TreasuryStore, chain TreasuryChain, chainID uint64, origin string) (*Treasuries, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid public origin")
	}
	u.Path = ""
	return &Treasuries{store: store, chain: chain, chainID: chainID, origin: u, now: time.Now}, nil
}

func treasuryPrincipal(ctx context.Context) (tenancy.Principal, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Secret {
		return tenancy.Principal{}, tenancy.ErrUnauthenticated
	}
	return p, nil
}

func (s *Treasuries) Challenge(ctx context.Context, chainID uint64, address string) (treasury.ChallengeView, error) {
	p, err := treasuryPrincipal(ctx)
	if err != nil {
		return treasury.ChallengeView{}, err
	}
	if chainID != s.chainID || len(address) != 42 || !strings.HasPrefix(address, "0x") || !common.IsHexAddress(address) || common.HexToAddress(address) == (common.Address{}) {
		return treasury.ChallengeView{}, treasury.ErrChallengeInvalid
	}
	addr := common.HexToAddress(address)
	contract, err := s.chain.TreasuryIsContract(ctx, addr)
	if err != nil {
		return treasury.ChallengeView{}, diagnostic.Wrap("evm_rpc", "inspect treasury address", err)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return treasury.ChallengeView{}, err
	}
	issued := s.now().UTC().Truncate(time.Second)
	duration := 10 * time.Minute
	if contract {
		duration = 24 * time.Hour
	}
	expires := issued.Add(duration)
	mode := "test"
	if p.Scope.LiveMode {
		mode = "live"
	}
	message := fmt.Sprintf("%s wants you to sign in with your Ethereum account:\n%s\n\nSet as treasury of %s (%s).\n\nURI: %s\nVersion: 1\nChain ID: %d\nNonce: %s\nIssued At: %s\nExpiration Time: %s", s.origin.Host, addr.Hex(), p.Scope.AccountID, mode, s.origin.String(), chainID, hex.EncodeToString(nonce[:]), issued.Format(time.RFC3339), expires.Format(time.RFC3339))
	challenge := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, Livemode: p.Scope.LiveMode, ChainID: chainID, Address: strings.ToLower(addr.Hex()), Message: message, ExpiresAt: expires}
	return s.store.CreateChallenge(ctx, challenge)
}

func (s *Treasuries) Submit(ctx context.Context, chainID uint64, message, signature string) (treasury.View, error) {
	if _, err := treasuryPrincipal(ctx); err != nil {
		return treasury.View{}, err
	}
	if chainID != s.chainID || message == "" || len(message) > 4096 || len(signature) > 32770 {
		return treasury.View{}, treasury.ErrChallengeInvalid
	}
	decoded, err := hexutil.Decode(signature)
	if err != nil {
		return treasury.View{}, treasury.ErrProofInvalid
	}
	challenge, err := s.store.FindChallenge(ctx, chainID, message)
	if err != nil {
		return treasury.View{}, err
	}
	anchor, err := s.chain.VerifyTreasury(ctx, common.HexToAddress(challenge.Address), message, decoded)
	if err != nil {
		if errors.Is(err, chain.ErrInvalidTreasuryProof) {
			return treasury.View{}, treasury.ErrProofInvalid
		}
		if _, ok := errors.AsType[*diagnostic.Error](err); ok {
			return treasury.View{}, err
		}
		return treasury.View{}, diagnostic.Wrap("evm_rpc", "verify treasury proof", err)
	}
	return s.store.AcceptTreasury(ctx, challenge, anchor)
}

func (s *Treasuries) Get(ctx context.Context, id uuid.UUID) (treasury.View, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("treasury.read") {
		return treasury.View{}, tenancy.ErrUnauthenticated
	}
	return s.store.GetTreasury(ctx, s.chainID, id)
}

func (s *Treasuries) List(ctx context.Context, chainID uint64, limit int, after, before *uuid.UUID, status string) (treasury.Page, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("treasury.read") {
		return treasury.Page{}, tenancy.ErrUnauthenticated
	}
	if chainID != s.chainID || limit < 1 || limit > 100 || (after != nil && before != nil) {
		return treasury.Page{}, treasury.ErrInvalidPage
	}
	if status != "" && status != "active" && status != "pending" && status != "replaced" && status != "canceled" {
		return treasury.Page{}, treasury.ErrInvalidPage
	}
	return s.store.ListTreasuries(ctx, chainID, limit, after, before, status)
}

func (s *Treasuries) Cancel(ctx context.Context, id uuid.UUID) (treasury.View, error) {
	if _, err := treasuryPrincipal(ctx); err != nil {
		return treasury.View{}, err
	}
	return s.store.CancelTreasury(ctx, s.chainID, id)
}
