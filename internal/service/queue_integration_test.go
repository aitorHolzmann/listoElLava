package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{now: t}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func mustLoadBA(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	return loc
}

func seedQueueUsers(t *testing.T, store *db.Store) (mod1 domain.Module, mod2 domain.Module, u1, u2, u3, uMod2, admin domain.User) {
	t.Helper()
	ctx := context.Background()
	adminSvc := service.NewAdminUserService(store, time.Now, "549")
	mods, err := adminSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}
	mod1, mod2 = mods[0], mods[1]

	authSvc := service.NewAuthService(store, time.Now, "549")
	if err := authSvc.BootstrapAdmin(ctx, "admin@queue.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@queue.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin = domain.User{
		ID:       adminRow.ID,
		ModuleID: adminRow.ModuleID,
		Name:     adminRow.Name,
		Email:    adminRow.Email,
		Room:     adminRow.Room,
		Role:     domain.RoleAdmin,
		Active:   adminRow.Active,
	}

	var errCreate error
	u1, _, errCreate = adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana", Email: "ana@queue.test", ModuleID: mod1.ID, Room: "1A", Phone: "11 1111 1111", Role: domain.RoleResident,
	})
	if errCreate != nil {
		t.Fatalf("create u1: %v", errCreate)
	}
	u2, _, errCreate = adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto", Email: "beto@queue.test", ModuleID: mod1.ID, Room: "2B", Phone: "11 2222 2222", Role: domain.RoleResident,
	})
	if errCreate != nil {
		t.Fatalf("create u2: %v", errCreate)
	}
	u3, _, errCreate = adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Cora", Email: "cora@queue.test", ModuleID: mod1.ID, Room: "3C", Role: domain.RoleResident,
	})
	if errCreate != nil {
		t.Fatalf("create u3: %v", errCreate)
	}
	uMod2, _, errCreate = adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Diego", Email: "diego@queue.test", ModuleID: mod2.ID, Room: "4D", Role: domain.RoleResident,
	})
	if errCreate != nil {
		t.Fatalf("create uMod2: %v", errCreate)
	}
	return mod1, mod2, u1, u2, u3, uMod2, admin
}

func TestQueueService_BookingCouplingAndQuota(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	// Tuesday 2026-05-12 06:30 BA
	clk := newFakeClock(time.Date(2026, 5, 12, 6, 30, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, mod2, u1, u2, _, uMod2, _ := seedQueueUsers(t, store)

	// 1. Cross-module booking forbidden.
	if _, err := qSvc.BookWasher(ctx, uMod2, mod1.Slug); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("cross-module BookWasher err = %v, want ErrForbidden", err)
	}

	// 2. Book at 06:30 -> creates waiting washer + waiting linked dryer.
	book1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("BookWasher u1: %v", err)
	}
	if book1.WasherTurn.Status != domain.StatusWaiting {
		t.Fatalf("washer status at 06:30 = %s, want waiting", book1.WasherTurn.Status)
	}
	if book1.DryerTurn.Status != domain.StatusWaiting {
		t.Fatalf("dryer status at 06:30 = %s, want waiting", book1.DryerTurn.Status)
	}
	if book1.DryerTurn.LinkedTurnID == nil || *book1.DryerTurn.LinkedTurnID != book1.WasherTurn.ID {
		t.Fatalf("dryer LinkedTurnID = %v, want %d", book1.DryerTurn.LinkedTurnID, book1.WasherTurn.ID)
	}

	// Verify turn_created events recorded for both.
	wEvents, err := store.Queries().ListTurnEventsByTurn(ctx, &book1.WasherTurn.ID)
	if err != nil || len(wEvents) != 1 || wEvents[0].EventType != string(domain.EventTurnCreated) {
		t.Fatalf("washer events = %+v (err=%v), want 1 turn_created", wEvents, err)
	}
	dEvents, err := store.Queries().ListTurnEventsByTurn(ctx, &book1.DryerTurn.ID)
	if err != nil || len(dEvents) != 1 || dEvents[0].EventType != string(domain.EventTurnCreated) {
		t.Fatalf("dryer events = %+v (err=%v), want 1 turn_created", dEvents, err)
	}

	// 3. Advance clock to 08:00 -> GetModuleQueue auto-promotes washer to ready, keeps dryer waiting.
	clk.Set(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))
	mv, err := qSvc.GetModuleQueue(ctx, mod1.Slug)
	if err != nil {
		t.Fatalf("GetModuleQueue: %v", err)
	}
	if len(mv.Washer.Turns) != 1 || mv.Washer.Turns[0].Turn.Status != domain.StatusReady {
		t.Fatalf("washer turns at 08:00 = %+v, want 1 ready turn", mv.Washer.Turns)
	}
	if mv.Washer.Turns[0].PublicLabel != "Ana (1A)" {
		t.Fatalf("PublicLabel = %q, want %q", mv.Washer.Turns[0].PublicLabel, "Ana (1A)")
	}
	if len(mv.Dryer.Turns) != 1 || mv.Dryer.Turns[0].Turn.Status != domain.StatusWaiting {
		t.Fatalf("dryer turns at 08:00 = %+v, want 1 waiting turn", mv.Dryer.Turns)
	}

	// 4. Same user cannot book again (ErrAlreadyQueuedOnMachine).
	if _, err := qSvc.BookWasher(ctx, u1, mod1.Slug); !errors.Is(err, domain.ErrAlreadyQueuedOnMachine) {
		t.Fatalf("duplicate BookWasher err = %v, want ErrAlreadyQueuedOnMachine", err)
	}

	// 5. Disable dryer in mod1 -> booking washer by u2 still auto-enrolls linked dryer!
	dryer1, err := store.Queries().GetMachineByModuleAndKind(ctx, db.GetMachineByModuleAndKindParams{
		ModuleID: mod1.ID,
		Kind:     string(domain.KindDryer),
	})
	if err != nil {
		t.Fatalf("get dryer1: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = false WHERE id = $1`, dryer1.ID); err != nil {
		t.Fatalf("disable dryer1: %v", err)
	}
	book2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("BookWasher u2 with disabled dryer: %v", err)
	}
	if book2.DryerTurn.LinkedTurnID == nil || *book2.DryerTurn.LinkedTurnID != book2.WasherTurn.ID {
		t.Fatalf("expected linked dryer turn even when dryer disabled")
	}

	// 6. u2 cancels washer -> cascades to disabled dryer and refunds u2 weekly quota!
	if _, err := qSvc.CancelTurn(ctx, u2, book2.WasherTurn.ID); err != nil {
		t.Fatalf("CancelTurn u2: %v", err)
	}
	cascadedDryer, err := store.Queries().GetTurnByID(ctx, book2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("get cascaded dryer: %v", err)
	}
	if cascadedDryer.Status != string(domain.StatusCancelled) || cascadedDryer.CloseReason == nil || *cascadedDryer.CloseReason != string(domain.CloseCascadeFromWasher) {
		t.Fatalf("cascaded dryer = (%s, %v), want (cancelled, cascade_from_washer)", cascadedDryer.Status, cascadedDryer.CloseReason)
	}

	// u2 can rebook same week because cancel refunded quota!
	book2Again, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("u2 rebook after cancel: %v", err)
	}
	_ = book2Again

	// 7. Cutoff check in mod2: 19:59 allowed, 20:00 rejected.
	clk.Set(time.Date(2026, 5, 12, 19, 59, 0, 0, loc))
	if _, err := qSvc.BookWasher(ctx, uMod2, mod2.Slug); err != nil {
		t.Fatalf("BookWasher at 19:59 err = %v, want nil", err)
	}
	// Cancel uMod2 turn so quota is free, then try at 20:00.
	mv2, err := qSvc.GetModuleQueue(ctx, mod2.Slug)
	if err != nil {
		t.Fatalf("GetModuleQueue mod2: %v", err)
	}
	if _, err := qSvc.CancelTurn(ctx, uMod2, mv2.Washer.Turns[0].Turn.ID); err != nil {
		t.Fatalf("cancel uMod2: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 20, 0, 0, 0, loc))
	if _, err := qSvc.BookWasher(ctx, uMod2, mod2.Slug); !errors.Is(err, domain.ErrCutoffExceeded) {
		t.Fatalf("BookWasher at 20:00 err = %v, want ErrCutoffExceeded", err)
	}

	// 8. Weekend rejected.
	clk.Set(time.Date(2026, 5, 16, 10, 0, 0, 0, loc)) // Saturday
	if _, err := qSvc.BookWasher(ctx, uMod2, mod2.Slug); !errors.Is(err, domain.ErrOutsideOperatingDays) {
		t.Fatalf("Saturday BookWasher err = %v, want ErrOutsideOperatingDays", err)
	}
}

func TestQueueService_StartReleaseAndLinkedDryer(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 7, 50, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, u2, _, _, _ := seedQueueUsers(t, store)

	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("BookWasher u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("BookWasher u2: %v", err)
	}

	// Cannot start before 08:00.
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); !errors.Is(err, domain.ErrMachineNotOpenYet) {
		t.Fatalf("StartTurn before 08:00 err = %v, want ErrMachineNotOpenYet", err)
	}

	// At 08:05, u1 starts washer.
	clk.Set(time.Date(2026, 5, 12, 8, 5, 0, 0, loc))
	start1, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("StartTurn u1 at 08:05: %v", err)
	}
	if start1.StartedTurn.Status != domain.StatusRunning {
		t.Fatalf("StartedTurn status = %s, want running", start1.StartedTurn.Status)
	}

	// u1 releases early at 08:25 -> promotes u2 washer AND u1 linked dryer!
	clk.Set(time.Date(2026, 5, 12, 8, 25, 0, 0, loc))
	rel1, err := qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("ReleaseTurn u1: %v", err)
	}
	if rel1.ReleasedTurn.Status != domain.StatusCompleted || rel1.ReleasedTurn.CloseReason == nil || *rel1.ReleasedTurn.CloseReason != domain.CloseOwnerReleased {
		t.Fatalf("ReleasedTurn = (%s, %v), want (completed, owner_released)", rel1.ReleasedTurn.Status, rel1.ReleasedTurn.CloseReason)
	}
	if rel1.NextTurn == nil || rel1.NextTurn.Turn.ID != b2.WasherTurn.ID || rel1.NextTurn.Turn.Status != domain.StatusReady {
		t.Fatalf("ReleaseResult.NextTurn = %+v, want u2 washer ready", rel1.NextTurn)
	}

	// u1's linked dryer must now be ready!
	d1, err := store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("get dryer1: %v", err)
	}
	if d1.Status != string(domain.StatusReady) {
		t.Fatalf("u1 linked dryer status = %s, want ready", d1.Status)
	}

	// u1's weekly quota is now used (completed turn counts).
	if _, err := qSvc.BookWasher(ctx, u1, mod1.Slug); !errors.Is(err, domain.ErrWeeklyQuotaExceeded) {
		t.Fatalf("u1 rebook after completed turn err = %v, want ErrWeeklyQuotaExceeded", err)
	}

	// Disable dryer -> u1 cannot start, release, or cancel dryer directly.
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = false WHERE id = $1`, b1.DryerTurn.MachineID); err != nil {
		t.Fatalf("disable dryer: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1.DryerTurn.ID); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("start disabled dryer err = %v, want ErrMachineDisabled", err)
	}
	if _, err := qSvc.CancelTurn(ctx, u1, b1.DryerTurn.ID); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("cancel disabled dryer err = %v, want ErrMachineDisabled", err)
	}

	// Re-enable dryer and test linked dryer promotion via washer overtime!
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = true WHERE id = $1`, b1.DryerTurn.MachineID); err != nil {
		t.Fatalf("re-enable dryer: %v", err)
	}
	// Cancel u1's dryer so u2's dryer is front of dryer queue.
	if _, err := qSvc.CancelTurn(ctx, u1, b1.DryerTurn.ID); err != nil {
		t.Fatalf("cancel u1 dryer: %v", err)
	}
	// u2 starts washer at 08:30.
	clk.Set(time.Date(2026, 5, 12, 8, 30, 0, 0, loc))
	if _, err := qSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("StartTurn u2: %v", err)
	}
	// At 09:15 (45m elapsed -> overtime), GetModuleQueue promotes u2's linked dryer to ready!
	clk.Set(time.Date(2026, 5, 12, 9, 15, 0, 0, loc))
	mv, err := qSvc.GetModuleQueue(ctx, mod1.Slug)
	if err != nil {
		t.Fatalf("GetModuleQueue at overtime: %v", err)
	}
	if len(mv.Dryer.Turns) != 1 || mv.Dryer.Turns[0].Turn.Status != domain.StatusReady {
		t.Fatalf("u2 linked dryer at washer overtime = %+v, want ready", mv.Dryer.Turns)
	}
}

func TestQueueService_OvertimeTakeover(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, u2, u3, _, _ := seedQueueUsers(t, store)

	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	b3, err := qSvc.BookWasher(ctx, u3, mod1.Slug)
	if err != nil {
		t.Fatalf("book u3: %v", err)
	}

	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start u1: %v", err)
	}

	// Insert a pending swap on b2 to verify takeover cancels it.
	if _, err := store.Pool().Exec(ctx,
		`INSERT INTO turn_swap_requests (requester_turn_id, target_turn_id, status) VALUES ($1, $2, 'pending')`,
		b2.WasherTurn.ID, b3.WasherTurn.ID,
	); err != nil {
		t.Fatalf("insert pending swap: %v", err)
	}

	// At 08:44 (44m), takeover rejected.
	clk.Set(time.Date(2026, 5, 12, 8, 44, 0, 0, loc))
	if _, err := qSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); !errors.Is(err, domain.ErrNotInOvertime) {
		t.Fatalf("takeover at 44m via next turn err = %v, want ErrNotInOvertime", err)
	}
	if _, err := qSvc.StartTurn(ctx, u2, b1.WasherTurn.ID); !errors.Is(err, domain.ErrNotInOvertime) {
		t.Fatalf("takeover at 44m via overtime turn err = %v, want ErrNotInOvertime", err)
	}

	// u3 (3rd in line) cannot take over at 08:45.
	clk.Set(time.Date(2026, 5, 12, 8, 45, 0, 0, loc))
	if _, err := qSvc.StartTurn(ctx, u3, b3.WasherTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("u3 (3rd) start err = %v, want ErrInvalidTransition", err)
	}
	if _, err := qSvc.StartTurn(ctx, u3, b1.WasherTurn.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("u3 (3rd) takeover on b1 err = %v, want ErrForbidden", err)
	}

	// u2 takes over by passing b1 (overtime turn ID).
	res, err := qSvc.StartTurn(ctx, u2, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("takeover u2 on b1: %v", err)
	}
	if res.TakenOverTurn == nil || res.TakenOverTurn.ID != b1.WasherTurn.ID || res.TakenOverTurn.Status != domain.StatusCompleted {
		t.Fatalf("TakenOverTurn = %+v, want b1 completed", res.TakenOverTurn)
	}
	if res.TakenOverTurn.CloseReason == nil || *res.TakenOverTurn.CloseReason != domain.CloseTakenOverByNext {
		t.Fatalf("TakenOverTurn close_reason = %v, want taken_over_by_next", res.TakenOverTurn.CloseReason)
	}
	if res.StartedTurn.ID != b2.WasherTurn.ID || res.StartedTurn.Status != domain.StatusRunning {
		t.Fatalf("StartedTurn = %+v, want b2 running", res.StartedTurn)
	}

	// Pending swap on b2 must be cancelled.
	var swapStatus string
	if err := store.Pool().QueryRow(ctx, `SELECT status FROM turn_swap_requests WHERE requester_turn_id = $1`, b2.WasherTurn.ID).Scan(&swapStatus); err != nil {
		t.Fatalf("query swap status: %v", err)
	}
	if swapStatus != string(domain.SwapCancelled) {
		t.Fatalf("swap status after takeover = %s, want cancelled", swapStatus)
	}

	// b1's linked dryer promoted to ready!
	d1, err := store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("get d1: %v", err)
	}
	if d1.Status != string(domain.StatusReady) {
		t.Fatalf("b1 linked dryer status = %s, want ready", d1.Status)
	}
}

func TestQueueService_CancelCascadeAndAdmin(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 10, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, u2, u3, _, admin := seedQueueUsers(t, store)

	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	b3, err := qSvc.BookWasher(ctx, u3, mod1.Slug)
	if err != nil {
		t.Fatalf("book u3: %v", err)
	}

	// Independent dryer cancel leaves washer intact.
	if _, err := qSvc.CancelTurn(ctx, u2, b2.DryerTurn.ID); err != nil {
		t.Fatalf("independent dryer cancel: %v", err)
	}
	w2, err := store.Queries().GetTurnByID(ctx, b2.WasherTurn.ID)
	if err != nil {
		t.Fatalf("get w2: %v", err)
	}
	if w2.Status != string(domain.StatusWaiting) {
		t.Fatalf("w2 status after dryer cancel = %s, want waiting", w2.Status)
	}

	// u1 starts washer, resident cannot cancel running turn.
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start u1: %v", err)
	}
	if _, err := qSvc.CancelTurn(ctx, u1, b1.WasherTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("resident cancel running turn err = %v, want ErrInvalidTransition", err)
	}

	// Admin CAN cancel running turn -> cascades to unstarted dryer and reports shifted turns [u2, u3].
	adminCancel, err := qSvc.CancelTurn(ctx, admin, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("admin cancel running turn: %v", err)
	}
	if adminCancel.CancelledTurn.CloseReason == nil || *adminCancel.CancelledTurn.CloseReason != domain.CloseAdminCancelled {
		t.Fatalf("admin cancel close_reason = %v, want admin_cancelled", adminCancel.CancelledTurn.CloseReason)
	}
	if adminCancel.CascadedDryerTurn == nil || adminCancel.CascadedDryerTurn.ID != b1.DryerTurn.ID {
		t.Fatalf("expected cascaded dryer turn %d, got %+v", b1.DryerTurn.ID, adminCancel.CascadedDryerTurn)
	}
	if len(adminCancel.ShiftedTurns) != 2 || adminCancel.ShiftedTurns[0].Turn.ID != b2.WasherTurn.ID || adminCancel.ShiftedTurns[1].Turn.ID != b3.WasherTurn.ID {
		t.Fatalf("ShiftedTurns = %+v, want [b2, b3]", adminCancel.ShiftedTurns)
	}
}

func TestQueueService_DailyReset(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	// Friday 2026-05-15 10:00 BA
	clk := newFakeClock(time.Date(2026, 5, 15, 10, 0, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, u2, _, _, _ := seedQueueUsers(t, store)
	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start u1: %v", err)
	}
	// Pending swap on b2's dryer/washer.
	if _, err := store.Pool().Exec(ctx,
		`INSERT INTO turn_swap_requests (requester_turn_id, target_turn_id, status) VALUES ($1, $2, 'pending')`,
		b2.WasherTurn.ID, b1.WasherTurn.ID,
	); err != nil {
		t.Fatalf("insert swap: %v", err)
	}

	// Saturday 05:59 -> turns remain active!
	clk.Set(time.Date(2026, 5, 16, 5, 59, 0, 0, loc))
	mvBefore, err := qSvc.GetModuleQueue(ctx, mod1.Slug)
	if err != nil {
		t.Fatalf("GetModuleQueue at Sat 05:59: %v", err)
	}
	if len(mvBefore.Washer.Turns) != 2 {
		t.Fatalf("washer turns at Sat 05:59 = %d, want 2", len(mvBefore.Washer.Turns))
	}

	// Saturday 06:00 -> daily reset expires all Friday active turns + cancels pending swaps.
	clk.Set(time.Date(2026, 5, 16, 6, 0, 0, 0, loc))
	mvAfter, err := qSvc.GetModuleQueue(ctx, mod1.Slug)
	if err != nil {
		t.Fatalf("GetModuleQueue at Sat 06:00: %v", err)
	}
	if len(mvAfter.Washer.Turns) != 0 || len(mvAfter.Dryer.Turns) != 0 {
		t.Fatalf("expected 0 active turns after Sat 06:00 reset, got washer=%d dryer=%d", len(mvAfter.Washer.Turns), len(mvAfter.Dryer.Turns))
	}

	for _, id := range []int64{b1.WasherTurn.ID, b1.DryerTurn.ID, b2.WasherTurn.ID, b2.DryerTurn.ID} {
		row, err := store.Queries().GetTurnByID(ctx, id)
		if err != nil {
			t.Fatalf("get turn %d: %v", id, err)
		}
		if row.Status != string(domain.StatusExpired) || row.CloseReason == nil || *row.CloseReason != string(domain.CloseDailyReset) {
			t.Fatalf("turn %d = (%s, %v), want (expired, daily_reset)", id, row.Status, row.CloseReason)
		}
		evts, err := store.Queries().ListTurnEventsByTurn(ctx, &id)
		if err != nil {
			t.Fatalf("events for turn %d: %v", id, err)
		}
		var sawExpired bool
		for _, e := range evts {
			if e.EventType == string(domain.EventTurnExpired) {
				sawExpired = true
				var p map[string]any
				_ = json.Unmarshal(e.Payload, &p)
			}
		}
		if !sawExpired {
			t.Fatalf("turn %d missing turn_expired event", id)
		}
	}

	var swapStatus string
	if err := store.Pool().QueryRow(ctx, `SELECT status FROM turn_swap_requests WHERE requester_turn_id = $1`, b2.WasherTurn.ID).Scan(&swapStatus); err != nil {
		t.Fatalf("query swap status: %v", err)
	}
	if swapStatus != string(domain.SwapCancelled) {
		t.Fatalf("swap status after daily reset = %s, want cancelled", swapStatus)
	}
}

func TestQueueService_Concurrency_DoubleBooking(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 9, 0, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, _, _, _, _ := seedQueueUsers(t, store)

	const workers = 5
	start := make(chan struct{})
	var wg sync.WaitGroup
	var okCount atomic.Int32
	var rejectCount atomic.Int32
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
			if err == nil {
				okCount.Add(1)
				return
			}
			if errors.Is(err, domain.ErrAlreadyQueuedOnMachine) || errors.Is(err, domain.ErrWeeklyQuotaExceeded) {
				rejectCount.Add(1)
				return
			}
			errs <- err
		}()
	}

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("unexpected concurrent BookWasher error: %v", err)
	}
	if okCount.Load() != 1 || rejectCount.Load() != workers-1 {
		t.Fatalf("ok=%d reject=%d, want ok=1 reject=%d", okCount.Load(), rejectCount.Load(), workers-1)
	}

	active, err := store.Queries().ListActiveTurnsByModule(ctx, mod1.ID)
	if err != nil {
		t.Fatalf("ListActiveTurnsByModule: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("active turns in module = %d, want 2 (1 washer + 1 dryer)", len(active))
	}
}

func TestQueueService_Concurrency_ReleaseVsTakeover(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, _, u1, u2, _, _, _ := seedQueueUsers(t, store)

	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start u1: %v", err)
	}

	// Move into overtime.
	clk.Set(time.Date(2026, 5, 12, 8, 46, 0, 0, loc))

	start := make(chan struct{})
	var wg sync.WaitGroup
	var releaseErr, takeoverErr error

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, releaseErr = qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, takeoverErr = qSvc.StartTurn(ctx, u2, b2.WasherTurn.ID)
	}()
	close(start)
	wg.Wait()

	// Exactly one path closed b1; the other either ran after b1 closed (so b2 became ready and StartTurn started b2 normally, OR ReleaseTurn saw InvalidTransition!).
	b1After, err := store.Queries().GetTurnByID(ctx, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("get b1After: %v", err)
	}
	b2After, err := store.Queries().GetTurnByID(ctx, b2.WasherTurn.ID)
	if err != nil {
		t.Fatalf("get b2After: %v", err)
	}

	if b1After.Status != string(domain.StatusCompleted) || b1After.CloseReason == nil {
		t.Fatalf("b1After = (%s, %v), want completed with close_reason", b1After.Status, b1After.CloseReason)
	}

	switch *b1After.CloseReason {
	case string(domain.CloseTakenOverByNext):
		// Takeover won: ReleaseTurn must fail with ErrInvalidTransition, b2 must be running.
		if takeoverErr != nil {
			t.Fatalf("takeover won DB but returned err: %v", takeoverErr)
		}
		if !errors.Is(releaseErr, domain.ErrInvalidTransition) {
			t.Fatalf("releaseErr = %v, want ErrInvalidTransition when takeover won", releaseErr)
		}
		if b2After.Status != string(domain.StatusRunning) {
			t.Fatalf("b2After = %s, want running", b2After.Status)
		}
	case string(domain.CloseOwnerReleased):
		// Release won: ReleaseTurn succeeded and promoted b2 to ready, then StartTurn started b2 normally!
		if releaseErr != nil {
			t.Fatalf("release won DB but returned err: %v", releaseErr)
		}
		if takeoverErr != nil {
			t.Fatalf("after release promoted b2 to ready, StartTurn should succeed, got err: %v", takeoverErr)
		}
		if b2After.Status != string(domain.StatusRunning) {
			t.Fatalf("b2After = %s, want running", b2After.Status)
		}
	default:
		t.Fatalf("unexpected close_reason %q", *b1After.CloseReason)
	}

	// Verify consistent turn_events for b1 (exactly 1 close event: either turn_released or turn_taken_over).
	evts, err := store.Queries().ListTurnEventsByTurn(ctx, &b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("list b1 events: %v", err)
	}
	closeEvents := 0
	for _, e := range evts {
		if e.EventType == string(domain.EventTurnReleased) || e.EventType == string(domain.EventTurnTakenOver) {
			closeEvents++
		}
	}
	if closeEvents != 1 {
		t.Fatalf("b1 closeEvents = %d, want 1", closeEvents)
	}
}
