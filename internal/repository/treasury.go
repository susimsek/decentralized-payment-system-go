package repository

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	treasuryStatusScope = "account_id = ? AND livemode = ? AND chain_id = ? AND status = ?"
	treasuryScope       = "account_id = ? AND livemode = ? AND chain_id = ?"
)

type Treasuries struct{ db *gorm.DB }

func NewTreasuries(db *gorm.DB) *Treasuries { return &Treasuries{db: db} }

func treasuryView(row entity.Treasury) treasury.View {
	return treasury.View{ID: row.ID, ChainID: row.ChainID, Address: row.Address, Status: row.Status, EffectiveAt: row.EffectiveAt.UTC(), CreatedAt: row.CreatedAt.UTC()}
}

func storeTreasuryResponse(ctx context.Context, tx *gorm.DB, value any) error {
	if idempotency.FromContext(ctx) == nil {
		return nil
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	response := idempotency.Response{Status: http.StatusOK, ContentType: "application/json", Body: body}
	return storeIdempotencyResponse(ctx, tx, response, response)
}

func (r *Treasuries) CreateChallenge(ctx context.Context, challenge entity.TreasuryChallenge) (treasury.ChallengeView, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return treasury.ChallengeView{}, err
	}
	if challenge.AccountID != p.Scope.AccountID || challenge.Livemode != p.Scope.LiveMode {
		return treasury.ChallengeView{}, treasury.ErrChallengeInvalid
	}
	view := treasury.ChallengeView{Message: challenge.Message, ExpiresAt: challenge.ExpiresAt.UTC()}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		if err := tx.Create(&challenge).Error; err != nil {
			return err
		}
		return storeTreasuryResponse(ctx, tx, view)
	})
	clearFailedClaim(ctx, err)
	if err != nil {
		return treasury.ChallengeView{}, err
	}
	return view, nil
}

func challengeState(challenge entity.TreasuryChallenge, now time.Time) error {
	if challenge.ConsumedAt != nil {
		return treasury.ErrChallengeUsed
	}
	if !now.Before(challenge.ExpiresAt) {
		return treasury.ErrChallengeExpired
	}
	return nil
}

func (r *Treasuries) FindChallenge(ctx context.Context, chainID uint64, message string) (entity.TreasuryChallenge, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return entity.TreasuryChallenge{}, err
	}
	var row struct {
		entity.TreasuryChallenge `gorm:"embedded"`
		CheckedAt                time.Time `gorm:"column:checked_at"`
	}
	err = r.db.WithContext(ctx).Model(&entity.TreasuryChallenge{}).Select("treasury_challenges.*, clock_timestamp() AS checked_at").Where("account_id = ? AND livemode = ? AND chain_id = ? AND message = ?", p.Scope.AccountID, p.Scope.LiveMode, chainID, message).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeInvalid
	}
	if err != nil {
		return entity.TreasuryChallenge{}, err
	}
	if err := challengeState(row.TreasuryChallenge, row.CheckedAt); err != nil {
		return entity.TreasuryChallenge{}, err
	}
	return row.TreasuryChallenge, nil
}

func (r *Treasuries) AcceptTreasury(ctx context.Context, expected entity.TreasuryChallenge, anchor checkpoint.State) (treasury.View, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return treasury.View{}, err
	}
	var view treasury.View
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		challenge, err := loadChallengeForAcceptance(tx, p, expected)
		if err != nil {
			return err
		}
		ok, err := checkpointMatches(tx, expected.ChainID, anchor, true)
		if err != nil {
			return err
		}
		if !ok {
			return checkpoint.ErrConcurrent
		}
		if err := activateDueTreasury(tx, p.Scope, expected.ChainID); err != nil {
			return err
		}
		view, err = createAcceptedTreasury(ctx, tx, p, expected, challenge)
		return err
	})
	clearFailedClaim(ctx, err)
	if err != nil {
		return treasury.View{}, err
	}
	return view, nil
}

func createAcceptedTreasury(ctx context.Context, tx *gorm.DB, p tenancy.Principal, expected, challenge entity.TreasuryChallenge) (treasury.View, error) {
	var now time.Time
	if err := tx.Raw("SELECT CURRENT_TIMESTAMP").Row().Scan(&now); err != nil {
		return treasury.View{}, err
	}
	var active entity.Treasury
	activeErr := tx.Where(treasuryStatusScope, p.Scope.AccountID, p.Scope.LiveMode, expected.ChainID, "active").Take(&active).Error
	if activeErr != nil && !errors.Is(activeErr, gorm.ErrRecordNotFound) {
		return treasury.View{}, activeErr
	}
	if err := ensureNoPendingTreasury(tx, p.Scope, expected.ChainID); err != nil {
		return treasury.View{}, err
	}
	if activeErr == nil && strings.EqualFold(active.Address, challenge.Address) {
		return treasury.View{}, treasury.ErrUnchanged
	}
	status, effective := "active", now
	if p.Scope.LiveMode && activeErr == nil {
		status, effective = "pending", now.Add(48*time.Hour)
	}
	if status == "active" && activeErr == nil {
		if err := tx.Model(&active).Update("status", "replaced").Error; err != nil {
			return treasury.View{}, err
		}
		if err := tx.Create(&entity.TreasuryEvent{TreasuryID: active.ID, ActorKeyID: &p.KeyID, Action: "treasury.replaced"}).Error; err != nil {
			return treasury.View{}, err
		}
	}
	row := entity.Treasury{ID: uuid.New(), AccountID: p.Scope.AccountID, Livemode: p.Scope.LiveMode, ChainID: expected.ChainID, Address: challenge.Address, Status: status, EffectiveAt: effective}
	if err := tx.Create(&row).Error; err != nil {
		return treasury.View{}, err
	}
	if err := tx.Create(&entity.TreasuryEvent{TreasuryID: row.ID, ActorKeyID: &p.KeyID, Action: "treasury.created"}).Error; err != nil {
		return treasury.View{}, err
	}
	if err := tx.Model(&challenge).Update("consumed_at", gorm.Expr("CURRENT_TIMESTAMP")).Error; err != nil {
		return treasury.View{}, err
	}
	view := treasuryView(row)
	return view, storeTreasuryResponse(ctx, tx, view)
}

func loadChallengeForAcceptance(tx *gorm.DB, p tenancy.Principal, expected entity.TreasuryChallenge) (entity.TreasuryChallenge, error) {
	var challenge entity.TreasuryChallenge
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND account_id = ? AND livemode = ? AND chain_id = ? AND message = ? AND address = ?", expected.ID, p.Scope.AccountID, p.Scope.LiveMode, expected.ChainID, expected.Message, expected.Address).Take(&challenge).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeInvalid
	}
	if err != nil {
		return entity.TreasuryChallenge{}, err
	}
	if challenge.ConsumedAt != nil {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeUsed
	}
	// Read the database clock after acquiring the row lock so waiting on a
	// concurrent request cannot extend the challenge's validity.
	var checkedAt time.Time
	if err := tx.Raw("SELECT clock_timestamp()").Row().Scan(&checkedAt); err != nil {
		return entity.TreasuryChallenge{}, err
	}
	if err := challengeState(challenge, checkedAt); err != nil {
		return entity.TreasuryChallenge{}, err
	}
	return challenge, nil
}

func ensureNoPendingTreasury(tx *gorm.DB, scope tenancy.Scope, chainID uint64) error {
	var pending entity.Treasury
	result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(treasuryStatusScope, scope.AccountID, scope.LiveMode, chainID, "pending").Find(&pending)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return treasury.ErrChangePending
	}
	return nil
}

func activateDueTreasury(tx *gorm.DB, scope tenancy.Scope, chainID uint64) error {
	var due entity.Treasury
	result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("account_id = ? AND livemode = ? AND chain_id = ? AND status = ? AND effective_at <= CURRENT_TIMESTAMP", scope.AccountID, scope.LiveMode, chainID, "pending").Find(&due)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	var previous entity.Treasury
	result = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(treasuryStatusScope, scope.AccountID, scope.LiveMode, chainID, "active").Find(&previous)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		if err := tx.Model(&previous).Update("status", "replaced").Error; err != nil {
			return err
		}
		if err := tx.Create(&entity.TreasuryEvent{TreasuryID: previous.ID, Action: "treasury.replaced"}).Error; err != nil {
			return err
		}
	}
	if err := tx.Model(&due).Update("status", "active").Error; err != nil {
		return err
	}
	return tx.Create(&entity.TreasuryEvent{TreasuryID: due.ID, Action: "treasury.activated"}).Error
}

func (r *Treasuries) GetTreasury(ctx context.Context, chainID uint64, id uuid.UUID) (treasury.View, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("treasury.read") {
		return treasury.View{}, tenancy.ErrUnauthenticated
	}
	var view treasury.View
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockActiveAccount(tx, p); err != nil {
			return err
		}
		if err := activateDueTreasury(tx, p.Scope, chainID); err != nil {
			return err
		}
		var row entity.Treasury
		err := tx.Where(treasuryScope, p.Scope.AccountID, p.Scope.LiveMode, chainID).First(&row, idCondition, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return treasury.ErrNotFound
		}
		if err != nil {
			return err
		}
		view = treasuryView(row)
		return nil
	})
	return view, err
}

func (r *Treasuries) CancelTreasury(ctx context.Context, chainID uint64, id uuid.UUID) (treasury.View, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return treasury.View{}, err
	}
	var view treasury.View
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		if err := activateDueTreasury(tx, p.Scope, chainID); err != nil {
			return err
		}
		var row entity.Treasury
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(treasuryScope, p.Scope.AccountID, p.Scope.LiveMode, chainID).First(&row, idCondition, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return treasury.ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Status != "pending" {
			return treasury.ErrNotPending
		}
		if err := tx.Model(&row).Update("status", "canceled").Error; err != nil {
			return err
		}
		if err := tx.Create(&entity.TreasuryEvent{TreasuryID: row.ID, ActorKeyID: &p.KeyID, Action: "treasury.canceled"}).Error; err != nil {
			return err
		}
		row.Status = "canceled"
		view = treasuryView(row)
		return storeTreasuryResponse(ctx, tx, view)
	})
	clearFailedClaim(ctx, err)
	return view, err
}

// ActivateDue applies expired pending changes even without merchant traffic.
func (r *Treasuries) ActivateDue(ctx context.Context, chainID uint64, live bool) error {
	var rows []entity.Treasury
	query := r.db.WithContext(ctx).Table("treasuries").Select("treasuries.*").Joins("JOIN accounts ON accounts.id = treasuries.account_id").Where("treasuries.chain_id = ? AND treasuries.livemode = ? AND treasuries.status = ? AND treasuries.effective_at <= CURRENT_TIMESTAMP AND accounts.active = ?", chainID, live, "pending", true)
	if live {
		query = query.Where("accounts.live_enabled = ?", true)
	}
	if err := query.Order("treasuries.effective_at ASC").Limit(100).Find(&rows).Error; err != nil {
		return err
	}
	var failures []error
	for _, row := range rows {
		scope := tenancy.Scope{AccountID: row.AccountID, LiveMode: live}
		err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockActiveAccount(tx, tenancy.Principal{Scope: scope}); err != nil {
				return err
			}
			return activateDueTreasury(tx, scope, chainID)
		})
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r *Treasuries) ListTreasuries(ctx context.Context, chainID uint64, limit int, after, before *uuid.UUID, status string) (treasury.Page, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("treasury.read") {
		return treasury.Page{}, tenancy.ErrUnauthenticated
	}
	if limit < 1 || limit > 100 || (after != nil && before != nil) {
		return treasury.Page{}, treasury.ErrInvalidPage
	}
	if status != "" && status != "active" && status != "pending" && status != "replaced" && status != "canceled" {
		return treasury.Page{}, treasury.ErrInvalidPage
	}
	page := treasury.Page{Data: make([]treasury.View, 0)}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var readErr error
		page, readErr = readTreasuryPage(tx, p, chainID, limit, after, before, status)
		return readErr
	})
	return page, err
}

func readTreasuryPage(tx *gorm.DB, p tenancy.Principal, chainID uint64, limit int, after, before *uuid.UUID, status string) (treasury.Page, error) {
	page := treasury.Page{Data: make([]treasury.View, 0)}
	if err := lockActiveAccount(tx, p); err != nil {
		return page, err
	}
	if err := activateDueTreasury(tx, p.Scope, chainID); err != nil {
		return page, err
	}
	query, err := treasuryPageQuery(tx, p, chainID, after, before)
	if err != nil {
		return page, err
	}
	if status != "" {
		query = query.Where("status = ?", status)
	}
	order := "created_at DESC, id DESC"
	if before != nil {
		order = "created_at ASC, id ASC"
	}
	var rows []entity.Treasury
	if err := query.Order(order).Limit(limit + 1).Find(&rows).Error; err != nil {
		return page, err
	}
	page.HasMore = len(rows) > limit
	if page.HasMore {
		rows = rows[:limit]
	}
	if before != nil {
		slices.Reverse(rows)
	}
	for _, row := range rows {
		page.Data = append(page.Data, treasuryView(row))
	}
	return page, nil
}

func treasuryPageQuery(tx *gorm.DB, p tenancy.Principal, chainID uint64, after, before *uuid.UUID) (*gorm.DB, error) {
	query := tx.Where(treasuryScope, p.Scope.AccountID, p.Scope.LiveMode, chainID)
	cursor := after
	if before != nil {
		cursor = before
	}
	if cursor != nil {
		var anchor entity.Treasury
		err := tx.Select("id", "created_at").Where(treasuryScope, p.Scope.AccountID, p.Scope.LiveMode, chainID).First(&anchor, idCondition, *cursor).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, treasury.ErrInvalidPage
		}
		if err != nil {
			return nil, err
		}
		if before != nil {
			query = query.Where("(created_at, id) > (?, ?)", anchor.CreatedAt, anchor.ID)
		} else {
			query = query.Where("(created_at, id) < (?, ?)", anchor.CreatedAt, anchor.ID)
		}
	}
	return query, nil
}
