// Package wallet is the wallet service: accounts, balances and the ledger
package wallet

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackie4an/payments/internal/platform/apperr"
	"github.com/jackie4an/payments/internal/wallet/walletdb"
)

// The generated models double as our domain types for now. The aliases mean
// callers only ever import package wallet, never walletdb
type (
	Account        = walletdb.Account
	AccountBalance = walletdb.AccountBalance
	Entry          = walletdb.Entry
	NewAccount     = walletdb.CreateAccountParams
	NewEntry       = walletdb.CreateEntryParams
	Direction      = walletdb.EntryDirection
	Kind           = walletdb.AccountKind
)

const (
	Debit  = walletdb.EntryDirectionDebit
	Credit = walletdb.EntryDirectionCredit

	KindWallet = walletdb.AccountKindWallet
	KindSystem = walletdb.AccountKindSystem
)

// ErrAccountNotFound is returned when an account doesn't exist. It wraps
// apperr.ErrNotFound, so the HTTP layer answers with 404
var ErrAccountNotFound = fmt.Errorf("account %w", apperr.ErrNotFound)

// ErrAccountExists is returned when an account would break a uniqueness rule:
// one wallet per owner and currency, one system per name and currency
var ErrAccountExists = fmt.Errorf("%w: account already exists", apperr.ErrConflict)

// Store is the wallet's data access layer, often called a repository. It wraps
// the sqlc queries, and owns database transactions
type Store struct {
	pool *pgxpool.Pool
	q    *walletdb.Queries
	tx   pgx.Tx // set by WithTx
}

// NewStore returns a Store that runs its queries in pool
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: walletdb.New(pool)}
}

// WithTx returns a Store that runs everything insisde tx, a transaction that
// belongs to the caller: ther caller commits it, and retries it
func (s *Store) WithTx(tx pgx.Tx) *Store {
	return &Store{pool: s.pool, q: s.q.WithTx(tx), tx: tx}
}

// CreateAccount opens a new account. OwnerID is nil for system accounts
func (s *Store) CreateAccount(ctx context.Context, a NewAccount) (Account, error) {
	acc, err := s.q.CreateAccount(ctx, a)
	if isUniqueViolation(err) {
		return Account{}, ErrAccountExists
	}
	if err != nil {
		return Account{}, fmt.Errorf("create account: %w", err)
	}
	return acc, nil
}

// SystemAccount returns one of our own accounts by name and currency, like the
// settlement account for USD
func (s *Store) SystemAccount(ctx context.Context, name, currency string) (Account, error) {
	acc, err := s.q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
		Name:     name,
		Currency: currency,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("get system account %s %s: %w", name, currency, err)
	}
	return acc, nil
}

// Account returns the account with given id
func (s *Store) Account(ctx context.Context, id uuid.UUID) (Account, error) {
	acc, err := s.q.GetAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("get account %s: %w", id, err)
	}
	return acc, nil
}

// Balance returns an account's balance, derived from its entries by the
// account_balances view. Amounts are minor units of the account's currency
func (s *Store) Balance(ctx context.Context, id uuid.UUID) (AccountBalance, error) {
	b, err := s.q.GetAccountBalance(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccountBalance{}, ErrAccountNotFound
	}
	if err != nil {
		return AccountBalance{}, fmt.Errorf("get balance %s: %w", id, err)
	}
	return b, nil
}

// Entries returns a page of an account's entries, newest first. Pass 0 as
// before for the first page, then the id of the last entry you received
func (s *Store) Entries(
	ctx context.Context,
	id uuid.UUID,
	before int64,
	limit int32,
) ([]Entry, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	entries, err := s.q.ListEntriesByAccount(ctx, walletdb.ListEntriesByAccountParams{
		AccountID: id,
		BeforeID:  before,
		PageSize:  limit,
	})
	if err != nil {
		return []Entry{}, fmt.Errorf("list entries %s: %w", id, err)
	}
	return entries, nil
}

func (s *Store) ListAccounts(ctx context.Context, ownerID uuid.UUID) ([]Account, error) {
	accs, err := s.q.ListAccountByOwner(ctx, ownerID)
	if err != nil {
		return []Account{}, fmt.Errorf("list wallets %s: %w", ownerID, err)
	}

	if len(accs) == 0 {
		return []Account{}, ErrAccountNotFound
	}

	return accs, nil
}

// isUniqueViolation reports whether err is Postgres rejecting a duplicate
func isUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505" // unique_violation
}
