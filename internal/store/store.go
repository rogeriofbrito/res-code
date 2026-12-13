// Package store contains all PostgreSQL access: schema migrations, the
// experiments table, and the reconcile claim transaction.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Experiment statuses (spec §5.2).
const (
	StatusPending    = "PENDING"
	StatusReconciled = "RECONCILED"
	StatusFailed     = "FAILED"
)

var (
	// ErrNoClaimable is returned by Claim when no PENDING row is available.
	ErrNoClaimable = errors.New("no claimable experiment")
	// ErrDuplicateIdempotencyKey is returned by Insert when the unique
	// idempotency key already exists.
	ErrDuplicateIdempotencyKey = errors.New("idempotency key already exists")
	// ErrNotFound is returned when a lookup finds no row.
	ErrNotFound = errors.New("record not found")
)

// Store owns the PostgreSQL connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Record is an experiments row.
type Record struct {
	ID        string
	Name      string
	Status    string
	CreatedAt time.Time
	Spec      []byte
}

// Claimed is the subset of the row needed to reconcile an experiment.
type Claimed struct {
	ID   string
	Name string
	Spec []byte
}

// Tx is the transaction surface used by the conciliator.
type Tx interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Open creates the connection pool and verifies connectivity.
func Open(ctx context.Context, dsn string, maxConns int32) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// Do not wrap the parser error: it can echo the connection string.
		return nil, errors.New("DATABASE_URL is not a valid PostgreSQL connection string")
	}
	cfg.MaxConns = maxConns

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases the connection pool.
func (s *Store) Close() {
	s.pool.Close()
}

// Insert stores a new PENDING experiment and returns the persisted row.
func (s *Store) Insert(ctx context.Context, id, name string, spec []byte, idempotencyKey *string) (Record, error) {
	var key any
	if idempotencyKey != nil {
		key = *idempotencyKey
	}

	var rec Record
	err := s.pool.QueryRow(ctx, `
		INSERT INTO experiments (id, idempotency_key, name, spec)
		VALUES ($1::uuid, $2, $3, $4::jsonb)
		RETURNING id::text, name, status::text, created_at, spec`,
		id, key, name, string(spec),
	).Scan(&rec.ID, &rec.Name, &rec.Status, &rec.CreatedAt, &rec.Spec)
	if err != nil {
		if isIdempotencyViolation(err) {
			return Record{}, ErrDuplicateIdempotencyKey
		}
		return Record{}, fmt.Errorf("insert experiment: %w", err)
	}
	return rec, nil
}

// GetByIdempotencyKey returns the row that owns key.
func (s *Store) GetByIdempotencyKey(ctx context.Context, key string) (Record, error) {
	var rec Record
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, name, status::text, created_at, spec
		FROM experiments
		WHERE idempotency_key = $1`, key,
	).Scan(&rec.ID, &rec.Name, &rec.Status, &rec.CreatedAt, &rec.Spec)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("get experiment by idempotency key: %w", err)
	}
	return rec, nil
}

// Claim starts a transaction and locks the oldest PENDING row with
// FOR UPDATE SKIP LOCKED (spec §5.3). The caller owns the transaction and must
// either Commit or Rollback it. When no row is available the transaction is
// rolled back and ErrNoClaimable is returned.
func (s *Store) Claim(ctx context.Context) (Tx, *Claimed, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("begin transaction: %w", err)
	}

	var row Claimed
	err = tx.QueryRow(ctx, `
		SELECT id::text, name, spec
		FROM experiments
		WHERE status = 'PENDING'
		ORDER BY created_at
		LIMIT 1
		FOR UPDATE SKIP LOCKED`,
	).Scan(&row.ID, &row.Name, &row.Spec)
	if errors.Is(err, pgx.ErrNoRows) {
		Rollback(tx)
		return nil, nil, ErrNoClaimable
	}
	if err != nil {
		Rollback(tx)
		return nil, nil, fmt.Errorf("claim experiment: %w", err)
	}
	return tx, &row, nil
}

// SetStatus updates the terminal state of a claimed experiment inside tx.
func (s *Store) SetStatus(ctx context.Context, tx Tx, id, status string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE experiments
		SET status = $2::experiment_status,
		    updated_at = now()
		WHERE id = $1::uuid`,
		id, status)
	if err != nil {
		return fmt.Errorf("update experiment status: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update experiment status: expected 1 row, got %d", tag.RowsAffected())
	}
	return nil
}

// Rollback rolls tx back even when the caller's context is already canceled.
func Rollback(tx Tx) {
	if tx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func isIdempotencyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		pgErr.Code == "23505" &&
		strings.Contains(pgErr.ConstraintName, "idempotency")
}
