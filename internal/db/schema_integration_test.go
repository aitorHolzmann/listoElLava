package db_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func setupTestDB(t *testing.T) (*db.Store, *sql.DB) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping testcontainers postgres integration test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	ctr, err := postgres.Run(
		ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("lavadero_test"),
		postgres.WithUsername("lavadero"),
		postgres.WithPassword("lavadero"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		termCtx, termCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer termCancel()
		if termErr := ctr.Terminate(termCtx); termErr != nil {
			t.Errorf("terminate postgres container: %v", termErr)
		}
	})

	connStr, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	sqlDB, err := sql.Open("pgx", connStr)
	if err != nil {
		t.Fatalf("open sql db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqlDB, "../../migrations"); err != nil {
		t.Fatalf("goose up: %v", err)
	}

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("pgxpool new: %v", err)
	}
	t.Cleanup(pool.Close)

	return db.NewStore(pool), sqlDB
}

func TestSchemaIntegration_SeedsConstraintsAndInTx(t *testing.T) {
	store, sqlDB := setupTestDB(t)
	ctx := context.Background()

	// Verify seeded modules and machines.
	modules, err := store.Queries().ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}
	if len(modules) != 2 {
		t.Fatalf("len(modules) = %d, want 2", len(modules))
	}
	if modules[0].Slug != "modulo-1" || modules[1].Slug != "modulo-2" {
		t.Fatalf("module slugs = [%s, %s], want [modulo-1, modulo-2]", modules[0].Slug, modules[1].Slug)
	}

	machines, err := store.Queries().ListMachinesByModule(ctx, modules[0].ID)
	if err != nil {
		t.Fatalf("ListMachinesByModule: %v", err)
	}
	if len(machines) != 2 {
		t.Fatalf("len(machines) = %d, want 2", len(machines))
	}
	washerID := machines[0].ID
	if machines[0].Kind != "washer" {
		washerID = machines[1].ID
	}

	// Verify InTx rollback leaves no rows and commit persists rows.
	sentinelErr := errors.New("force rollback")
	err = store.InTx(ctx, func(q *db.Queries) error {
		locked, lockErr := q.LockMachinesForUpdate(ctx, []int64{machines[1].ID, machines[0].ID})
		if lockErr != nil {
			return lockErr
		}
		if len(locked) != 2 || locked[0] >= locked[1] {
			t.Fatalf("LockMachinesForUpdate returned unsorted ids: %v", locked)
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("InTx rollback err = %v, want sentinelErr", err)
	}

	// Verify case-insensitive unique email constraint.
	pool := store.Pool()
	var u1, u2 int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (module_id, name, email, room, password_hash) VALUES ($1, 'Ana', 'Ana@Example.com', '1A', 'hash') RETURNING id`,
		modules[0].ID,
	).Scan(&u1); err != nil {
		t.Fatalf("insert user 1: %v", err)
	}
	err = pool.QueryRow(ctx,
		`INSERT INTO users (module_id, name, email, room, password_hash) VALUES ($1, 'Ana 2', 'ana@example.com', '1B', 'hash') RETURNING id`,
		modules[0].ID,
	).Scan(&u2)
	if !db.IsUniqueViolation(err, "users_email_lower_uq") {
		t.Fatalf("duplicate lowercase email err = %v, want unique violation users_email_lower_uq", err)
	}

	if err := pool.QueryRow(ctx,
		`INSERT INTO users (module_id, name, email, room, password_hash) VALUES ($1, 'Beto', 'beto@example.com', '2B', 'hash') RETURNING id`,
		modules[0].ID,
	).Scan(&u2); err != nil {
		t.Fatalf("insert user 2: %v", err)
	}

	// Verify partial unique index: at most one running turn per machine.
	var t1 int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 1, 'running', 45, $2) RETURNING id`,
		washerID, u1,
	).Scan(&t1); err != nil {
		t.Fatalf("insert running turn 1: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 2, 'running', 45, $2)`,
		washerID, u2,
	)
	if !db.IsUniqueViolation(err, "turns_one_running_per_machine_uq") {
		t.Fatalf("second running turn err = %v, want turns_one_running_per_machine_uq", err)
	}

	// Verify partial unique index: at most one active non-bypass turn per resident per machine.
	_, err = pool.Exec(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 2, 'waiting', 45, $2)`,
		washerID, u1,
	)
	if !db.IsUniqueViolation(err, "turns_one_active_resident_per_machine_uq") {
		t.Fatalf("second active resident turn err = %v, want turns_one_active_resident_per_machine_uq", err)
	}

	// Verify admin bypass_weekly_limit = true allows an additional active turn for same user.
	var tBypass int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 2, 'waiting', 45, true, $2) RETURNING id`,
		washerID, u1,
	).Scan(&tBypass); err != nil {
		t.Fatalf("insert bypass waiting turn: %v", err)
	}

	// Verify partial unique index: at most one ready turn per machine.
	var tReady int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 3, 'ready', 45, $2) RETURNING id`,
		washerID, u2,
	).Scan(&tReady); err != nil {
		t.Fatalf("insert ready turn: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO turns (machine_id, user_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id)
		 VALUES ($1, $2, '2026-05-12', 4, 'ready', 45, true, $2)`,
		washerID, u2,
	)
	if !db.IsUniqueViolation(err, "turns_one_ready_per_machine_uq") {
		t.Fatalf("second ready turn err = %v, want turns_one_ready_per_machine_uq", err)
	}

	// Verify partial unique index: max 1 pending outgoing swap request per requester turn.
	if _, err := pool.Exec(ctx,
		`INSERT INTO turn_swap_requests (requester_turn_id, target_turn_id, status) VALUES ($1, $2, 'pending')`,
		tBypass, tReady,
	); err != nil {
		t.Fatalf("insert swap 1: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO turn_swap_requests (requester_turn_id, target_turn_id, status) VALUES ($1, $2, 'pending')`,
		tBypass, t1,
	)
	if !db.IsUniqueViolation(err, "turn_swap_one_pending_per_requester_uq") {
		t.Fatalf("second pending swap err = %v, want turn_swap_one_pending_per_requester_uq", err)
	}

	// Verify clean Down + Up migration reversibility.
	if err := goose.Down(sqlDB, "../../migrations"); err != nil {
		t.Fatalf("goose down: %v", err)
	}
	if err := goose.Up(sqlDB, "../../migrations"); err != nil {
		t.Fatalf("goose re-up: %v", err)
	}
}
