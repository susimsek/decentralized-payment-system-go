package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

func checkpointRows(state checkpoint.State) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).
		AddRow(state.ChainID, state.Height, state.Hash.Hex(), state.Revision, state.Initialized, state.Frozen)
}

func TestCheckpointLoadCreatesRowOnce(t *testing.T) {
	payments, mock := mockRepository(t)
	store := NewCheckpoint(payments.db, 31337)
	want := checkpoint.State{ChainID: 31337}
	query := `SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 ORDER BY "chain_checkpoints"\."chain_id" LIMIT \$2`
	mock.ExpectQuery(query).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}))
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "chain_checkpoints" .*ON CONFLICT DO NOTHING`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectQuery(query).WithArgs(uint64(31337), 1).WillReturnRows(checkpointRows(want))
	got, err := store.Load(context.Background())
	if err != nil || got != want {
		t.Fatalf("Load() = %#v, %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointCompareAndSetReportsConflicts(t *testing.T) {
	for _, affected := range []int64{0, 1} {
		payments, mock := mockRepository(t)
		store := NewCheckpoint(payments.db, 31337)
		old := checkpoint.State{ChainID: 31337, Revision: 4}
		next := checkpoint.State{ChainID: 31337, Height: 10, Hash: common.HexToHash("0x123"), Initialized: true}
		mock.ExpectBegin()
		mock.ExpectExec(`UPDATE "chain_checkpoints" SET .* WHERE chain_id = \$\d+ AND revision = \$\d+ AND frozen = \$\d+`).WillReturnResult(sqlmock.NewResult(0, affected))
		mock.ExpectCommit()
		applied, err := store.CompareAndSet(context.Background(), old, next)
		if err != nil || applied != (affected == 1) {
			t.Fatalf("CompareAndSet() = %v, %v", applied, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckpointLoadReportsDatabaseError(t *testing.T) {
	payments, mock := mockRepository(t)
	rpcErr := errors.New("database unavailable")
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints"`).WillReturnError(rpcErr)
	if _, err := NewCheckpoint(payments.db, 31337).Load(context.Background()); !errors.Is(err, rpcErr) {
		t.Fatalf("Load() = %v", err)
	}
}

func TestCheckpointInitializationAndUpdateErrors(t *testing.T) {
	dbErr := errors.New("database unavailable")
	payments, mock := mockRepository(t)
	store := NewCheckpoint(payments.db, 31337)
	query := `SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 ORDER BY "chain_checkpoints"\."chain_id" LIMIT \$2`
	mock.ExpectQuery(query).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id"}))
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "chain_checkpoints"`).WillReturnError(dbErr)
	mock.ExpectRollback()
	if _, err := store.Load(context.Background()); !errors.Is(err, dbErr) {
		t.Fatalf("initialization error = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	payments, mock = mockRepository(t)
	store = NewCheckpoint(payments.db, 31337)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE "chain_checkpoints"`).WillReturnError(dbErr)
	mock.ExpectRollback()
	if _, err := store.CompareAndSet(context.Background(), checkpoint.State{}, checkpoint.State{}); !errors.Is(err, dbErr) {
		t.Fatalf("update error = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
