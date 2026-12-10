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

func TestSwapsNotifyAdminHandlers_ODDProbes_PrivacyCSRFAuthAndDeactivatedAdmin(t *testing.T) {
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

	if err := authSvc.BootstrapAdmin(ctx, "admin@s4odd.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@s4odd.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	// Second admin so we can deactivate admin2 via service and test its active session rejection.
	admin2, admin2Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Super Two", Email: "admin2@s4odd.test", ModuleID: mods[0].ID, Room: "0A", Phone: "11 9999 0000", Role: domain.RoleAdmin,
	})
	if err != nil {
		t.Fatalf("create admin2: %v", err)
	}

	u1, u1Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Perez", Email: "ana-secret@s4odd.test", ModuleID: mods[0].ID, Room: "1A", Phone: "11 9876 5432", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	u2, u2Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto Diaz", Email: "beto-secret@s4odd.test", ModuleID: mods[0].ID, Room: "2B", Phone: "11 8765 4321", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u2: %v", err)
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
		t.Fatalf("missing session cookie for %s", email)
		return nil
	}

	adminCookie := login("admin@s4odd.test", "AdminPass123")
	admin2Cookie := login(admin2.Email, admin2Pass)
	u1Cookie := login(u1.Email, u1Pass)
	u2Cookie := login(u2.Email, u2Pass)

	// Seed turns + pending swap + unread notification for u1.
	b1, err := queueSvc.BookWasher(ctx, u1, mods[0].Slug)
	if err != nil {
		t.Fatalf("book u1: %v", err)
	}
	b2, err := queueSvc.BookWasher(ctx, u2, mods[0].Slug)
	if err != nil {
		t.Fatalf("book u2: %v", err)
	}
	swapRes, err := swapSvc.RequestSwap(ctx, u2, b2.WasherTurn.ID, b1.WasherTurn.ID)
	if err != nil {
		t.Fatalf("RequestSwap u2->u1: %v", err)
	}

	u1Inbox, err := notifSvc.ListForUser(ctx, u1.ID, 10)
	if err != nil || len(u1Inbox.Items) == 0 {
		t.Fatalf("ListForUser u1 = (%+v, %v)", u1Inbox, err)
	}
	notifIDStr := strconv.FormatInt(u1Inbox.Items[0].ID, 10)
	swapIDStr := strconv.FormatInt(swapRes.Swap.ID, 10)
	turnIDStr := strconv.FormatInt(b1.WasherTurn.ID, 10)
	washerIDStr := strconv.FormatInt(b1.WasherTurn.MachineID, 10)

	// 1. Privacy: public turn page and /notifications (full & HTMX) must show public labels only — never email, phone, or wa.me!
	assertNoLeaks := func(label, body string) {
		t.Helper()
		for _, secret := range []string{
			"ana-secret@s4odd.test",
			"beto-secret@s4odd.test",
			"admin@s4odd.test",
			"9876",
			"5432",
			"8765",
			"4321",
			"54911",
			"wa.me/",
		} {
			if strings.Contains(body, secret) {
				t.Fatalf("%s leaked %q in body:\n%s", label, secret, body)
			}
		}
	}

	for _, tc := range []struct {
		name   string
		path   string
		cookie *http.Cookie
		htmx   bool
		want   string
	}{
		{"public GET /turns/{id}", "/turns/" + turnIDStr, nil, false, "Ana Perez (1A)"},
		{"resident GET /turns/{id}", "/turns/" + turnIDStr, u2Cookie, false, "Ana Perez (1A)"},
		{"GET /notifications full", "/notifications", u1Cookie, false, "Beto Diaz (2B)"},
		{"GET /notifications HTMX", "/notifications", u1Cookie, true, "Beto Diaz (2B)"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.cookie != nil {
			req.AddCookie(tc.cookie)
		}
		if tc.htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", tc.name, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.want) {
			t.Fatalf("%s missing public label %q in:\n%s", tc.name, tc.want, body)
		}
		assertNoLeaks(tc.name, body)
	}

	// 2. Unauthenticated redirects across all Slice 4 protected routes (303 for standard, 200 HX-Redirect for HTMX).
	protectedRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/notifications"},
		{http.MethodPost, "/notifications/" + notifIDStr + "/read"},
		{http.MethodPost, "/turns/" + turnIDStr + "/nudge"},
		{http.MethodPost, "/swaps"},
		{http.MethodPost, "/swaps/" + swapIDStr + "/accept"},
		{http.MethodPost, "/swaps/" + swapIDStr + "/reject"},
		{http.MethodPost, "/swaps/" + swapIDStr + "/cancel"},
		{http.MethodPost, "/admin/turns"},
		{http.MethodPost, "/admin/machines/" + washerIDStr + "/reorder"},
		{http.MethodPost, "/admin/machines/" + washerIDStr + "/toggle"},
	}

	for _, rt := range protectedRoutes {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("unauth %s %s = (%d, Location=%q), want (303, /login)", rt.method, rt.path, rec.Code, rec.Header().Get("Location"))
		}

		htmxReq := httptest.NewRequest(rt.method, rt.path, nil)
		htmxReq.Header.Set("HX-Request", "true")
		htmxRec := httptest.NewRecorder()
		router.ServeHTTP(htmxRec, htmxReq)
		if htmxRec.Code != http.StatusOK || htmxRec.Header().Get("HX-Redirect") != "/login" {
			t.Fatalf("unauth HTMX %s %s = (%d, HX-Redirect=%q), want (200, /login)", rt.method, rt.path, htmxRec.Code, htmxRec.Header().Get("HX-Redirect"))
		}
	}

	// 3. CSRF cross-site rejection across ALL Slice 4 POST routes without mutating DB state.
	csrfRoutes := []struct {
		path   string
		body   string
		cookie *http.Cookie
	}{
		{"/turns/" + turnIDStr + "/nudge", "", u2Cookie},
		{"/swaps", "requester_turn_id=" + strconv.FormatInt(b2.WasherTurn.ID, 10) + "&target_turn_id=" + turnIDStr, u2Cookie},
		{"/swaps/" + swapIDStr + "/accept", "", u1Cookie},
		{"/swaps/" + swapIDStr + "/reject", "", u1Cookie},
		{"/swaps/" + swapIDStr + "/cancel", "", u2Cookie},
		{"/notifications/" + notifIDStr + "/read", "", u1Cookie},
		{"/admin/turns", "user_id=" + strconv.FormatInt(u1.ID, 10) + "&module_id=" + strconv.FormatInt(mods[0].ID, 10) + "&kind=washer", adminCookie},
		{"/admin/machines/" + washerIDStr + "/reorder", "turn_ids=" + strconv.FormatInt(b2.WasherTurn.ID, 10) + "," + turnIDStr, adminCookie},
		{"/admin/machines/" + washerIDStr + "/toggle", "enabled=false", adminCookie},
	}

	for _, cr := range csrfRoutes {
		req := httptest.NewRequest(http.MethodPost, cr.path, strings.NewReader(cr.body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Host = "lavadero.local"
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.AddCookie(cr.cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("CSRF cross-site POST %s = %d, want 403", cr.path, rec.Code)
		}
	}

	// Confirm state stayed intact after all CSRF attempts.
	swapStillPending, err := store.Queries().GetSwapRequestByID(ctx, swapRes.Swap.ID)
	if err != nil || swapStillPending.Status != string(domain.SwapPending) {
		t.Fatalf("swap mutated after CSRF probes: %+v (err=%v)", swapStillPending, err)
	}
	u1InboxAfterCSRF, _ := notifSvc.ListForUser(ctx, u1.ID, 10)
	if u1InboxAfterCSRF.UnreadCount != u1Inbox.UnreadCount {
		t.Fatalf("unread count mutated after CSRF probe: %d != %d", u1InboxAfterCSRF.UnreadCount, u1Inbox.UnreadCount)
	}
	washerRow, _ := store.Queries().GetMachineByID(ctx, b1.WasherTurn.MachineID)
	if !washerRow.Enabled {
		t.Fatalf("washer disabled after CSRF probe")
	}

	// 4. Deactivated-admin rejection: deactivate admin2, then verify existing admin2Cookie is rejected across admin queue/machine routes!
	if _, err := adminUserSvc.SetUserActive(ctx, admin, admin2.ID, false); err != nil {
		t.Fatalf("deactivate admin2: %v", err)
	}

	for _, ar := range []struct {
		path string
		body string
	}{
		{"/admin/turns", "user_id=" + strconv.FormatInt(u1.ID, 10) + "&module_id=" + strconv.FormatInt(mods[0].ID, 10) + "&kind=washer"},
		{"/admin/machines/" + washerIDStr + "/reorder", "turn_ids=" + strconv.FormatInt(b2.WasherTurn.ID, 10) + "," + turnIDStr},
		{"/admin/machines/" + washerIDStr + "/toggle", "enabled=false"},
	} {
		req := httptest.NewRequest(http.MethodPost, ar.path, strings.NewReader(ar.body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(admin2Cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther && rec.Code != http.StatusForbidden {
			t.Fatalf("deactivated admin POST %s = %d, want 303 or 403", ar.path, rec.Code)
		}
	}

	// Confirm washer is still enabled and queue order unchanged.
	washerAfterDeact, _ := store.Queries().GetMachineByID(ctx, b1.WasherTurn.MachineID)
	if !washerAfterDeact.Enabled {
		t.Fatalf("washer was disabled by deactivated admin")
	}
	activeTurnsAfter, _ := store.Queries().ListActiveTurnsByMachine(ctx, b1.WasherTurn.MachineID)
	if len(activeTurnsAfter) != 2 || activeTurnsAfter[0].ID != b1.WasherTurn.ID || activeTurnsAfter[1].ID != b2.WasherTurn.ID {
		t.Fatalf("queue mutated by deactivated admin: %+v", activeTurnsAfter)
	}
}
