// payment-admin performs account provisioning from a trusted operator environment.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type accountStore interface {
	ProvisionAccount(context.Context, string, bool) (entity.Account, []repository.IssuedKey, error)
	RecoverAccountKey(context.Context, uuid.UUID, bool) (repository.IssuedKey, error)
}

func openStore(databaseURL string) (accountStore, func(), error) {
	db, err := gorm.Open(postgres.Open(databaseURL), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, err
	}
	credentials := repository.NewCredentials(db)
	return credentials, func() { credentials.Close(); _ = sqlDB.Close() }, nil
}

func run(ctx context.Context, name, account, databaseURL string, live bool) error {
	return runWith(ctx, os.Stdout, openStore, name, account, databaseURL, live)
}

func runWith(ctx context.Context, out io.Writer, open func(string) (accountStore, func(), error), name, account, databaseURL string, live bool) error {
	if databaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if account != "" && name != "" {
		return fmt.Errorf("use either account recovery or a new account name")
	}
	var id uuid.UUID
	if account != "" {
		var err error
		id, err = uuid.Parse(account)
		if err != nil || id == uuid.Nil {
			return fmt.Errorf("invalid account ID")
		}
	}
	store, closeStore, err := open(databaseURL)
	if err != nil {
		return err
	}
	defer closeStore()
	if account != "" {
		key, err := store.RecoverAccountKey(ctx, id, live)
		if err != nil {
			return fmt.Errorf("recover account key: %w", err)
		}
		_, err = fmt.Fprintf(out, "Recovery secret key (shown once): %s\n", key.Secret)
		return err
	}
	return provision(ctx, out, store.ProvisionAccount, name, live)
}

func provision(ctx context.Context, out io.Writer, create func(context.Context, string, bool) (entity.Account, []repository.IssuedKey, error), name string, live bool) error {
	account, keys, err := create(ctx, name, live)
	if err != nil {
		return fmt.Errorf("provision account: %w", err)
	}
	if _, err := fmt.Fprintf(out, "Account ID: %s\n", account.ID); err != nil {
		return err
	}
	for _, key := range keys {
		mode := "test"
		if key.LiveMode {
			mode = "live"
		}
		if _, err := fmt.Fprintf(out, "%s secret key (shown once): %s\n", mode, key.Secret); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	name := flag.String("name", "", "account name")
	live := flag.Bool("live", false, "enable live mode or recover its key")
	account := flag.String("account", "", "existing account ID for key recovery")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := run(ctx, *name, *account, os.Getenv("DATABASE_URL"), *live); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
