// Package store contains all PostgreSQL access: the experiments table and the
// reconcile claim transaction.
package store

import (
	"context"
	"errors"
	"fmt"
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
	// ErrPending is returned by Save when the named row is still PENDING.
	ErrPending = errors.New("experiment is pending")
	// ErrLocked is returned by Save when the named row cannot be locked immediately.
	ErrLocked = errors.New("experiment is locked")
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

// Save inserts a PENDING experiment or updates the terminal row with the same
// name. The transaction is short and does not span the Litmus call. id is used
// only when inserting. A PENDING row returns ErrPending without being changed.
// A row that cannot be locked immediately returns ErrLocked.
func (s *Store) Save(ctx context.Context, id, name string, spec []byte) (Record, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("begin transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			Rollback(tx)
		}
	}()

	rec, err := s.saveInTx(ctx, tx, id, name, spec)
	if err != nil {
		return Record{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit experiment: %w", err)
	}
	committed = true
	return rec, nil
}

func (s *Store) saveInTx(ctx context.Context, tx pgx.Tx, id, name string, spec []byte) (Record, error) {
	rec, err := lockByName(ctx, tx, name)
	switch {
	case err == nil:
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx, "SAVEPOINT insert_experiment"); err != nil {
			return Record{}, fmt.Errorf("savepoint: %w", err)
		}
		rec, err = insertExperiment(ctx, tx, id, name, spec)
		if err == nil {
			return rec, nil
		}
		if !isUniqueViolation(err) {
			return Record{}, fmt.Errorf("insert experiment: %w", err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT insert_experiment"); err != nil {
			return Record{}, fmt.Errorf("rollback savepoint: %w", err)
		}
		rec, err = lockByName(ctx, tx, name)
		if err != nil {
			return Record{}, lockOrWrap(err)
		}
	default:
		return Record{}, lockOrWrap(err)
	}

	if rec.Status == StatusPending {
		return Record{}, ErrPending
	}
	updated, err := updateExperiment(ctx, tx, rec.ID, name, spec)
	if err != nil {
		return Record{}, fmt.Errorf("update experiment: %w", err)
	}
	return updated, nil
}

func lockByName(ctx context.Context, tx pgx.Tx, name string) (Record, error) {
	var rec Record
	err := tx.QueryRow(ctx, `
		SELECT id::text, name, status::text, created_at, spec
		FROM experiments
		WHERE name = $1
		FOR UPDATE NOWAIT`, name).Scan(&rec.ID, &rec.Name, &rec.Status, &rec.CreatedAt, &rec.Spec)
	return rec, err
}

func insertExperiment(ctx context.Context, tx pgx.Tx, id, name string, spec []byte) (Record, error) {
	var rec Record
	err := tx.QueryRow(ctx, `
		INSERT INTO experiments (id, name, spec)
		VALUES ($1::uuid, $2, $3::jsonb)
		RETURNING id::text, name, status::text, created_at, spec`,
		id, name, string(spec),
	).Scan(&rec.ID, &rec.Name, &rec.Status, &rec.CreatedAt, &rec.Spec)
	return rec, err
}

func updateExperiment(ctx context.Context, tx pgx.Tx, id, name string, spec []byte) (Record, error) {
	var rec Record
	err := tx.QueryRow(ctx, `
		UPDATE experiments
		SET name = $2,
		    spec = $3::jsonb,
		    status = 'PENDING',
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING id::text, name, status::text, created_at, spec`,
		id, name, string(spec),
	).Scan(&rec.ID, &rec.Name, &rec.Status, &rec.CreatedAt, &rec.Spec)
	return rec, err
}

func lockOrWrap(err error) error {
	if isLockNotAvailable(err) {
		return ErrLocked
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("lock experiment: row disappeared after unique violation")
	}
	return fmt.Errorf("lock experiment: %w", err)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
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
