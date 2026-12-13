package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// integrationStore connects to TEST_DATABASE_URL, which MUST point to a
// disposable database: the helper drops the res-code tables before applying
// the SQL schema.
func integrationStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	for _, statement := range []string{
		`DROP TABLE IF EXISTS experiments`,
		`DROP TYPE IF EXISTS experiment_status`,
		`DROP TABLE IF EXISTS schema_migrations`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("reset schema: %v", err)
		}
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}

	applySchema(t, dsn)
	st, err := Open(ctx, dsn, 5)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	return st, dsn
}

// applySchema executes the same SQL that the Liquibase changeset runs, using
// the simple protocol because the file contains multiple statements.
func applySchema(t *testing.T, dsn string) {
	t.Helper()
	body, err := os.ReadFile("../../migrations/0001_init.sql")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
}

func insertRow(t *testing.T, st *Store, id string, key *string) {
	t.Helper()
	if _, err := st.Insert(context.Background(), id, "test", []byte(`{"name":"test"}`), key); err != nil {
		t.Fatalf("insert %s: %v", id, err)
	}
}

func TestClaimSkipsLockedRows(t *testing.T) {
	st, dsn := integrationStore(t)
	ctx := context.Background()

	insertRow(t, st, "11111111-1111-4111-8111-111111111111", nil)
	time.Sleep(2 * time.Millisecond)
	insertRow(t, st, "22222222-2222-4222-8222-222222222222", nil)

	other, err := Open(ctx, dsn, 5)
	if err != nil {
		t.Fatalf("open second store: %v", err)
	}
	defer other.Close()

	tx1, row1, err := st.Claim(ctx)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	defer Rollback(tx1)
	if row1.ID != "11111111-1111-4111-8111-111111111111" {
		t.Errorf("first claimed = %s", row1.ID)
	}

	tx2, row2, err := other.Claim(ctx)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	defer Rollback(tx2)
	if row2.ID != "22222222-2222-4222-8222-222222222222" {
		t.Errorf("second claimed = %s; the locked row must be skipped", row2.ID)
	}
}

func TestRollbackLeavesRowPending(t *testing.T) {
	st, _ := integrationStore(t)
	ctx := context.Background()
	insertRow(t, st, "11111111-1111-4111-8111-111111111111", nil)

	tx, row, err := st.Claim(ctx)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	Rollback(tx)

	tx, again, err := st.Claim(ctx)
	if err != nil {
		t.Fatalf("claim after rollback: %v", err)
	}
	defer Rollback(tx)
	if again.ID != row.ID {
		t.Errorf("reclaimed = %s, want %s", again.ID, row.ID)
	}
}

func TestStatusCommitRemovesFromClaimable(t *testing.T) {
	st, dsn := integrationStore(t)
	ctx := context.Background()
	insertRow(t, st, "11111111-1111-4111-8111-111111111111", nil)

	tx, row, err := st.Claim(ctx)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := st.SetStatus(ctx, tx, row.ID, StatusReconciled); err != nil {
		t.Fatalf("set status: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if _, _, err := st.Claim(ctx); !errors.Is(err, ErrNoClaimable) {
		t.Fatalf("claim returned %v, want ErrNoClaimable", err)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	var status string
	if err := conn.QueryRow(ctx,
		`SELECT status::text FROM experiments WHERE id = $1::uuid`,
		row.ID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != StatusReconciled {
		t.Errorf("status = %q", status)
	}
}

func TestIdempotency(t *testing.T) {
	st, _ := integrationStore(t)
	ctx := context.Background()
	key := "idem-key"

	first, err := st.Insert(ctx, "11111111-1111-4111-8111-111111111111", "test", []byte(`{"name":"one"}`), &key)
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if _, err := st.Insert(ctx, "22222222-2222-4222-8222-222222222222", "test", []byte(`{"name":"two"}`), &key); !errors.Is(err, ErrDuplicateIdempotencyKey) {
		t.Fatalf("duplicate insert error = %v", err)
	}

	existing, err := st.GetByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("get by key: %v", err)
	}
	if existing.ID != first.ID {
		t.Errorf("existing id = %s", existing.ID)
	}

	if _, err := st.Insert(ctx, "22222222-2222-4222-8222-222222222222", "test", []byte(`{"name":"two"}`), nil); err != nil {
		t.Fatalf("insert without key: %v", err)
	}
	if _, err := st.Insert(ctx, "33333333-3333-4333-8333-333333333333", "test", []byte(`{"name":"three"}`), nil); err != nil {
		t.Fatalf("second insert without key: %v", err)
	}
}
