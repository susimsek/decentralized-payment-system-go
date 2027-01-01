package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestAdminReplayClaimsAreAtomicAndBounded(t *testing.T) {
	for _, rows := range []int64{0, 1} {
		payments, mock := mockRepository(t)
		digest := [32]byte{1}
		mock.ExpectExec(`DELETE FROM admin_signature_replays`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO admin_signature_replays`).WithArgs(digest[:]).WillReturnResult(sqlmock.NewResult(0, rows))
		accepted, err := NewAdminReplays(payments.db).Claim(context.Background(), digest)
		if err != nil || accepted != (rows == 1) {
			t.Fatalf("claim = %v, %v", accepted, err)
		}
		mock.ExpectExec(`DELETE FROM admin_signature_replays`).WillReturnResult(sqlmock.NewResult(0, 1))
		if err := NewAdminReplays(payments.db).Prune(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	payments, mock := mockRepository(t)
	failure := errors.New("database down")
	mock.ExpectExec(`DELETE FROM admin_signature_replays`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO admin_signature_replays`).WillReturnError(failure)
	if _, err := NewAdminReplays(payments.db).Claim(context.Background(), [32]byte{}); !errors.Is(err, failure) {
		t.Fatalf("claim failure = %v", err)
	}
}
