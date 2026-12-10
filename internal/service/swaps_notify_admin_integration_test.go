package service_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestQueueNotificationsAndOvertimeNudge(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	notifSvc := service.NewNotificationService(store, clk.Now)

	mod1, _, u1, u2, u3, _, _ := seedQueueUsers(t, store)
	// Note: u1 & u2 have phones, u3 (Cora) has NO phone.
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

	// u1 starts washer at 08:00.
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start b1: %v", err)
	}

	// Nudge before overtime -> ErrNotInOvertime.
	clk.Set(time.Date(2026, 5, 12, 8, 30, 0, 0, loc))
	if _, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID); !errors.Is(err, domain.ErrNotInOvertime) {
		t.Fatalf("nudge before overtime err = %v, want ErrNotInOvertime", err)
	}

	// Exactly at 08:45:20 (20s overtime < 1m) -> OvertimeMins clamps to minimum 1!
	clk.Set(time.Date(2026, 5, 12, 8, 45, 20, 0, loc))
	nudgeMinRes, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("NudgeOvertime at 20s overtime: %v", err)
	}
	if nudgeMinRes.OvertimeMins != 1 {
		t.Fatalf("OvertimeMins at 20s = %d, want 1", nudgeMinRes.OvertimeMins)
	}

	// At 08:52 (7m overtime): u3 (3rd) and u1 (owner) get ErrForbidden; u2 (next) succeeds!
	clk.Set(time.Date(2026, 5, 12, 8, 52, 0, 0, loc))
	if _, err := qSvc.NudgeOvertime(ctx, u3, b1.WasherTurn.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("nudge by 3rd user err = %v, want ErrForbidden", err)
	}
	if _, err := qSvc.NudgeOvertime(ctx, u1, b1.WasherTurn.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("nudge by owner err = %v, want ErrForbidden", err)
	}

	nudgeRes, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("NudgeOvertime by u2: %v", err)
	}
	if nudgeRes.OvertimeMins != 7 {
		t.Fatalf("OvertimeMins = %d, want 7", nudgeRes.OvertimeMins)
	}
	if !nudgeRes.WhatsApp.HasPhone || !strings.HasPrefix(nudgeRes.WhatsApp.URL, "https://wa.me/5491111111111?text=") {
		t.Fatalf("Nudge WhatsApp = %+v", nudgeRes.WhatsApp)
	}
	if nudgeRes.WhatsApp.Message != "Terminó tu ciclo en Lavarropas (Módulo 1) hace 7 min, ¿podés retirar la ropa?" {
		t.Fatalf("Nudge message = %q", nudgeRes.WhatsApp.Message)
	}

	// Verify nudge_sent event + in-app notification for u1.
	evts, err := store.Queries().ListTurnEventsByTurn(ctx, &b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	hasNudgeEvent := false
	for _, ev := range evts {
		if ev.EventType == string(domain.EventNudgeSent) {
			hasNudgeEvent = true
		}
	}
	if !hasNudgeEvent {
		t.Fatalf("missing nudge_sent event in %+v", evts)
	}

	u1Inbox, err := notifSvc.ListForUser(ctx, u1.ID, 20)
	if err != nil {
		t.Fatalf("ListForUser u1: %v", err)
	}
	if u1Inbox.UnreadCount != 2 || len(u1Inbox.Items) != 2 || u1Inbox.Items[0].Message != nudgeRes.WhatsApp.Message {
		t.Fatalf("u1 inbox = %+v", u1Inbox)
	}

	// MarkRead by wrong user -> ErrNotFound; by u1 -> succeeds & decrements unread.
	if err := notifSvc.MarkRead(ctx, u2.ID, u1Inbox.Items[0].ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("MarkRead wrong user err = %v, want ErrNotFound", err)
	}
	if err := notifSvc.MarkRead(ctx, u1.ID, u1Inbox.Items[0].ID); err != nil {
		t.Fatalf("MarkRead u1: %v", err)
	}
	if err := notifSvc.MarkRead(ctx, u1.ID, u1Inbox.Items[1].ID); err != nil {
		t.Fatalf("MarkRead u1 second: %v", err)
	}
	u1InboxAfter, err := notifSvc.ListForUser(ctx, u1.ID, 20)
	if err != nil {
		t.Fatalf("ListForUser u1 after read: %v", err)
	}
	if u1InboxAfter.UnreadCount != 0 {
		t.Fatalf("u1 unread after MarkRead = %d, want 0", u1InboxAfter.UnreadCount)
	}

	// u1 releases b1 -> notifies u2 in-app + returns wa.me prompt for u2.
	relRes, err := qSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("ReleaseTurn b1: %v", err)
	}
	if relRes.WhatsApp == nil || !relRes.WhatsApp.HasPhone || relRes.WhatsApp.Message != "Ya liberé el Lavarropas (Módulo 1), es tu turno." {
		t.Fatalf("Release WhatsApp = %+v", relRes.WhatsApp)
	}
	u2Inbox, err := notifSvc.ListForUser(ctx, u2.ID, 20)
	if err != nil {
		t.Fatalf("ListForUser u2: %v", err)
	}
	if u2Inbox.UnreadCount != 1 || u2Inbox.Items[0].Message != relRes.WhatsApp.Message {
		t.Fatalf("u2 inbox after release = %+v", u2Inbox)
	}

	// Test CancelTurn notifying ALL shifted users and fallback notice when immediate next has NO phone!
	// Cancel u1's dryer? No, let's book u1 again? u1 used quota; let's create u4 and u5 to test multiple shifted users!
	adminRow, _ := store.Queries().GetUserByEmailLower(ctx, "admin@queue.test")
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")
	u4, _, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Dario", Email: "dario@queue.test", ModuleID: mod1.ID, Room: "4E", Phone: "11 4444 4444", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u4: %v", err)
	}
	if _, err := qSvc.BookWasher(ctx, u4, mod1.Slug); err != nil {
		t.Fatalf("book u4: %v", err)
	}

	// u2 cancels b2 -> shifted users are u3 (Cora, NO phone) and u4 (Dario). Both must receive in-app notification!
	clk.Set(time.Date(2026, 5, 12, 8, 53, 0, 0, loc))
	cancelRes, err := qSvc.CancelTurn(ctx, u2, b2.WasherTurn.ID)
	if err != nil {
		t.Fatalf("CancelTurn b2: %v", err)
	}
	if len(cancelRes.ShiftedTurns) != 2 {
		t.Fatalf("ShiftedTurns len = %d, want 2", len(cancelRes.ShiftedTurns))
	}
	if cancelRes.WhatsApp == nil || cancelRes.WhatsApp.HasPhone || cancelRes.WhatsApp.URL != "" || cancelRes.WhatsApp.FallbackNotice != notify.NoPhoneFallbackNotice {
		t.Fatalf("Cancel WhatsApp for phoneless next user = %+v", cancelRes.WhatsApp)
	}

	for _, uid := range []int64{u3.ID, u4.ID} {
		inbox, err := notifSvc.ListForUser(ctx, uid, 20)
		if err != nil {
			t.Fatalf("ListForUser %d: %v", uid, err)
		}
		if inbox.UnreadCount != 1 || inbox.Items[0].Message != "Cancelé mi turno en Lavarropas (Módulo 1), se adelantó tu turno." {
			t.Fatalf("shifted user %d inbox = %+v", uid, inbox)
		}
	}
	_ = b3
}

func TestSwapService_AtomicWasherAndDryerSwapAndInvalidation(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 10, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)
	notifSvc := service.NewNotificationService(store, clk.Now)

	mod1, _, u1, u2, u3, uMod2, admin := seedQueueUsers(t, store)

	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug) // washer pos 1 (ready), dryer pos 1 (waiting)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := qSvc.BookWasher(ctx, u2, mod1.Slug) // washer pos 2 (waiting), dryer pos 2 (waiting)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	b3, err := qSvc.BookWasher(ctx, u3, mod1.Slug) // washer pos 3 (waiting), dryer pos 3 (waiting)
	if err != nil {
		t.Fatalf("book u3: %v", err)
	}

	// Cross-module swap rejected.
	bMod2, err := qSvc.BookWasher(ctx, uMod2, "modulo-2")
	if err != nil {
		t.Fatalf("book uMod2: %v", err)
	}
	if _, err := swapSvc.RequestSwap(ctx, u1, b1.WasherTurn.ID, bMod2.WasherTurn.ID); !errors.Is(err, domain.ErrSwapNotEligible) {
		t.Fatalf("cross-module swap err = %v, want ErrSwapNotEligible", err)
	}
	// Dryer direct swap rejected.
	if _, err := swapSvc.RequestSwap(ctx, u1, b1.DryerTurn.ID, b2.DryerTurn.ID); !errors.Is(err, domain.ErrSwapNotEligible) {
		t.Fatalf("dryer swap err = %v, want ErrSwapNotEligible", err)
	}

	// u2 requests swap with u1 (waiting <-> ready!).
	reqRes, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u2->u1: %v", err)
	}
	if reqRes.Swap.Status != domain.SwapPending {
		t.Fatalf("swap status = %s, want pending", reqRes.Swap.Status)
	}
	if reqRes.WhatsApp == nil || !reqRes.WhatsApp.HasPhone || reqRes.WhatsApp.Message != "Te pedí intercambiar turno en Lavarropas (Módulo 1). Revisalo en la web." {
		t.Fatalf("RequestSwap WhatsApp = %+v", reqRes.WhatsApp)
	}

	// Max 1 pending outgoing per requester -> second request from b2 returns ErrConflict.
	if _, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b3.WasherTurn.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate pending outgoing swap err = %v, want ErrConflict", err)
	}

	// Competing swap from u3 -> u1 (so we verify AcceptSwap(u2->u1) cancels u3->u1).
	compRes, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u3->u1: %v", err)
	}

	// Check ListPendingSwapsForUser for u1 (2 incoming) and u2 (1 outgoing).
	u1Pending, err := swapSvc.ListPendingSwapsForUser(ctx, u1.ID)
	if err != nil || len(u1Pending) != 2 {
		t.Fatalf("ListPendingSwapsForUser u1 = %+v (err=%v), want 2", u1Pending, err)
	}
	u2Pending, err := swapSvc.ListPendingSwapsForUser(ctx, u2.ID)
	if err != nil || len(u2Pending) != 1 || !u2Pending[0].IsOutgoing {
		t.Fatalf("ListPendingSwapsForUser u2 = %+v (err=%v), want 1 outgoing", u2Pending, err)
	}

	// Only target (u1) can accept.
	if _, err := swapSvc.AcceptSwap(ctx, u2, reqRes.Swap.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-target AcceptSwap err = %v, want ErrForbidden", err)
	}

	// u1 accepts swap with u2 -> atomic exchange of washer (ready <-> waiting) AND linked dryers!
	clk.Set(time.Date(2026, 5, 12, 8, 15, 0, 0, loc))
	accRes, err := swapSvc.AcceptSwap(ctx, u1, reqRes.Swap.ID)
	if err != nil {
		t.Fatalf("AcceptSwap u1: %v", err)
	}
	if accRes.Swap.Status != domain.SwapAccepted {
		t.Fatalf("accepted swap status = %s, want accepted", accRes.Swap.Status)
	}
	if accRes.WhatsApp == nil || !accRes.WhatsApp.HasPhone || accRes.WhatsApp.Message != "Acepté el intercambio de turno en Lavarropas (Módulo 1)." {
		t.Fatalf("AcceptSwap WhatsApp = %+v", accRes.WhatsApp)
	}

	// Verify washer positions & statuses swapped cleanly!
	w1After, _ := store.Queries().GetTurnByID(ctx, b1.WasherTurn.ID)
	w2After, _ := store.Queries().GetTurnByID(ctx, b2.WasherTurn.ID)
	if w2After.QueuePosition != 1 || w2After.Status != string(domain.StatusReady) || w2After.ReadyAt == nil {
		t.Fatalf("b2 washer after swap = (pos=%d, status=%s, ready_at=%v), want (1, ready, non-nil)", w2After.QueuePosition, w2After.Status, w2After.ReadyAt)
	}
	if w1After.QueuePosition != 2 || w1After.Status != string(domain.StatusWaiting) || w1After.ReadyAt != nil {
		t.Fatalf("b1 washer after swap = (pos=%d, status=%s, ready_at=%v), want (2, waiting, nil)", w1After.QueuePosition, w1After.Status, w1After.ReadyAt)
	}

	// Verify linked dryers swapped positions too!
	d1After, _ := store.Queries().GetTurnByID(ctx, b1.DryerTurn.ID)
	d2After, _ := store.Queries().GetTurnByID(ctx, b2.DryerTurn.ID)
	if d2After.QueuePosition != 1 || d1After.QueuePosition != 2 {
		t.Fatalf("dryers after swap pos = (d2=%d, d1=%d), want (1, 2)", d2After.QueuePosition, d1After.QueuePosition)
	}

	// Verify competing swap u3->u1 was cancelled automatically!
	compAfter, _ := store.Queries().GetSwapRequestByID(ctx, compRes.Swap.ID)
	if compAfter.Status != string(domain.SwapCancelled) {
		t.Fatalf("competing swap status = %s, want cancelled", compAfter.Status)
	}

	// Verify requester u2 got in-app notification for swap_accepted.
	u2Inbox, err := notifSvc.ListForUser(ctx, u2.ID, 20)
	if err != nil {
		t.Fatalf("u2 inbox: %v", err)
	}
	if u2Inbox.UnreadCount == 0 || u2Inbox.Items[0].Kind != "swap_accepted" {
		t.Fatalf("u2 inbox missing swap_accepted: %+v", u2Inbox)
	}

	// Reject & Cancel flows: u3 requests swap with u1, u1 rejects -> notifies u3 (phoneless fallback!).
	req3, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u3->u1: %v", err)
	}
	rejRes, err := swapSvc.RejectSwap(ctx, u1, req3.Swap.ID)
	if err != nil {
		t.Fatalf("RejectSwap u1: %v", err)
	}
	if rejRes.Swap.Status != domain.SwapRejected {
		t.Fatalf("rejected swap status = %s, want rejected", rejRes.Swap.Status)
	}
	if rejRes.WhatsApp == nil || rejRes.WhatsApp.HasPhone || rejRes.WhatsApp.FallbackNotice != notify.NoPhoneFallbackNotice {
		t.Fatalf("RejectSwap WhatsApp for phoneless u3 = %+v", rejRes.WhatsApp)
	}

	// CancelSwap by requester:
	req3Again, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u3->u1 again: %v", err)
	}
	if err := swapSvc.CancelSwap(ctx, u1, req3Again.Swap.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("target CancelSwap err = %v, want ErrForbidden", err)
	}
	if err := swapSvc.CancelSwap(ctx, u3, req3Again.Swap.ID); err != nil {
		t.Fatalf("requester CancelSwap: %v", err)
	}

	// Also verify swap when one linked dryer was already cancelled independently!
	if _, err := qSvc.CancelTurn(ctx, u1, b1.DryerTurn.ID); err != nil {
		t.Fatalf("cancel b1 dryer independently: %v", err)
	}
	req3Final, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u3->u1 after dryer cancel: %v", err)
	}
	if _, err := swapSvc.AcceptSwap(ctx, u1, req3Final.Swap.ID); err != nil {
		t.Fatalf("AcceptSwap when one dryer already cancelled: %v", err)
	}
	// Verify u3 washer is now pos 2 and u1 washer is pos 3, while d3 remained untouched at pos 3!
	w3Final, _ := store.Queries().GetTurnByID(ctx, b3.WasherTurn.ID)
	w1Final, _ := store.Queries().GetTurnByID(ctx, b1.WasherTurn.ID)
	d3Final, _ := store.Queries().GetTurnByID(ctx, b3.DryerTurn.ID)
	if w3Final.QueuePosition != 2 || w1Final.QueuePosition != 3 {
		t.Fatalf("washers after single-dryer swap = (w3=%d, w1=%d), want (2, 3)", w3Final.QueuePosition, w1Final.QueuePosition)
	}
	if d3Final.QueuePosition != 3 {
		t.Fatalf("d3 should stay at pos 3 when b1 dryer cancelled, got %d", d3Final.QueuePosition)
	}
	_ = admin
}

func TestAdminQueueService_AddReorderAndToggle(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	// Saturday 2026-05-16 10:00 (outside resident operating days)
	clk := newFakeClock(time.Date(2026, 5, 16, 10, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)
	adminQSvc := service.NewAdminQueueService(store, sched, clk.Now)

	mod1, mod2, u1, u2, u3, uMod2, admin := seedQueueUsers(t, store)

	// Non-admin rejected across all methods.
	if _, err := adminQSvc.AddTurn(ctx, u1, service.AdminAddTurnInput{
		UserID: u1.ID, ModuleID: mod1.ID, Kind: domain.KindWasher, IncludeDryer: true,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident AddTurn err = %v, want ErrForbidden", err)
	}

	// Admin adds turn for uMod2 (belongs to mod2) in mod1 on Saturday, bypassing window & module & quota!
	add1, err := adminQSvc.AddTurn(ctx, admin, service.AdminAddTurnInput{
		UserID: uMod2.ID, ModuleID: mod1.ID, Kind: domain.KindWasher, IncludeDryer: true,
	})
	if err != nil {
		t.Fatalf("admin AddTurn washer+dryer on Saturday: %v", err)
	}
	if !add1.PrimaryTurn.BypassWeeklyLimit || add1.PrimaryTurn.CreatedByUserID != admin.ID {
		t.Fatalf("admin turn bypass/creator = (%v, %d), want (true, %d)", add1.PrimaryTurn.BypassWeeklyLimit, add1.PrimaryTurn.CreatedByUserID, admin.ID)
	}
	if add1.PrimaryTurn.Status != domain.StatusReady {
		t.Fatalf("admin first turn at 10:00 status = %s, want ready", add1.PrimaryTurn.Status)
	}
	if add1.DryerTurn == nil || add1.DryerTurn.LinkedTurnID == nil || *add1.DryerTurn.LinkedTurnID != add1.PrimaryTurn.ID {
		t.Fatalf("expected linked dryer turn, got %+v", add1.DryerTurn)
	}

	// Admin adds washer WITHOUT dryer for u1.
	add2, err := adminQSvc.AddTurn(ctx, admin, service.AdminAddTurnInput{
		UserID: u1.ID, ModuleID: mod1.ID, Kind: domain.KindWasher, IncludeDryer: false,
	})
	if err != nil {
		t.Fatalf("admin AddTurn washer without dryer: %v", err)
	}
	if add2.DryerTurn != nil {
		t.Fatalf("expected nil DryerTurn when IncludeDryer=false, got %+v", add2.DryerTurn)
	}

	// Admin adds washer+dryer for u2 and u3 so we have 4 washer turns on mod1.
	add3, err := adminQSvc.AddTurn(ctx, admin, service.AdminAddTurnInput{
		UserID: u2.ID, ModuleID: mod1.ID, Kind: domain.KindWasher, IncludeDryer: true,
	})
	if err != nil {
		t.Fatalf("admin AddTurn u2: %v", err)
	}

	// Admin adds standalone dryer in mod2.
	addDryerOnly, err := adminQSvc.AddTurn(ctx, admin, service.AdminAddTurnInput{
		UserID: u3.ID, ModuleID: mod2.ID, Kind: domain.KindDryer,
	})
	if err != nil {
		t.Fatalf("admin AddTurn standalone dryer: %v", err)
	}
	if addDryerOnly.PrimaryTurn.LinkedTurnID != nil || addDryerOnly.PrimaryTurn.Status != domain.StatusReady {
		t.Fatalf("standalone dryer = %+v, want nil linked_turn_id and ready", addDryerOnly.PrimaryTurn)
	}

	// Inactive user rejected with ErrUserInactive.
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")
	if _, err := adminUserSvc.SetUserActive(ctx, admin, u3.ID, false); err != nil {
		t.Fatalf("deactivate u3: %v", err)
	}
	if _, err := adminQSvc.AddTurn(ctx, admin, service.AdminAddTurnInput{
		UserID: u3.ID, ModuleID: mod1.ID, Kind: domain.KindWasher,
	}); !errors.Is(err, domain.ErrUserInactive) {
		t.Fatalf("AddTurn for inactive user err = %v, want ErrUserInactive", err)
	}

	// Create pending swap between add2 (u1) and add3 (u2) to verify ReorderQueue cancels it!
	swapReq, err := swapSvc.RequestSwap(ctx, u1, add2.PrimaryTurn.ID, add3.PrimaryTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap add2->add3: %v", err)
	}

	// Invalid permutations on washer1 must return ErrValidation without changing queue.
	washer1ID := add1.PrimaryTurn.MachineID
	if err := adminQSvc.ReorderQueue(ctx, admin, washer1ID, []int64{add1.PrimaryTurn.ID, add2.PrimaryTurn.ID}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing ID reorder err = %v, want ErrValidation", err)
	}
	if err := adminQSvc.ReorderQueue(ctx, admin, washer1ID, []int64{add1.PrimaryTurn.ID, add1.PrimaryTurn.ID, add2.PrimaryTurn.ID}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate ID reorder err = %v, want ErrValidation", err)
	}

	// Reorder unstarted turns when NO running turn: put add3 first -> add3 becomes ready, add1 becomes waiting, swap cancelled!
	if err := adminQSvc.ReorderQueue(ctx, admin, washer1ID, []int64{add3.PrimaryTurn.ID, add2.PrimaryTurn.ID, add1.PrimaryTurn.ID}); err != nil {
		t.Fatalf("ReorderQueue (no running): %v", err)
	}
	t3After, _ := store.Queries().GetTurnByID(ctx, add3.PrimaryTurn.ID)
	t2After, _ := store.Queries().GetTurnByID(ctx, add2.PrimaryTurn.ID)
	t1After, _ := store.Queries().GetTurnByID(ctx, add1.PrimaryTurn.ID)
	if t3After.QueuePosition != 1 || t3After.Status != string(domain.StatusReady) {
		t.Fatalf("add3 after reorder = (pos=%d, status=%s), want (1, ready)", t3After.QueuePosition, t3After.Status)
	}
	if t2After.QueuePosition != 2 || t2After.Status != string(domain.StatusWaiting) || t1After.QueuePosition != 3 || t1After.Status != string(domain.StatusWaiting) {
		t.Fatalf("add2/add1 after reorder = (%d/%s, %d/%s), want (2/waiting, 3/waiting)", t2After.QueuePosition, t2After.Status, t1After.QueuePosition, t1After.Status)
	}
	swapAfterReorder, _ := store.Queries().GetSwapRequestByID(ctx, swapReq.Swap.ID)
	if swapAfterReorder.Status != string(domain.SwapCancelled) {
		t.Fatalf("swap status after reorder = %s, want cancelled", swapAfterReorder.Status)
	}

	// Start add3 (running at pos 1), then reorder remaining [add1, add2] -> rejects including add3, accepts [add1, add2] setting pos 2 & 3!
	if _, err := qSvc.StartTurn(ctx, u2, add3.PrimaryTurn.ID); err != nil {
		t.Fatalf("start add3: %v", err)
	}
	if err := adminQSvc.ReorderQueue(ctx, admin, washer1ID, []int64{add3.PrimaryTurn.ID, add1.PrimaryTurn.ID, add2.PrimaryTurn.ID}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("reorder including running turn err = %v, want ErrValidation", err)
	}
	if err := adminQSvc.ReorderQueue(ctx, admin, washer1ID, []int64{add1.PrimaryTurn.ID, add2.PrimaryTurn.ID}); err != nil {
		t.Fatalf("reorder remaining waiting turns: %v", err)
	}
	t1After2, _ := store.Queries().GetTurnByID(ctx, add1.PrimaryTurn.ID)
	t2After2, _ := store.Queries().GetTurnByID(ctx, add2.PrimaryTurn.ID)
	if t1After2.QueuePosition != 2 || t2After2.QueuePosition != 3 {
		t.Fatalf("positions after reorder with running = (%d, %d), want (2, 3)", t1After2.QueuePosition, t2After2.QueuePosition)
	}

	// ToggleMachine: disable dryer1, complete add3 (u2) washer, re-enable dryer1 -> add3's dryer auto-promotes to ready!
	dryer1ID := add3.DryerTurn.MachineID
	mDis, err := adminQSvc.ToggleMachine(ctx, admin, dryer1ID, false)
	if err != nil || mDis.Enabled {
		t.Fatalf("ToggleMachine disable dryer = (%+v, %v)", mDis, err)
	}
	// Verify dryer turns still active (add1.DryerTurn pos 1, add3.DryerTurn pos 2). Cancel add1.DryerTurn via admin so add3.DryerTurn is front!
	if _, err := qSvc.CancelTurn(ctx, admin, add1.DryerTurn.ID); err != nil {
		t.Fatalf("admin cancel add1 dryer: %v", err)
	}
	if _, err := qSvc.ReleaseTurn(ctx, u2, add3.PrimaryTurn.ID); err != nil {
		t.Fatalf("release add3 washer: %v", err)
	}
	// While dryer disabled, add3.DryerTurn remains waiting.
	d3BeforeEnable, _ := store.Queries().GetTurnByID(ctx, add3.DryerTurn.ID)
	if d3BeforeEnable.Status != string(domain.StatusWaiting) {
		t.Fatalf("add3 dryer while disabled = %s, want waiting", d3BeforeEnable.Status)
	}
	// Re-enable dryer1 -> immediately promotes add3.DryerTurn to ready!
	mEn, err := adminQSvc.ToggleMachine(ctx, admin, dryer1ID, true)
	if err != nil || !mEn.Enabled {
		t.Fatalf("ToggleMachine enable dryer = (%+v, %v)", mEn, err)
	}
	d3AfterEnable, _ := store.Queries().GetTurnByID(ctx, add3.DryerTurn.ID)
	if d3AfterEnable.Status != string(domain.StatusReady) {
		t.Fatalf("add3 dryer after re-enable = %s, want ready", d3AfterEnable.Status)
	}
}

func TestNudgeOvertime_CooldownAndConcurrency(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()
	loc := mustLoadBA(t)
	sched := domain.NewSchedule(loc)
	clk := newFakeClock(time.Date(2026, 5, 12, 8, 0, 0, 0, loc))

	inApp := notify.NewInAppNotifier(store, clk.Now)
	qSvc := service.NewQueueService(store, sched, clk.Now)
	qSvc.SetNotifier(inApp)
	notifSvc := service.NewNotificationService(store, clk.Now)

	mod1, _, u1, u2, _, _, _ := seedQueueUsers(t, store)
	b1, err := qSvc.BookWasher(ctx, u1, mod1.Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	if _, err := qSvc.BookWasher(ctx, u2, mod1.Slug); err != nil {
		t.Fatalf("book u2: %v", err)
	}
	if _, err := qSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start b1: %v", err)
	}

	countNudges := func() (int, int) {
		evts, err := store.Queries().ListTurnEventsByTurn(ctx, &b1.WasherTurn.ID)
		if err != nil {
			t.Fatalf("ListTurnEventsByTurn: %v", err)
		}
		evtCount := 0
		for _, e := range evts {
			if e.EventType == string(domain.EventNudgeSent) {
				evtCount++
			}
		}
		inbox, err := notifSvc.ListForUser(ctx, u1.ID, 50)
		if err != nil {
			t.Fatalf("ListForUser: %v", err)
		}
		notifCount := 0
		for _, n := range inbox.Items {
			if n.Kind == "overtime_nudge" {
				notifCount++
			}
		}
		return evtCount, notifCount
	}

	// 1. First nudge at 08:46:00 (1m overtime) succeeds.
	clk.Set(time.Date(2026, 5, 12, 8, 46, 0, 0, loc))
	if _, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID); err != nil {
		t.Fatalf("first NudgeOvertime: %v", err)
	}
	if ev, nf := countNudges(); ev != 1 || nf != 1 {
		t.Fatalf("after 1st nudge counts = (events=%d, notifs=%d), want (1, 1)", ev, nf)
	}

	// 2. Immediate duplicate and 4m59s later are rejected with ErrNudgeCooldown; DB unchanged.
	if _, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID); !errors.Is(err, domain.ErrNudgeCooldown) {
		t.Fatalf("immediate repeat nudge err = %v, want ErrNudgeCooldown", err)
	}
	clk.Set(time.Date(2026, 5, 12, 8, 50, 59, 0, loc))
	if _, err := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID); !errors.Is(err, domain.ErrNudgeCooldown) {
		t.Fatalf("nudge at 4m59s err = %v, want ErrNudgeCooldown", err)
	}
	if ev, nf := countNudges(); ev != 1 || nf != 1 {
		t.Fatalf("after rejected nudges counts = (events=%d, notifs=%d), want (1, 1)", ev, nf)
	}

	// 3. Exactly after 5m cooldown (08:51:00), 5 concurrent nudges serialize inside InTx:
	// exactly 1 succeeds and 4 fail with ErrNudgeCooldown.
	clk.Set(time.Date(2026, 5, 12, 8, 51, 0, 0, loc))
	var okCount atomic.Int32
	var cooldownCount atomic.Int32
	var otherErrCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, nudgeErr := qSvc.NudgeOvertime(ctx, u2, b1.WasherTurn.ID)
			switch {
			case nudgeErr == nil:
				okCount.Add(1)
			case errors.Is(nudgeErr, domain.ErrNudgeCooldown):
				cooldownCount.Add(1)
			default:
				otherErrCount.Add(1)
			}
		}()
	}
	wg.Wait()

	if okCount.Load() != 1 || cooldownCount.Load() != 4 || otherErrCount.Load() != 0 {
		t.Fatalf("concurrent nudge results: ok=%d cooldown=%d other=%d, want ok=1 cooldown=4 other=0",
			okCount.Load(), cooldownCount.Load(), otherErrCount.Load())
	}
	if ev, nf := countNudges(); ev != 2 || nf != 2 {
		t.Fatalf("after concurrent burst counts = (events=%d, notifs=%d), want (2, 2)", ev, nf)
	}
}
