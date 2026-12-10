package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestQueueService_LinkedDryerTakeoverRequiresWasherCompletedOrOvertime(t *testing.T) {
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

	// u1 starts washer at 08:00, releases early at 08:20 -> b1 dryer ready, b2 washer ready.
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start b1 washer: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 8, 20, 0, 0, loc))
	if _, err := qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("release b1 washer: %v", err)
	}

	// u1 starts b1 dryer at 08:20 -> enters overtime at 09:05.
	if _, err := qSvc.StartTurn(ctx, u1, b1.DryerTurn.ID); err != nil {
		t.Fatalf("start b1 dryer: %v", err)
	}

	countDryerEvents := func(turnID int64) int {
		evts, err := store.Queries().ListTurnEventsByTurn(ctx, &turnID)
		if err != nil {
			t.Fatalf("list events for turn %d: %v", turnID, err)
		}
		return len(evts)
	}

	// Case 1: At 09:05, b1 dryer is in overtime, but u2's linked washer (b2) is still ready (not started).
	clk.Set(time.Date(2026, 5, 12, 9, 5, 0, 0, loc))
	b1EventsBefore := countDryerEvents(b1.DryerTurn.ID)
	b2EventsBefore := countDryerEvents(b2.DryerTurn.ID)

	d1View, err := qSvc.GetTurnDetail(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b1 dryer: %v", err)
	}
	if d1View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(overtime dryer).ActionsFor(u2).CanTakeOver = true while u2 washer is ready, want false")
	}

	d2View, err := qSvc.GetTurnDetail(ctx, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b2 dryer: %v", err)
	}
	if d2View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(waiting dryer).ActionsFor(u2).CanTakeOver = true while u2 washer is ready, want false")
	}

	if _, err := qSvc.StartTurn(ctx, u2, b1.DryerTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("takeover via overtime dryer ID while washer ready err = %v, want ErrInvalidTransition", err)
	}
	if _, err := qSvc.StartTurn(ctx, u2, b2.DryerTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("takeover via next dryer ID while washer ready err = %v, want ErrInvalidTransition", err)
	}

	// Assert DB state unchanged after rejected takeover attempts.
	b1DryerDB, err := store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("get b1 dryer: %v", err)
	}
	b2DryerDB, err := store.Queries().GetTurnByID(ctx, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("get b2 dryer: %v", err)
	}
	if b1DryerDB.Status != string(domain.StatusRunning) || b2DryerDB.Status != string(domain.StatusWaiting) {
		t.Fatalf("DB statuses mutated on rejected takeover: b1=%s b2=%s", b1DryerDB.Status, b2DryerDB.Status)
	}
	if countDryerEvents(b1.DryerTurn.ID) != b1EventsBefore || countDryerEvents(b2.DryerTurn.ID) != b2EventsBefore {
		t.Fatalf("turn_events mutated on rejected takeover")
	}

	// Case 2: u2 starts washer at 09:05; at 09:20 washer is mid-cycle (15m < 45m). Takeover still blocked!
	if _, err := qSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("start b2 washer: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 9, 20, 0, 0, loc))

	d1View, err = qSvc.GetTurnDetail(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b1 dryer mid-cycle: %v", err)
	}
	if d1View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(overtime dryer).ActionsFor(u2).CanTakeOver = true while u2 washer mid-cycle, want false")
	}
	d2View, err = qSvc.GetTurnDetail(ctx, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b2 dryer mid-cycle: %v", err)
	}
	if d2View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(waiting dryer).ActionsFor(u2).CanTakeOver = true while u2 washer mid-cycle, want false")
	}

	if _, err := qSvc.StartTurn(ctx, u2, b1.DryerTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("takeover via overtime dryer ID while washer mid-cycle err = %v, want ErrInvalidTransition", err)
	}
	if _, err := qSvc.StartTurn(ctx, u2, b2.DryerTurn.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("takeover via next dryer ID while washer mid-cycle err = %v, want ErrInvalidTransition", err)
	}
	b1DryerDB, _ = store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	b2DryerDB, _ = store.Queries().GetTurnByID(ctx, b2.DryerTurn.ID)
	if b1DryerDB.Status != string(domain.StatusRunning) || b2DryerDB.Status != string(domain.StatusWaiting) {
		t.Fatalf("DB statuses mutated on mid-cycle rejected takeover: b1=%s b2=%s", b1DryerDB.Status, b2DryerDB.Status)
	}

	// Case 3: At 09:50, u2's washer enters overtime -> CanTakeOver becomes true and takeover succeeds!
	clk.Set(time.Date(2026, 5, 12, 9, 50, 0, 0, loc))
	d1View, err = qSvc.GetTurnDetail(ctx, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b1 dryer at u2 washer overtime: %v", err)
	}
	if !d1View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(overtime dryer).ActionsFor(u2).CanTakeOver = false at u2 washer overtime, want true")
	}
	d2View, err = qSvc.GetTurnDetail(ctx, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b2 dryer at u2 washer overtime: %v", err)
	}
	if !d2View.ActionsFor(&u2, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(waiting dryer).ActionsFor(u2).CanTakeOver = false at u2 washer overtime, want true")
	}

	takeRes, err := qSvc.StartTurn(ctx, u2, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("takeover b1 dryer by u2 when b2 washer in overtime: %v", err)
	}
	if takeRes.TakenOverTurn == nil || takeRes.TakenOverTurn.ID != b1.DryerTurn.ID || takeRes.TakenOverTurn.Status != domain.StatusCompleted {
		t.Fatalf("TakenOverTurn = %+v, want b1 dryer completed", takeRes.TakenOverTurn)
	}
	if takeRes.StartedTurn.ID != b2.DryerTurn.ID || takeRes.StartedTurn.Status != domain.StatusRunning {
		t.Fatalf("StartedTurn = %+v, want b2 dryer running", takeRes.StartedTurn)
	}

	// Case 4: Washer completed allows linked dryer takeover once current dryer enters overtime.
	// Release u2 washer -> promotes u3 washer; u3 starts and releases early (completed).
	if _, err := qSvc.ReleaseTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("release b2 washer: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u3, b3.WasherTurn.ID); err != nil {
		t.Fatalf("start b3 washer: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 10, 5, 0, 0, loc))
	if _, err := qSvc.ReleaseTurn(ctx, u3, b3.WasherTurn.ID); err != nil {
		t.Fatalf("release b3 washer early: %v", err)
	}

	// b2 dryer started at 09:50 -> enters overtime at 10:35.
	clk.Set(time.Date(2026, 5, 12, 10, 35, 0, 0, loc))
	d2View, err = qSvc.GetTurnDetail(ctx, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("GetTurnDetail b2 dryer for u3: %v", err)
	}
	if !d2View.ActionsFor(&u3, sched).CanTakeOver {
		t.Fatalf("GetTurnDetail(overtime b2 dryer).ActionsFor(u3).CanTakeOver = false when b3 washer completed, want true")
	}
	take3, err := qSvc.StartTurn(ctx, u3, b2.DryerTurn.ID)
	if err != nil {
		t.Fatalf("u3 takeover via overtime turn ID when b3 washer completed: %v", err)
	}
	if take3.StartedTurn.ID != b3.DryerTurn.ID || take3.StartedTurn.Status != domain.StatusRunning {
		t.Fatalf("StartedTurn = %+v, want b3 dryer running", take3.StartedTurn)
	}
}

func TestQueueService_AsymmetricDisabledMachineReleaseAndStateInvariance(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 30, 0, 0, loc))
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
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start u1 washer: %v", err)
	}

	// Disable washer in mod1.
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = false WHERE id = $1`, b1.WasherTurn.MachineID); err != nil {
		t.Fatalf("disable washer: %v", err)
	}

	// New booking blocked without mutating queue.
	if _, err := qSvc.BookWasher(ctx, u3, mod1.Slug); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("BookWasher on disabled washer err = %v, want ErrMachineDisabled", err)
	}

	// Owner can still release running washer; next washer stays waiting (not promoted to ready), while linked dryer promotes to ready.
	rel, err := qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("ReleaseTurn on disabled washer: %v", err)
	}
	if rel.NextTurn == nil || rel.NextTurn.Turn.ID != b2.WasherTurn.ID || rel.NextTurn.Turn.Status != domain.StatusWaiting {
		t.Fatalf("NextTurn on disabled washer = %+v, want waiting", rel.NextTurn)
	}
	if _, err := qSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("StartTurn on disabled washer err = %v, want ErrMachineDisabled", err)
	}

	// Start u1 dryer while enabled, then disable dryer.
	if _, err := qSvc.StartTurn(ctx, u1, b1.DryerTurn.ID); err != nil {
		t.Fatalf("start u1 dryer: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = false WHERE id = $1`, b1.DryerTurn.MachineID); err != nil {
		t.Fatalf("disable dryer: %v", err)
	}

	// Resident cannot release or cancel disabled dryer; state remains unchanged.
	if _, err := qSvc.ReleaseTurn(ctx, u1, b1.DryerTurn.ID); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("resident ReleaseTurn on disabled dryer err = %v, want ErrMachineDisabled", err)
	}
	d1DB, _ := store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	if d1DB.Status != string(domain.StatusRunning) {
		t.Fatalf("b1 dryer status = %s, want running", d1DB.Status)
	}

	if _, err := qSvc.CancelTurn(ctx, u2, b2.DryerTurn.ID); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("resident CancelTurn on disabled dryer err = %v, want ErrMachineDisabled", err)
	}
	d2DB, _ := store.Queries().GetTurnByID(ctx, b2.DryerTurn.ID)
	if d2DB.Status != string(domain.StatusWaiting) {
		t.Fatalf("b2 dryer status = %s, want waiting", d2DB.Status)
	}

	// Admin CAN force-release disabled dryer.
	adminRel, err := qSvc.ReleaseTurn(ctx, admin, b1.DryerTurn.ID)
	if err != nil {
		t.Fatalf("admin ReleaseTurn on disabled dryer: %v", err)
	}
	if adminRel.ReleasedTurn.Status != domain.StatusCompleted || *adminRel.ReleasedTurn.CloseReason != domain.CloseAdminCompleted {
		t.Fatalf("admin release = (%s, %v), want (completed, admin_completed)", adminRel.ReleasedTurn.Status, adminRel.ReleasedTurn.CloseReason)
	}

	// Re-enable washer: u3 books while dryer still disabled -> auto-enrolls dryer, then u3 cancels washer -> cascades to disabled dryer.
	if _, err := store.Pool().Exec(ctx, `UPDATE machines SET enabled = true WHERE id = $1`, b1.WasherTurn.MachineID); err != nil {
		t.Fatalf("re-enable washer: %v", err)
	}
	b3, err := qSvc.BookWasher(ctx, u3, mod1.Slug)
	if err != nil {
		t.Fatalf("BookWasher u3 with disabled dryer: %v", err)
	}
	cancel3, err := qSvc.CancelTurn(ctx, u3, b3.WasherTurn.ID)
	if err != nil {
		t.Fatalf("CancelTurn u3 washer: %v", err)
	}
	if cancel3.CascadedDryerTurn == nil || cancel3.CascadedDryerTurn.Status != domain.StatusCancelled || *cancel3.CascadedDryerTurn.CloseReason != domain.CloseCascadeFromWasher {
		t.Fatalf("CascadedDryerTurn = %+v, want cancelled cascade_from_washer", cancel3.CascadedDryerTurn)
	}
}

func TestQueueService_QuotaRefundOnExpiryAndMultiModuleResetRebookConcurrency(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	// Monday 2026-05-11 09:00 BA
	clk := newFakeClock(time.Date(2026, 5, 11, 9, 0, 0, 0, loc))
	qSvc := service.NewQueueService(store, sched, clk.Now)

	mod1, mod2, u1, _, _, uMod2, _ := seedQueueUsers(t, store)

	b1Mon, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("Monday book u1: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1Mon.WasherTurn.ID); err != nil {
		t.Fatalf("Monday start u1: %v", err)
	}
	b2Mon, err := qSvc.BookWasher(ctx, uMod2, mod2.Slug)
	if err != nil {
		t.Fatalf("Monday book uMod2: %v", err)
	}

	// Tuesday 2026-05-12 06:05 BA -> concurrent RunDailyReset, GetModuleQueue, and BookWasher across both modules!
	clk.Set(time.Date(2026, 5, 12, 6, 5, 0, 0, loc))

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 10)

	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := fn(); err != nil {
				errs <- err
			}
		}()
	}

	run(func() error { _, err := qSvc.RunDailyReset(ctx); return err })
	run(func() error { _, err := qSvc.GetModuleQueue(ctx, mod1.Slug); return err })
	run(func() error { _, err := qSvc.GetModuleQueue(ctx, mod2.Slug); return err })

	var u1BookErrs, uMod2BookErrs sync.Mutex
	var u1Success, uMod2Success int
	for i := 0; i < 3; i++ {
		run(func() error {
			_, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
			if err == nil {
				u1BookErrs.Lock()
				u1Success++
				u1BookErrs.Unlock()
				return nil
			}
			if errors.Is(err, domain.ErrAlreadyQueuedOnMachine) || errors.Is(err, domain.ErrWeeklyQuotaExceeded) {
				return nil
			}
			return err
		})
		run(func() error {
			_, err := qSvc.BookWasher(ctx, uMod2, mod2.Slug)
			if err == nil {
				uMod2BookErrs.Lock()
				uMod2Success++
				uMod2BookErrs.Unlock()
				return nil
			}
			if errors.Is(err, domain.ErrAlreadyQueuedOnMachine) || errors.Is(err, domain.ErrWeeklyQuotaExceeded) {
				return nil
			}
			return err
		})
	}

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("unexpected concurrent reset/rebook error: %v", err)
	}
	if u1Success != 1 {
		t.Fatalf("u1 Tuesday rebook successes = %d, want 1 (expired Monday turn must refund quota)", u1Success)
	}
	if uMod2Success != 1 {
		t.Fatalf("uMod2 Tuesday rebook successes = %d, want 1", uMod2Success)
	}

	// Verify Monday turns are all expired with daily_reset.
	for _, id := range []int64{b1Mon.WasherTurn.ID, b1Mon.DryerTurn.ID, b2Mon.WasherTurn.ID, b2Mon.DryerTurn.ID} {
		row, err := store.Queries().GetTurnByID(ctx, id)
		if err != nil {
			t.Fatalf("get Monday turn %d: %v", id, err)
		}
		if row.Status != string(domain.StatusExpired) || row.CloseReason == nil || *row.CloseReason != string(domain.CloseDailyReset) {
			t.Fatalf("Monday turn %d = (%s, %v), want (expired, daily_reset)", id, row.Status, row.CloseReason)
		}
	}

	// Verify each module now has exactly 2 active turns (1 washer + 1 dryer) for Tuesday.
	for _, mod := range []domain.Module{mod1, mod2} {
		active, err := store.Queries().ListActiveTurnsByModule(ctx, mod.ID)
		if err != nil {
			t.Fatalf("ListActiveTurnsByModule %s: %v", mod.Slug, err)
		}
		if len(active) != 2 {
			t.Fatalf("module %s active turns = %d, want 2", mod.Slug, len(active))
		}
	}
}
