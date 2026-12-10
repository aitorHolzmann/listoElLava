package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestAdminQueueService_ODDProbe_ReorderWithRunningTurnAfterPriorCompletions(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	adminQSvc := service.NewAdminQueueService(store, sched, clk.Now)
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")

	mod1, _, u1, u2, u3, _, admin := seedQueueUsers(t, store)
	u4, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Dario", Email: "dario-b1@queue.test", ModuleID: mod1.ID, Room: "4E", Phone: "11 4444 4444", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u4: %v", err)
	}
	u5, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Elena", Email: "elena-b1@queue.test", ModuleID: mod1.ID, Room: "5F", Phone: "11 5555 5555", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u5: %v", err)
	}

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
	b4, err := qSvc.BookWasher(ctx, u4, mod1.Slug)
	if err != nil {
		t.Fatalf("book u4: %v", err)
	}
	b5, err := qSvc.BookWasher(ctx, u5, mod1.Slug)
	if err != nil {
		t.Fatalf("book u5: %v", err)
	}

	// Start & complete #1 -> #2 becomes ready.
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start b1: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 8, 5, 0, 0, loc))
	if _, err := qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("release b1: %v", err)
	}

	// Cancel #2 -> #3 becomes ready at queue_position 3.
	if _, err := qSvc.CancelTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("cancel b2: %v", err)
	}

	// Start #3 at queue_position 3 (running).
	clk.Set(time.Date(2026, 5, 12, 8, 10, 0, 0, loc))
	if _, err := qSvc.StartTurn(ctx, u3, b3.WasherTurn.ID); err != nil {
		t.Fatalf("start b3: %v", err)
	}

	// Reorder waiting turns [b5, b4].
	washerID := b3.WasherTurn.MachineID
	if err := adminQSvc.ReorderQueue(ctx, admin, washerID, []int64{b5.WasherTurn.ID, b4.WasherTurn.ID}); err != nil {
		t.Fatalf("ReorderQueue [b5, b4]: %v", err)
	}

	// Verify b3 remains strictly at index 0 (running) and b5 is waiting behind it (never promoted to ready!).
	active, err := store.Queries().ListActiveTurnsByMachine(ctx, washerID)
	if err != nil {
		t.Fatalf("ListActiveTurnsByMachine: %v", err)
	}
	if len(active) != 3 {
		t.Fatalf("active len = %d, want 3", len(active))
	}
	if active[0].ID != b3.WasherTurn.ID || active[0].Status != string(domain.StatusRunning) {
		t.Fatalf("active[0] = (id=%d, pos=%d, status=%s), want running b3 (id=%d)", active[0].ID, active[0].QueuePosition, active[0].Status, b3.WasherTurn.ID)
	}
	if active[1].ID != b5.WasherTurn.ID || active[1].Status != string(domain.StatusWaiting) || active[1].QueuePosition <= active[0].QueuePosition {
		t.Fatalf("active[1] = (id=%d, pos=%d, status=%s), want waiting b5 (id=%d) with pos > %d", active[1].ID, active[1].QueuePosition, active[1].Status, b5.WasherTurn.ID, active[0].QueuePosition)
	}
	if active[2].ID != b4.WasherTurn.ID || active[2].Status != string(domain.StatusWaiting) || active[2].QueuePosition <= active[1].QueuePosition {
		t.Fatalf("active[2] = (id=%d, pos=%d, status=%s), want waiting b4 (id=%d) with pos > %d", active[2].ID, active[2].QueuePosition, active[2].Status, b4.WasherTurn.ID, active[1].QueuePosition)
	}

	// Advance past b3's 45m cycle -> overtime nudge & takeover by u5 succeed!
	clk.Set(time.Date(2026, 5, 12, 8, 56, 0, 0, loc))
	nudgeRes, err := qSvc.NudgeOvertime(ctx, u5, b3.WasherTurn.ID)
	if err != nil {
		t.Fatalf("NudgeOvertime by u5 after reorder: %v", err)
	}
	if nudgeRes.NextTurn.ID != b5.WasherTurn.ID || nudgeRes.OvertimeMins != 1 {
		t.Fatalf("nudgeRes = %+v, want next=%d overtimeMins=1", nudgeRes, b5.WasherTurn.ID)
	}

	takeRes, err := qSvc.StartTurn(ctx, u5, b5.WasherTurn.ID)
	if err != nil {
		t.Fatalf("takeover StartTurn by u5 after reorder: %v", err)
	}
	if takeRes.TakenOverTurn == nil || takeRes.TakenOverTurn.ID != b3.WasherTurn.ID || takeRes.TakenOverTurn.Status != domain.StatusCompleted {
		t.Fatalf("TakenOverTurn = %+v, want completed b3", takeRes.TakenOverTurn)
	}
	if takeRes.StartedTurn.ID != b5.WasherTurn.ID || takeRes.StartedTurn.Status != domain.StatusRunning {
		t.Fatalf("StartedTurn = %+v, want running b5", takeRes.StartedTurn)
	}
}

func TestAdminQueueService_ODDProbe_ReorderSwapInvalidationWithPositionGaps(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)
	adminQSvc := service.NewAdminQueueService(store, sched, clk.Now)
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")

	mod1, _, u1, u2, u3, _, admin := seedQueueUsers(t, store)
	u4, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Dario", Email: "dario-b2@queue.test", ModuleID: mod1.ID, Room: "4E", Phone: "11 4444 4444", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u4: %v", err)
	}
	u5, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Elena", Email: "elena-b2@queue.test", ModuleID: mod1.ID, Room: "5F", Phone: "11 5555 5555", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u5: %v", err)
	}
	u6, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Fede", Email: "fede-b2@queue.test", ModuleID: mod1.ID, Room: "6G", Phone: "11 6666 6666", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u6: %v", err)
	}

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
	b4, err := qSvc.BookWasher(ctx, u4, mod1.Slug)
	if err != nil {
		t.Fatalf("book u4: %v", err)
	}
	b5, err := qSvc.BookWasher(ctx, u5, mod1.Slug)
	if err != nil {
		t.Fatalf("book u5: %v", err)
	}
	b6, err := qSvc.BookWasher(ctx, u6, mod1.Slug)
	if err != nil {
		t.Fatalf("book u6: %v", err)
	}

	// Cancel #1 and #3 to leave gaps: remaining positions are t2=2, t4=4, t5=5, t6=6.
	if _, err := qSvc.CancelTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("cancel b1: %v", err)
	}
	if _, err := qSvc.CancelTurn(ctx, u3, b3.WasherTurn.ID); err != nil {
		t.Fatalf("cancel b3: %v", err)
	}

	t2ID := b2.WasherTurn.ID
	t4ID := b4.WasherTurn.ID
	t5ID := b5.WasherTurn.ID
	t6ID := b6.WasherTurn.ID
	washerID := b2.WasherTurn.MachineID

	// Request swap t4 -> t2.
	swapRes, err := swapSvc.RequestSwap(ctx, u4, t4ID, t2ID)
	if err != nil {
		t.Fatalf("RequestSwap t4->t2: %v", err)
	}

	// Reorder [t5, t2, t6, t4]: t2 keeps raw position 2 and t4 keeps raw position 4,
	// yet ordinal ranks changed (t2: 0->1, t4: 1->3) and t2 status changed (ready->waiting).
	if err := adminQSvc.ReorderQueue(ctx, admin, washerID, []int64{t5ID, t2ID, t6ID, t4ID}); err != nil {
		t.Fatalf("ReorderQueue [t5, t2, t6, t4]: %v", err)
	}

	swapAfter, err := store.Queries().GetSwapRequestByID(ctx, swapRes.Swap.ID)
	if err != nil {
		t.Fatalf("GetSwapRequestByID: %v", err)
	}
	if swapAfter.Status != string(domain.SwapCancelled) || swapAfter.ResolvedAt == nil {
		t.Fatalf("swap(t4->t2) after gap reorder = (status=%s, resolved_at=%v), want (cancelled, non-nil)", swapAfter.Status, swapAfter.ResolvedAt)
	}

	// Verify no-op reorder preserves a pending swap when neither rank nor status changes.
	preservedSwap, err := swapSvc.RequestSwap(ctx, u6, t6ID, t4ID)
	if err != nil {
		t.Fatalf("RequestSwap t6->t4: %v", err)
	}
	if err := adminQSvc.ReorderQueue(ctx, admin, washerID, []int64{t5ID, t2ID, t6ID, t4ID}); err != nil {
		t.Fatalf("no-op ReorderQueue: %v", err)
	}
	preservedAfter, err := store.Queries().GetSwapRequestByID(ctx, preservedSwap.Swap.ID)
	if err != nil {
		t.Fatalf("GetSwapRequestByID preserved: %v", err)
	}
	if preservedAfter.Status != string(domain.SwapPending) {
		t.Fatalf("no-op reorder swap status = %s, want pending", preservedAfter.Status)
	}
}

func TestSwapService_ODDProbe_Concurrency_CompetingAcceptStartAndDuplicateRequest(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 15, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)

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

	// 1. Concurrent duplicate RequestSwap from b2 -> b1 and b2 -> b3: at most 1 pending outgoing succeeds.
	{
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan error, 4)

		targets := []int64{b1.WasherTurn.ID, b3.WasherTurn.ID, b1.WasherTurn.ID, b3.WasherTurn.ID}
		for _, tgt := range targets {
			tgtID := tgt
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, tgtID)
				results <- err
			}()
		}
		close(start)
		wg.Wait()
		close(results)

		successCount := 0
		for err := range results {
			if err == nil {
				successCount++
				continue
			}
			if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("unexpected concurrent RequestSwap error: %v", err)
			}
		}
		if successCount != 1 {
			t.Fatalf("concurrent RequestSwap successes = %d, want 1", successCount)
		}
	}

	// 2. Concurrent competing AcceptSwap: cancel u2's swap first, create s1 (u2->u1) & s2 (u3->u1), then race AcceptSwap.
	u2Swaps, err := swapSvc.ListPendingSwapsForUser(ctx, u2.ID)
	if err != nil || len(u2Swaps) != 1 {
		t.Fatalf("expected 1 pending swap for u2, got %+v (err=%v)", u2Swaps, err)
	}
	if err := swapSvc.CancelSwap(ctx, u2, u2Swaps[0].ID); err != nil {
		t.Fatalf("CancelSwap u2: %v", err)
	}

	s1, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u2->u1: %v", err)
	}
	s2, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u3->u1: %v", err)
	}

	{
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, sid := range []int64{s1.Swap.ID, s2.Swap.ID} {
			swapID := sid
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := swapSvc.AcceptSwap(ctx, u1, swapID)
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		successes := 0
		for err := range errs {
			if err == nil {
				successes++
				continue
			}
			if !errors.Is(err, domain.ErrInvalidTransition) && !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("unexpected competing AcceptSwap error: %v", err)
			}
		}
		if successes != 1 {
			t.Fatalf("competing AcceptSwap successes = %d, want 1", successes)
		}

		r1, _ := store.Queries().GetSwapRequestByID(ctx, s1.Swap.ID)
		r2, _ := store.Queries().GetSwapRequestByID(ctx, s2.Swap.ID)
		oneAcceptedOneCancelled := (r1.Status == string(domain.SwapAccepted) && r2.Status == string(domain.SwapCancelled)) ||
			(r2.Status == string(domain.SwapAccepted) && r1.Status == string(domain.SwapCancelled))
		if !oneAcceptedOneCancelled {
			t.Fatalf("competing swap final statuses = (%s, %s), want one accepted and one cancelled", r1.Status, r2.Status)
		}
	}

	// 3. Concurrent AcceptSwap vs StartTurn: whichever turn is now pos 1 (ready) vs b1 (now waiting/pos 2 or 3).
	activeAfter, err := store.Queries().ListActiveTurnsByMachine(ctx, b1.WasherTurn.MachineID)
	if err != nil {
		t.Fatalf("ListActiveTurnsByMachine: %v", err)
	}
	readyTurn := activeAfter[0]
	waitingTurn := activeAfter[1]
	if readyTurn.Status != string(domain.StatusReady) {
		t.Fatalf("expected activeAfter[0] ready, got %s", readyTurn.Status)
	}
	userByID := map[int64]domain.User{u1.ID: u1, u2.ID: u2, u3.ID: u3}
	readyOwner := userByID[readyTurn.UserID]
	waitingOwner := userByID[waitingTurn.UserID]

	raceSwap, err := swapSvc.RequestSwap(ctx, waitingOwner, waitingTurn.ID, readyTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap for Accept vs Start race: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var acceptErr, startErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, acceptErr = swapSvc.AcceptSwap(ctx, readyOwner, raceSwap.Swap.ID)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, startErr = qSvc.StartTurn(ctx, readyOwner, readyTurn.ID)
	}()
	close(start)
	wg.Wait()

	if (acceptErr == nil) == (startErr == nil) {
		t.Fatalf("AcceptSwap vs StartTurn race must have exactly one winner: acceptErr=%v startErr=%v", acceptErr, startErr)
	}
	if startErr == nil {
		if !errors.Is(acceptErr, domain.ErrInvalidTransition) && !errors.Is(acceptErr, domain.ErrSwapNotEligible) && !errors.Is(acceptErr, domain.ErrConflict) {
			t.Fatalf("AcceptSwap after StartTurn unexpected err = %v", acceptErr)
		}
		raceSwapRow, _ := store.Queries().GetSwapRequestByID(ctx, raceSwap.Swap.ID)
		if raceSwapRow.Status != string(domain.SwapCancelled) {
			t.Fatalf("swap status after StartTurn won = %s, want cancelled", raceSwapRow.Status)
		}
	} else {
		if !errors.Is(startErr, domain.ErrForbidden) && !errors.Is(startErr, domain.ErrInvalidTransition) && !errors.Is(startErr, domain.ErrConflict) {
			t.Fatalf("StartTurn after AcceptSwap unexpected err = %v", startErr)
		}
		raceSwapRow, _ := store.Queries().GetSwapRequestByID(ctx, raceSwap.Swap.ID)
		if raceSwapRow.Status != string(domain.SwapAccepted) {
			t.Fatalf("swap status after AcceptSwap won = %s, want accepted", raceSwapRow.Status)
		}
	}
}

func TestSwapService_ODDProbe_InvalidationOnStartCancelExpireAndRollbackInvariance(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")

	mod1, _, u1, u2, u3, uMod2, admin := seedQueueUsers(t, store)
	u4, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Dario", Email: "dario-inv@queue.test", ModuleID: mod1.ID, Room: "4E", Phone: "11 4444 4444", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u4: %v", err)
	}
	u5, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Elena", Email: "elena-inv@queue.test", ModuleID: mod1.ID, Room: "5F", Phone: "11 5555 5555", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u5: %v", err)
	}

	b1, _ := qSvc.BookWasher(ctx, u1, mod1.Slug)
	b2, _ := qSvc.BookWasher(ctx, u2, mod1.Slug)
	b3, _ := qSvc.BookWasher(ctx, u3, mod1.Slug)
	b4, _ := qSvc.BookWasher(ctx, u4, mod1.Slug)
	b5, _ := qSvc.BookWasher(ctx, u5, mod1.Slug)
	bMod2, _ := qSvc.BookWasher(ctx, uMod2, "modulo-2")

	// 1. Invalidation on StartTurn: swap b2->b1 cancelled when u1 starts b1.
	sStart, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap b2->b1: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("StartTurn b1: %v", err)
	}
	sStartAfter, _ := store.Queries().GetSwapRequestByID(ctx, sStart.Swap.ID)
	if sStartAfter.Status != string(domain.SwapCancelled) || sStartAfter.ResolvedAt == nil {
		t.Fatalf("swap after StartTurn = (%s, %v), want cancelled", sStartAfter.Status, sStartAfter.ResolvedAt)
	}

	// 2. Rollback invariance on rejected RequestSwap / AcceptSwap.
	if _, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b1.WasherTurn.ID); !errors.Is(err, domain.ErrSwapNotEligible) {
		t.Fatalf("swap with running turn err = %v, want ErrSwapNotEligible", err)
	}
	if _, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, bMod2.WasherTurn.ID); !errors.Is(err, domain.ErrSwapNotEligible) {
		t.Fatalf("cross-module swap err = %v, want ErrSwapNotEligible", err)
	}

	// 3. Invalidation on CancelTurn: swap b3->b2 cancelled when u2 cancels b2.
	sCancel, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b2.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap b3->b2: %v", err)
	}
	// Wrong actor AcceptSwap must fail without mutating swap or positions!
	if _, err := swapSvc.AcceptSwap(ctx, u3, sCancel.Swap.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("wrong actor AcceptSwap err = %v, want ErrForbidden", err)
	}
	sStillPending, _ := store.Queries().GetSwapRequestByID(ctx, sCancel.Swap.ID)
	if sStillPending.Status != string(domain.SwapPending) {
		t.Fatalf("swap mutated on rejected AcceptSwap: %s", sStillPending.Status)
	}

	if _, err := qSvc.CancelTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("CancelTurn b2: %v", err)
	}
	sCancelAfter, _ := store.Queries().GetSwapRequestByID(ctx, sCancel.Swap.ID)
	if sCancelAfter.Status != string(domain.SwapCancelled) || sCancelAfter.ResolvedAt == nil {
		t.Fatalf("swap after CancelTurn = (%s, %v), want cancelled", sCancelAfter.Status, sCancelAfter.ResolvedAt)
	}

	// 4. Invalidation on Daily Reset (Expire): swap b5->b4 cancelled when next day 06:05 arrives.
	sExpire, err := swapSvc.RequestSwap(ctx, u5, b5.WasherTurn.ID, b4.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap b5->b4: %v", err)
	}
	clk.Set(time.Date(2026, 5, 13, 6, 5, 0, 0, loc))
	expiredCount, err := qSvc.RunDailyReset(ctx)
	if err != nil {
		t.Fatalf("RunDailyReset: %v", err)
	}
	if expiredCount == 0 {
		t.Fatalf("expected expiredCount > 0")
	}
	sExpireAfter, _ := store.Queries().GetSwapRequestByID(ctx, sExpire.Swap.ID)
	if sExpireAfter.Status != string(domain.SwapCancelled) || sExpireAfter.ResolvedAt == nil {
		t.Fatalf("swap after RunDailyReset = (%s, %v), want cancelled", sExpireAfter.Status, sExpireAfter.ResolvedAt)
	}
}
