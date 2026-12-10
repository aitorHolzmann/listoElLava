package notify_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestBuildWhatsAppURLAndPrompts(t *testing.T) {
	t.Parallel()

	if got := notify.BuildWhatsAppURL("", "hola"); got != "" {
		t.Fatalf("BuildWhatsAppURL empty phone = %q, want empty", got)
	}
	if got := notify.BuildWhatsAppURL("   ", "hola"); got != "" {
		t.Fatalf("BuildWhatsAppURL whitespace phone = %q, want empty", got)
	}
	if got := notify.BuildWhatsAppURL("5491112345678", ""); got != "https://wa.me/5491112345678" {
		t.Fatalf("BuildWhatsAppURL empty message = %q, want %q", got, "https://wa.me/5491112345678")
	}

	msg := notify.OvertimeNudgeMessage("Lavarropas", "Módulo 1", 7)
	wantMsg := "Terminó tu ciclo en Lavarropas (Módulo 1) hace 7 min, ¿podés retirar la ropa?"
	if msg != wantMsg {
		t.Fatalf("OvertimeNudgeMessage = %q, want %q", msg, wantMsg)
	}

	gotURL := notify.BuildWhatsAppURL("5491112345678", msg)
	if !strings.HasPrefix(gotURL, "https://wa.me/5491112345678?text=") {
		t.Fatalf("BuildWhatsAppURL prefix unexpected: %q", gotURL)
	}
	if strings.Contains(gotURL, " ") {
		t.Fatalf("BuildWhatsAppURL contains unescaped space: %q", gotURL)
	}

	withPhone := notify.BuildWhatsAppPrompt("Ana (1A)", "5491112345678", msg)
	if !withPhone.HasPhone || withPhone.URL != gotURL || withPhone.FallbackNotice != "" || withPhone.RecipientPublicLabel != "Ana (1A)" {
		t.Fatalf("BuildWhatsAppPrompt(with phone) = %+v", withPhone)
	}

	noPhone := notify.BuildWhatsAppPrompt("Cora (3C)", "", msg)
	if noPhone.HasPhone || noPhone.URL != "" || noPhone.FallbackNotice != notify.NoPhoneFallbackNotice {
		t.Fatalf("BuildWhatsAppPrompt(no phone) = %+v", noPhone)
	}
}

func TestMessageHelpers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "release",
			got:  notify.ReleaseMessage("Lavarropas", "Módulo 1"),
			want: "Ya liberé el Lavarropas (Módulo 1), es tu turno.",
		},
		{
			name: "cancel",
			got:  notify.CancelMessage("Secarropas", "Módulo 2"),
			want: "Cancelé mi turno en Secarropas (Módulo 2), se adelantó tu turno.",
		},
		{
			name: "overtime_nudge",
			got:  notify.OvertimeNudgeMessage("Lavarropas", "Módulo 1", 5),
			want: "Terminó tu ciclo en Lavarropas (Módulo 1) hace 5 min, ¿podés retirar la ropa?",
		},
		{
			name: "swap_requested",
			got:  notify.SwapRequestedMessage("Módulo 1"),
			want: "Te pedí intercambiar turno en Lavarropas (Módulo 1). Revisalo en la web.",
		},
		{
			name: "swap_accepted",
			got:  notify.SwapAcceptedMessage("Módulo 2"),
			want: "Acepté el intercambio de turno en Lavarropas (Módulo 2).",
		},
		{
			name: "swap_rejected",
			got:  notify.SwapRejectedMessage("Módulo 1"),
			want: "Rechacé el intercambio de turno en Lavarropas (Módulo 1).",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("%s = %q, want %q", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestInAppNotifier_TransactionalPersistenceAndRollback(t *testing.T) {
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
		_ = ctr.Terminate(termCtx)
	})

	connStr, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("conn string: %v", err)
	}
	sqlDB, err := sql.Open("pgx", connStr)
	if err != nil {
		t.Fatalf("open sql db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqlDB, "../../migrations"); err != nil {
		t.Fatalf("goose up: %v", err)
	}
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	t.Cleanup(pool.Close)

	store := db.NewStore(pool)
	authSvc := service.NewAuthService(store, time.Now, "549")
	if err := authSvc.BootstrapAdmin(ctx, "admin@notify.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@notify.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}

	now := time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)
	var notifier notify.Notifier = notify.NewInAppNotifier(store, func() time.Time { return now })
	inApp := notifier.(*notify.InAppNotifier)

	// 1. Rollback in InTx must NOT persist notification.
	rollbackErr := errors.New("abort tx")
	err = store.InTx(ctx, func(q *db.Queries) error {
		if err := inApp.WithQueries(q).Notify(ctx, notify.EventNotification{
			UserID:  adminRow.ID,
			Kind:    "turn_released",
			Message: "should rollback",
		}); err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, adminRow.ID).Scan(&count); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if count != 0 {
		t.Fatalf("notifications count after rollback = %d, want 0", count)
	}

	// 2. Commit persists notification with UTC timestamp.
	err = store.InTx(ctx, func(q *db.Queries) error {
		return inApp.WithQueries(q).Notify(ctx, notify.EventNotification{
			UserID:     adminRow.ID,
			Kind:       "turn_released",
			Message:    notify.ReleaseMessage("Lavarropas", "Módulo 1"),
			OccurredAt: now,
		})
	})
	if err != nil {
		t.Fatalf("commit notification: %v", err)
	}

	var msg string
	if err := pool.QueryRow(ctx, `SELECT message FROM notifications WHERE user_id = $1`, adminRow.ID).Scan(&msg); err != nil {
		t.Fatalf("query notification: %v", err)
	}
	if msg != "Ya liberé el Lavarropas (Módulo 1), es tu turno." {
		t.Fatalf("stored message = %q", msg)
	}
	_ = domain.RoleAdmin
}
