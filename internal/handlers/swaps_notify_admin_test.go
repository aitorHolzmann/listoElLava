package handlers_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestSwapsNotifyAndAdminQueueHandlers(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	clk := &handlerClock{now: time.Date(2026, 5, 12, 8, 0, 0, 0, loc)}
	sched := domain.NewSchedule(loc)

	inApp := notify.NewInAppNotifier(store, clk.Now)
	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")
	queueSvc := service.NewQueueService(store, sched, clk.Now)
	queueSvc.SetNotifier(inApp)
	swapSvc := service.NewSwapService(store, sched, clk.Now, inApp)
	notifSvc := service.NewNotificationService(store, clk.Now)
	adminQueueSvc := service.NewAdminQueueService(store, sched, clk.Now)

	if err := authSvc.BootstrapAdmin(ctx, "admin@s4handler.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@s4handler.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	u1, u1Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana", Email: "ana@s4.test", ModuleID: mods[0].ID, Room: "1A", Phone: "11 1111 1111", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	u2, u2Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto", Email: "beto@s4.test", ModuleID: mods[0].ID, Room: "2B", Phone: "11 2222 2222", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u2: %v", err)
	}
	u3, u3Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Cora", Email: "cora@s4.test", ModuleID: mods[0].ID, Room: "3C", Phone: "", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u3: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		AdminUsers:    adminUserSvc,
		Queue:         queueSvc,
		Swaps:         swapSvc,
		Notifications: notifSvc,
		AdminQueue:    adminQueueSvc,
		Schedule:      sched,
		SecureCookies: true,
	})

	login := func(email, pass string) *http.Cookie {
		form := url.Values{"email": {email}, "password": {pass}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("login %s = %d", email, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == handlers.SessionCookieName {
				return c
			}
		}
		t.Fatalf("missing cookie for %s", email)
		return nil
	}

	adminCookie := login("admin@s4handler.test", "AdminPass123")
	u1Cookie := login(u1.Email, u1Pass)
	u2Cookie := login(u2.Email, u2Pass)
	u3Cookie := login(u3.Email, u3Pass)

	// Book u1, u2, u3.
	b1, err := queueSvc.BookWasher(ctx, u1, mods[0].Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := queueSvc.BookWasher(ctx, u2, mods[0].Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	b3, err := queueSvc.BookWasher(ctx, u3, mods[0].Slug)
	if err != nil {
		t.Fatalf("book u3: %v", err)
	}

	// 1. Swap request (u2 -> u1) via HTMX returns ActionFeedbackFragment with Abrir WhatsApp link.
	swapForm := url.Values{
		"requester_turn_id": {strconv.FormatInt(b2.WasherTurn.ID, 10)},
		"target_turn_id":    {strconv.FormatInt(b1.WasherTurn.ID, 10)},
	}
	swapReq := httptest.NewRequest(http.MethodPost, "/swaps", strings.NewReader(swapForm.Encode()))
	swapReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	swapReq.Header.Set("HX-Request", "true")
	swapReq.AddCookie(u2Cookie)
	swapRec := httptest.NewRecorder()
	router.ServeHTTP(swapRec, swapReq)
	if swapRec.Code != http.StatusOK {
		t.Fatalf("POST /swaps status = %d, body=%s", swapRec.Code, swapRec.Body.String())
	}
	if !strings.Contains(swapRec.Body.String(), "https://wa.me/5491111111111?text=") || !strings.Contains(swapRec.Body.String(), "Abrir WhatsApp") {
		t.Fatalf("POST /swaps HTMX missing wa.me link: %s", swapRec.Body.String())
	}

	// Look up pending swap ID.
	u1Swaps, err := swapSvc.ListPendingSwapsForUser(ctx, u1.ID)
	if err != nil || len(u1Swaps) != 1 {
		t.Fatalf("ListPendingSwapsForUser u1 = %+v (err=%v)", u1Swaps, err)
	}
	swapIDStr := strconv.FormatInt(u1Swaps[0].ID, 10)

	// Non-target u2 cannot accept -> 403.
	forbidAcc := httptest.NewRequest(http.MethodPost, "/swaps/"+swapIDStr+"/accept", nil)
	forbidAcc.AddCookie(u2Cookie)
	forbidAccRec := httptest.NewRecorder()
	router.ServeHTTP(forbidAccRec, forbidAcc)
	if forbidAccRec.Code != http.StatusForbidden {
		t.Fatalf("non-target accept status = %d, want 403", forbidAccRec.Code)
	}

	// Target u1 accepts via HTMX -> returns wa.me link to u2.
	accReq := httptest.NewRequest(http.MethodPost, "/swaps/"+swapIDStr+"/accept", nil)
	accReq.Header.Set("HX-Request", "true")
	accReq.AddCookie(u1Cookie)
	accRec := httptest.NewRecorder()
	router.ServeHTTP(accRec, accReq)
	if accRec.Code != http.StatusOK || !strings.Contains(accRec.Body.String(), "https://wa.me/5491122222222?text=") {
		t.Fatalf("POST /swaps/%s/accept = (%d, %s)", swapIDStr, accRec.Code, accRec.Body.String())
	}

	// u3 requests swap with u1, u1 rejects -> phoneless fallback notice!
	swap3Form := url.Values{
		"requester_turn_id": {strconv.FormatInt(b3.WasherTurn.ID, 10)},
		"target_turn_id":    {strconv.FormatInt(b1.WasherTurn.ID, 10)},
	}
	swap3Req := httptest.NewRequest(http.MethodPost, "/swaps", strings.NewReader(swap3Form.Encode()))
	swap3Req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	swap3Req.AddCookie(u3Cookie)
	swap3Rec := httptest.NewRecorder()
	router.ServeHTTP(swap3Rec, swap3Req)
	if swap3Rec.Code != http.StatusOK {
		t.Fatalf("POST /swaps non-HTMX status = %d, body=%s", swap3Rec.Code, swap3Rec.Body.String())
	}

	// Target u1 rejects -> phoneless fallback notice!
	u1Swaps2, _ := swapSvc.ListPendingSwapsForUser(ctx, u1.ID)
	rejReq := httptest.NewRequest(http.MethodPost, "/swaps/"+strconv.FormatInt(u1Swaps2[0].ID, 10)+"/reject", nil)
	rejReq.Header.Set("HX-Request", "true")
	rejReq.AddCookie(u1Cookie)
	rejRec := httptest.NewRecorder()
	router.ServeHTTP(rejRec, rejReq)
	if rejRec.Code != http.StatusOK || !strings.Contains(rejRec.Body.String(), notify.NoPhoneFallbackNotice) {
		t.Fatalf("POST reject phoneless = (%d, %s)", rejRec.Code, rejRec.Body.String())
	}

	// u3 requests swap again, checks GET /notifications shows pending swap, then cancels via POST /swaps/{id}/cancel.
	swap3CancelReq := httptest.NewRequest(http.MethodPost, "/swaps", strings.NewReader(swap3Form.Encode()))
	swap3CancelReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	swap3CancelReq.AddCookie(u3Cookie)
	swap3CancelRec := httptest.NewRecorder()
	router.ServeHTTP(swap3CancelRec, swap3CancelReq)
	if swap3CancelRec.Code != http.StatusOK {
		t.Fatalf("POST /swaps for cancel = %d", swap3CancelRec.Code)
	}
	u3Swaps, _ := swapSvc.ListPendingSwapsForUser(ctx, u3.ID)
	if len(u3Swaps) != 1 {
		t.Fatalf("expected 1 pending swap for u3, got %d", len(u3Swaps))
	}
	u1NotifWithSwap := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	u1NotifWithSwap.AddCookie(u1Cookie)
	u1NotifWithSwapRec := httptest.NewRecorder()
	router.ServeHTTP(u1NotifWithSwapRec, u1NotifWithSwap)
	if u1NotifWithSwapRec.Code != http.StatusOK || !strings.Contains(u1NotifWithSwapRec.Body.String(), "Intercambios pendientes") {
		t.Fatalf("GET /notifications missing pending swaps section: %s", u1NotifWithSwapRec.Body.String())
	}
	cancelSwapReq := httptest.NewRequest(http.MethodPost, "/swaps/"+strconv.FormatInt(u3Swaps[0].ID, 10)+"/cancel", nil)
	cancelSwapReq.AddCookie(u3Cookie)
	cancelSwapRec := httptest.NewRecorder()
	router.ServeHTTP(cancelSwapRec, cancelSwapReq)
	if cancelSwapRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /swaps/%d/cancel = %d, want 303", u3Swaps[0].ID, cancelSwapRec.Code)
	}

	// 2. b2 (u2) is now pos 1 ready! u2 starts b2 at 08:00, enters overtime at 08:48, u1 (now pos 2) nudges via HTMX!
	if _, err := queueSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("start b2: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 8, 48, 0, 0, loc))

	nudgeReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(b2.WasherTurn.ID, 10)+"/nudge", nil)
	nudgeReq.Header.Set("HX-Request", "true")
	nudgeReq.AddCookie(u1Cookie)
	nudgeRec := httptest.NewRecorder()
	router.ServeHTTP(nudgeRec, nudgeReq)
	if nudgeRec.Code != http.StatusOK || !strings.Contains(nudgeRec.Body.String(), "https://wa.me/5491122222222?text=") {
		t.Fatalf("POST /turns/%d/nudge = (%d, %s)", b2.WasherTurn.ID, nudgeRec.Code, nudgeRec.Body.String())
	}

	// Immediate duplicate nudge hits cooldown -> 429 Too Many Requests with Retry-After.
	nudgeDupReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(b2.WasherTurn.ID, 10)+"/nudge", nil)
	nudgeDupReq.Header.Set("HX-Request", "true")
	nudgeDupReq.AddCookie(u1Cookie)
	nudgeDupRec := httptest.NewRecorder()
	router.ServeHTTP(nudgeDupRec, nudgeDupReq)
	if nudgeDupRec.Code != http.StatusTooManyRequests {
		t.Fatalf("duplicate POST /turns/%d/nudge status = %d, want 429 (body: %s)", b2.WasherTurn.ID, nudgeDupRec.Code, nudgeDupRec.Body.String())
	}
	if nudgeDupRec.Header().Get("Retry-After") == "" {
		t.Fatalf("duplicate nudge 429 missing Retry-After header")
	}

	// 3. u2 releases b2 via HTMX -> renders ActionFeedbackFragment with wa.me link to u1.
	relReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(b2.WasherTurn.ID, 10)+"/release", nil)
	relReq.Header.Set("HX-Request", "true")
	relReq.AddCookie(u2Cookie)
	relRec := httptest.NewRecorder()
	router.ServeHTTP(relRec, relReq)
	if relRec.Code != http.StatusOK || !strings.Contains(relRec.Body.String(), "https://wa.me/5491111111111?text=") {
		t.Fatalf("HTMX release = (%d, %s)", relRec.Code, relRec.Body.String())
	}

	// 4. u1 cancels b1 via HTMX -> next is u3 (Cora, NO phone) -> renders fallback notice!
	canReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(b1.WasherTurn.ID, 10)+"/cancel", nil)
	canReq.Header.Set("HX-Request", "true")
	canReq.AddCookie(u1Cookie)
	canRec := httptest.NewRecorder()
	router.ServeHTTP(canRec, canReq)
	if canRec.Code != http.StatusOK || !strings.Contains(canRec.Body.String(), notify.NoPhoneFallbackNotice) {
		t.Fatalf("HTMX cancel = (%d, %s)", canRec.Code, canRec.Body.String())
	}

	// 5. GET /notifications (full vs HX-Request) and POST /notifications/{id}/read.
	notifFull := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	notifFull.AddCookie(u2Cookie)
	notifFullRec := httptest.NewRecorder()
	router.ServeHTTP(notifFullRec, notifFull)
	if notifFullRec.Code != http.StatusOK || !strings.Contains(strings.ToLower(notifFullRec.Body.String()), "<!doctype html>") {
		t.Fatalf("GET /notifications full = (%d, %s)", notifFullRec.Code, notifFullRec.Body.String())
	}

	notifFrag := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	notifFrag.Header.Set("HX-Request", "true")
	notifFrag.AddCookie(u2Cookie)
	notifFragRec := httptest.NewRecorder()
	router.ServeHTTP(notifFragRec, notifFrag)
	if notifFragRec.Code != http.StatusOK || strings.Contains(strings.ToLower(notifFragRec.Body.String()), "<!doctype html>") {
		t.Fatalf("GET /notifications HTMX fragment = (%d, %s)", notifFragRec.Code, notifFragRec.Body.String())
	}

	u2Inbox, _ := notifSvc.ListForUser(ctx, u2.ID, 10)
	if len(u2Inbox.Items) == 0 {
		t.Fatalf("expected u2 notifications")
	}
	nIDStr := strconv.FormatInt(u2Inbox.Items[0].ID, 10)

	// u1 cannot mark u2's notification read (404).
	badRead := httptest.NewRequest(http.MethodPost, "/notifications/"+nIDStr+"/read", nil)
	badRead.AddCookie(u1Cookie)
	badReadRec := httptest.NewRecorder()
	router.ServeHTTP(badReadRec, badRead)
	if badReadRec.Code != http.StatusNotFound {
		t.Fatalf("wrong user mark read = %d, want 404", badReadRec.Code)
	}

	readReq := httptest.NewRequest(http.MethodPost, "/notifications/"+nIDStr+"/read", nil)
	readReq.Header.Set("HX-Request", "true")
	readReq.AddCookie(u2Cookie)
	readRec := httptest.NewRecorder()
	router.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("mark read = %d, body=%s", readRec.Code, readRec.Body.String())
	}

	// 6. Admin queue/machine routes: resident -> 403; CSRF cross-origin -> 403; admin succeeds!
	forbidAdmin := httptest.NewRequest(http.MethodPost, "/admin/turns", nil)
	forbidAdmin.AddCookie(u1Cookie)
	forbidAdminRec := httptest.NewRecorder()
	router.ServeHTTP(forbidAdminRec, forbidAdmin)
	if forbidAdminRec.Code != http.StatusForbidden {
		t.Fatalf("resident POST /admin/turns = %d, want 403", forbidAdminRec.Code)
	}

	csrfAdmin := httptest.NewRequest(http.MethodPost, "/admin/machines/1/toggle", strings.NewReader("enabled=false"))
	csrfAdmin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	csrfAdmin.Host = "lavadero.local"
	csrfAdmin.Header.Set("Origin", "https://evil.example")
	csrfAdmin.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfAdmin.AddCookie(adminCookie)
	csrfAdminRec := httptest.NewRecorder()
	router.ServeHTTP(csrfAdminRec, csrfAdmin)
	if csrfAdminRec.Code != http.StatusForbidden {
		t.Fatalf("CSRF cross-site POST /admin/machines/1/toggle = %d, want 403", csrfAdminRec.Code)
	}

	// Admin adds turn for u1.
	addTurnForm := url.Values{
		"user_id":       {strconv.FormatInt(u1.ID, 10)},
		"module_id":     {strconv.FormatInt(mods[0].ID, 10)},
		"kind":          {"washer"},
		"include_dryer": {"true"},
	}
	addTurnReq := httptest.NewRequest(http.MethodPost, "/admin/turns", strings.NewReader(addTurnForm.Encode()))
	addTurnReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addTurnReq.AddCookie(adminCookie)
	addTurnRec := httptest.NewRecorder()
	router.ServeHTTP(addTurnRec, addTurnReq)
	if addTurnRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/turns = (%d, %s)", addTurnRec.Code, addTurnRec.Body.String())
	}

	// Admin reorders washer queue (now b3 and admin-added turn) -> verify 200 HTMX.
	washerTurns, _ := store.Queries().ListActiveTurnsByMachine(ctx, b3.WasherTurn.MachineID)
	if len(washerTurns) != 2 {
		t.Fatalf("expected 2 active washer turns, got %d", len(washerTurns))
	}
	reordForm := url.Values{
		"turn_ids": {strconv.FormatInt(washerTurns[1].ID, 10) + "," + strconv.FormatInt(washerTurns[0].ID, 10)},
	}
	reordReq := httptest.NewRequest(http.MethodPost, "/admin/machines/"+strconv.FormatInt(b3.WasherTurn.MachineID, 10)+"/reorder", strings.NewReader(reordForm.Encode()))
	reordReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reordReq.Header.Set("HX-Request", "true")
	reordReq.AddCookie(adminCookie)
	reordRec := httptest.NewRecorder()
	router.ServeHTTP(reordRec, reordReq)
	if reordRec.Code != http.StatusOK {
		t.Fatalf("POST reorder = (%d, %s)", reordRec.Code, reordRec.Body.String())
	}

	// Invalid reorder permutation -> 422.
	badReordForm := url.Values{"turn_ids": {strconv.FormatInt(washerTurns[0].ID, 10)}}
	badReordReq := httptest.NewRequest(http.MethodPost, "/admin/machines/"+strconv.FormatInt(b3.WasherTurn.MachineID, 10)+"/reorder", strings.NewReader(badReordForm.Encode()))
	badReordReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badReordReq.AddCookie(adminCookie)
	badReordRec := httptest.NewRecorder()
	router.ServeHTTP(badReordRec, badReordReq)
	if badReordRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST invalid reorder = %d, want 422", badReordRec.Code)
	}

	// Admin toggles dryer disabled -> 200 HTMX.
	togForm := url.Values{"enabled": {"false"}}
	togReq := httptest.NewRequest(http.MethodPost, "/admin/machines/"+strconv.FormatInt(b3.DryerTurn.MachineID, 10)+"/toggle", strings.NewReader(togForm.Encode()))
	togReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	togReq.Header.Set("HX-Request", "true")
	togReq.AddCookie(adminCookie)
	togRec := httptest.NewRecorder()
	router.ServeHTTP(togRec, togReq)
	if togRec.Code != http.StatusOK {
		t.Fatalf("POST toggle = (%d, %s)", togRec.Code, togRec.Body.String())
	}
}
