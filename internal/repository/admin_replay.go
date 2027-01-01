package repository

import (
	"context"
	"database/sql/driver"

	"gorm.io/gorm"
)

type AdminReplays struct{ db *gorm.DB }

type signatureDigest [32]byte

func (digest signatureDigest) Value() (driver.Value, error) { return digest[:], nil }

func NewAdminReplays(db *gorm.DB) *AdminReplays { return &AdminReplays{db: db} }

// Claim retains signatures beyond the full accepted clock-skew window.
func (r *AdminReplays) Claim(ctx context.Context, digest [32]byte) (bool, error) {
	if err := r.Prune(ctx); err != nil {
		return false, err
	}
	result := r.db.WithContext(ctx).Exec(`INSERT INTO admin_signature_replays (signature_hash, expires_at)
VALUES (?, CURRENT_TIMESTAMP + INTERVAL '24 hours') ON CONFLICT (signature_hash) DO NOTHING`, signatureDigest(digest))
	return result.RowsAffected == 1, result.Error
}

func (r *AdminReplays) Prune(ctx context.Context) error {
	return r.db.WithContext(ctx).Exec(`DELETE FROM admin_signature_replays WHERE signature_hash IN
(SELECT signature_hash FROM admin_signature_replays WHERE expires_at < CURRENT_TIMESTAMP ORDER BY expires_at LIMIT 1000)`).Error
}
