package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
)

func TestProvisionOutputsIssuedKeysOnce(t *testing.T) {
	accountID := uuid.New()
	create := func(_ context.Context, name string, live bool) (entity.Account, []repository.IssuedKey, error) {
		if name != "merchant" || !live {
			t.Fatal("unexpected request")
		}
		return entity.Account{ID: accountID}, []repository.IssuedKey{{Secret: "test-only"}, {LiveMode: true, Secret: "live-only"}}, nil
	}
	var out bytes.Buffer
	if err := provision(context.Background(), &out, create, "merchant", true); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{accountID.String(), "test-only", "live-only"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("missing %s", text)
		}
	}
	if err := provision(context.Background(), failingWriter{}, create, "merchant", true); err == nil {
		t.Fatal("writer failure ignored")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestProvisionErrors(t *testing.T) {
	failure := errors.New("database error")
	create := func(context.Context, string, bool) (entity.Account, []repository.IssuedKey, error) {
		return entity.Account{}, nil, failure
	}
	var out bytes.Buffer
	if err := provision(context.Background(), &out, create, "merchant", false); !errors.Is(err, failure) || out.Len() != 0 {
		t.Fatalf("error = %v", err)
	}
	if err := run(context.Background(), "merchant", "", "", false); err == nil {
		t.Fatal("missing database URL accepted")
	}
}

type fakeOperatorStore struct {
	fail      error
	recovered uuid.UUID
	live      bool
}

func (s *fakeOperatorStore) ProvisionAccount(context.Context, string, bool) (entity.Account, []repository.IssuedKey, error) {
	if s.fail != nil {
		return entity.Account{}, nil, s.fail
	}
	return entity.Account{ID: uuid.New()}, []repository.IssuedKey{{Secret: "created-key"}}, nil
}
func (s *fakeOperatorStore) RecoverAccountKey(_ context.Context, id uuid.UUID, live bool) (repository.IssuedKey, error) {
	s.recovered, s.live = id, live
	if s.fail != nil {
		return repository.IssuedKey{}, s.fail
	}
	return repository.IssuedKey{Secret: "recovered-key"}, nil
}

func TestRunWithOperatorStore(t *testing.T) {
	store := &fakeOperatorStore{}
	closed := false
	open := func(string) (accountStore, func(), error) { return store, func() { closed = true }, nil }
	var out bytes.Buffer
	if err := runWith(context.Background(), &out, open, "merchant", "", "db", false); err != nil || !closed || !strings.Contains(out.String(), "created-key") {
		t.Fatalf("provision: %v", err)
	}
	closed = false
	out.Reset()
	id := uuid.New()
	if err := runWith(context.Background(), &out, open, "", id.String(), "db", true); err != nil || !closed || store.recovered != id || !store.live || !strings.Contains(out.String(), "recovered-key") {
		t.Fatalf("recovery: %v", err)
	}
	if err := runWith(context.Background(), io.Discard, open, "", "bad", "db", false); err == nil {
		t.Fatal("invalid account accepted")
	}
	if err := runWith(context.Background(), io.Discard, open, "name", id.String(), "db", false); err == nil {
		t.Fatal("ambiguous command accepted")
	}
	failure := errors.New("open failed")
	if err := runWith(context.Background(), io.Discard, func(string) (accountStore, func(), error) { return nil, nil, failure }, "", "", "db", false); !errors.Is(err, failure) {
		t.Fatalf("open: %v", err)
	}
	store.fail = failure
	if err := runWith(context.Background(), io.Discard, open, "", id.String(), "db", false); !errors.Is(err, failure) {
		t.Fatalf("recovery error: %v", err)
	}
}
