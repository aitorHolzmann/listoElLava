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
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestQueueHandlers_Integration(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	now := time.Date(2026, 5, 12, 9, 0, 0, 0, loc)
	clock := func() time.Time { return now }
	sched := domain.NewSchedule(loc)

	authSvc := service.NewAuthService(store, clock, "549")
	adminSvc := service.NewAdminUserService(store, clock, "549")
	queueSvc := service.NewQueueService(store, sched, clock)

	if err := authSvc.BootstrapAdmin(ctx, "admin@qhandler.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@qhandler.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	_, anaPass, err := adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Perez", Email: "ana-secret@example.com", ModuleID: mods[0].ID, Room: "2A", Phone: "11 4321 8765", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create ana: %v", err)
	}
	_, betoPass, err := adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto Ruiz", Email: "beto-secret@example.com", ModuleID: mods[0].ID, Room: "3B", Phone: "11 9999 0000", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create beto: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		AdminUsers:    adminSvc,
		Queue:         queueSvc,
		Schedule:      sched,
		SecureCookies: true,
	})

	loginUser := func(email, password string) *http.Cookie {
		form := url.Values{"email": {email}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("login %s status = %d", email, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == handlers.SessionCookieName {
				return c
			}
		}
		t.Fatalf("missing cookie for %s", email)
		return nil
	}

	anaCookie := loginUser("ana-secret@example.com", anaPass)
	betoCookie := loginUser("beto-secret@example.com", betoPass)

	// 1. Unauthenticated POSTs redirect to /login (303 or HX-Redirect).
	for _, p := range []string{"/modules/modulo-1/join", "/turns/1/start", "/turns/1/release", "/turns/1/cancel"} {
		req := httptest.NewRequest(http.MethodPost, p, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("unauth POST %s = (%d, %q), want (303, /login)", p, rec.Code, rec.Header().Get("Location"))
		}

		hxReq := httptest.NewRequest(http.MethodPost, p, nil)
		hxReq.Header.Set("HX-Request", "true")
		hxRec := httptest.NewRecorder()
		router.ServeHTTP(hxRec, hxReq)
		if hxRec.Code != http.StatusOK || hxRec.Header().Get("HX-Redirect") != "/login" {
			t.Fatalf("unauth HTMX POST %s = (%d, %q), want (200, /login)", p, hxRec.Code, hxRec.Header().Get("HX-Redirect"))
		}
	}

	// 2. Cross-module join returns 403 Forbidden.
	crossReq := httptest.NewRequest(http.MethodPost, "/modules/modulo-2/join", nil)
	crossReq.AddCookie(anaCookie)
	crossRec := httptest.NewRecorder()
	router.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-module join status = %d, want 403", crossRec.Code)
	}

	// 3. Ana joins modulo-1 -> redirects to /turns/{id}.
	joinReq := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
	joinReq.AddCookie(anaCookie)
	joinRec := httptest.NewRecorder()
	router.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusSeeOther {
		t.Fatalf("join status = %d, body = %s", joinRec.Code, joinRec.Body.String())
	}
	turnLoc := joinRec.Header().Get("Location")
	if !strings.HasPrefix(turnLoc, "/turns/") {
		t.Fatalf("join Location = %q, want /turns/{id}", turnLoc)
	}
	turnIDStr := strings.TrimPrefix(turnLoc, "/turns/")
	if _, err := strconv.ParseInt(turnIDStr, 10, 64); err != nil {
		t.Fatalf("invalid turn id in Location %q: %v", turnLoc, err)
	}

	// 4. Public GET /turns/{id}: shows Name (Room), status, timer label, NO email/phone, NO action buttons.
	pubReq := httptest.NewRequest(http.MethodGet, turnLoc, nil)
	pubRec := httptest.NewRecorder()
	router.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("public GET %s status = %d", turnLoc, pubRec.Code)
	}
	pubBody := pubRec.Body.String()
	if !strings.Contains(pubBody, "Ana Perez (2A)") {
		t.Fatalf("public turn view missing Name (Room): %s", pubBody)
	}
	if !strings.Contains(pubBody, "Esperando Start") {
		t.Fatalf("public turn view missing Esperando Start timer: %s", pubBody)
	}
	if strings.Contains(pubBody, "ana-secret@example.com") || strings.Contains(pubBody, "4321") || strings.Contains(pubBody, "54911") {
		t.Fatalf("public turn view leaked email or phone: %s", pubBody)
	}
	if strings.Contains(pubBody, turnLoc+"/start") || strings.Contains(pubBody, turnLoc+"/cancel") {
		t.Fatalf("public turn view should not expose action buttons: %s", pubBody)
	}

	// 5. Authenticated Ana GET /turns/{id} shows Start and Cancelar buttons, then starts -> releases.
	anaViewReq := httptest.NewRequest(http.MethodGet, turnLoc, nil)
	anaViewReq.AddCookie(anaCookie)
	anaViewRec := httptest.NewRecorder()
	router.ServeHTTP(anaViewRec, anaViewReq)
	if anaViewRec.Code != http.StatusOK || !strings.Contains(anaViewRec.Body.String(), turnLoc+"/start") {
		t.Fatalf("ana GET %s missing start action: %s", turnLoc, anaViewRec.Body.String())
	}

	startReq := httptest.NewRequest(http.MethodPost, turnLoc+"/start", nil)
	startReq.AddCookie(anaCookie)
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusSeeOther {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}

	// Now view shows Tiempo transcurrido and Marcar libre button.
	runningReq := httptest.NewRequest(http.MethodGet, turnLoc, nil)
	runningReq.AddCookie(anaCookie)
	runningRec := httptest.NewRecorder()
	router.ServeHTTP(runningRec, runningReq)
	if runningRec.Code != http.StatusOK || !strings.Contains(runningRec.Body.String(), "Tiempo transcurrido") || !strings.Contains(runningRec.Body.String(), turnLoc+"/release") {
		t.Fatalf("running GET %s unexpected body: %s", turnLoc, runningRec.Body.String())
	}

	relReq := httptest.NewRequest(http.MethodPost, turnLoc+"/release", nil)
	relReq.AddCookie(anaCookie)
	relRec := httptest.NewRecorder()
	router.ServeHTTP(relRec, relReq)
	if relRec.Code != http.StatusSeeOther {
		t.Fatalf("release status = %d, body = %s", relRec.Code, relRec.Body.String())
	}

	// 6. Beto joins via HTMX and cancels via POST /turns/{id}/cancel.
	betoJoinReq := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
	betoJoinReq.Header.Set("HX-Request", "true")
	betoJoinReq.AddCookie(betoCookie)
	betoJoinRec := httptest.NewRecorder()
	router.ServeHTTP(betoJoinRec, betoJoinReq)
	if betoJoinRec.Code != http.StatusOK || !strings.HasPrefix(betoJoinRec.Header().Get("HX-Redirect"), "/turns/") {
		t.Fatalf("HTMX join = (%d, %q), want (200, /turns/...)", betoJoinRec.Code, betoJoinRec.Header().Get("HX-Redirect"))
	}
	betoTurnLoc := betoJoinRec.Header().Get("HX-Redirect")

	cancelReq := httptest.NewRequest(http.MethodPost, betoTurnLoc+"/cancel", nil)
	cancelReq.AddCookie(betoCookie)
	cancelRec := httptest.NewRecorder()
	router.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusSeeOther {
		t.Fatalf("cancel status = %d, body = %s", cancelRec.Code, cancelRec.Body.String())
	}

	// 7. Invalid and missing turn IDs return 400 and 404.
	badIDReq := httptest.NewRequest(http.MethodGet, "/turns/not-a-number", nil)
	badIDRec := httptest.NewRecorder()
	router.ServeHTTP(badIDRec, badIDReq)
	if badIDRec.Code != http.StatusBadRequest {
		t.Fatalf("GET /turns/not-a-number status = %d, want 400", badIDRec.Code)
	}

	missingReq := httptest.NewRequest(http.MethodGet, "/turns/999999", nil)
	missingRec := httptest.NewRecorder()
	router.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("GET /turns/999999 status = %d, want 404", missingRec.Code)
	}

	// 8. Beto rebooks, Ana cannot cancel Beto's turn (403).
	betoJoin2 := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
	betoJoin2.AddCookie(betoCookie)
	betoRec2 := httptest.NewRecorder()
	router.ServeHTTP(betoRec2, betoJoin2)
	if betoRec2.Code != http.StatusSeeOther {
		t.Fatalf("beto rebook status = %d", betoRec2.Code)
	}
	betoTurn2 := betoRec2.Header().Get("Location")

	forbidCancel := httptest.NewRequest(http.MethodPost, betoTurn2+"/cancel", nil)
	forbidCancel.AddCookie(anaCookie)
	forbidRec := httptest.NewRecorder()
	router.ServeHTTP(forbidRec, forbidCancel)
	if forbidRec.Code != http.StatusForbidden {
		t.Fatalf("non-owner cancel status = %d, want 403", forbidRec.Code)
	}

	// 9. GET /turns/{id} visibility (X-45a8b9b5f0):
	// Active turn (betoTurn2 = ready) stays public with Name (Room) only.
	pubActiveReq := httptest.NewRequest(http.MethodGet, betoTurn2, nil)
	pubActiveRec := httptest.NewRecorder()
	router.ServeHTTP(pubActiveRec, pubActiveReq)
	if pubActiveRec.Code != http.StatusOK || !strings.Contains(pubActiveRec.Body.String(), "Beto Ruiz (3B)") {
		t.Fatalf("public active GET %s = (%d, %q), want 200 with Beto Ruiz (3B)", betoTurn2, pubActiveRec.Code, pubActiveRec.Body.String())
	}

	// Advance to next day 06:00 and expire betoTurn2 so we cover all 3 terminal states:
	// turnLoc (completed), betoTurnLoc (cancelled), betoTurn2 (expired).
	now = time.Date(2026, 5, 13, 6, 0, 0, 0, loc)
	if _, err := queueSvc.RunDailyReset(ctx); err != nil {
		t.Fatalf("RunDailyReset: %v", err)
	}

	historicalCases := []struct {
		label string
		path  string
	}{
		{"completed", turnLoc},
		{"cancelled", betoTurnLoc},
		{"expired", betoTurn2},
	}
	for _, tc := range historicalCases {
		// Unauthenticated standard GET redirects 303 -> /login without leaking owner label.
		anonReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		anonRec := httptest.NewRecorder()
		router.ServeHTTP(anonRec, anonReq)
		if anonRec.Code != http.StatusSeeOther || anonRec.Header().Get("Location") != "/login" {
			t.Fatalf("unauthenticated %s GET %s = (%d, Location=%q), want (303, /login)", tc.label, tc.path, anonRec.Code, anonRec.Header().Get("Location"))
		}
		if strings.Contains(anonRec.Body.String(), "Ana Perez") || strings.Contains(anonRec.Body.String(), "Beto Ruiz") {
			t.Fatalf("unauthenticated %s GET %s leaked resident name", tc.label, tc.path)
		}

		// Unauthenticated HTMX GET returns 200 with HX-Redirect: /login.
		htmxReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		htmxReq.Header.Set("HX-Request", "true")
		htmxRec := httptest.NewRecorder()
		router.ServeHTTP(htmxRec, htmxReq)
		if htmxRec.Code != http.StatusOK || htmxRec.Header().Get("HX-Redirect") != "/login" {
			t.Fatalf("unauthenticated HTMX %s GET %s = (%d, HX-Redirect=%q), want (200, /login)", tc.label, tc.path, htmxRec.Code, htmxRec.Header().Get("HX-Redirect"))
		}

		// Authenticated resident GET returns 200 with private, no-store.
		authReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		authReq.AddCookie(anaCookie)
		authRec := httptest.NewRecorder()
		router.ServeHTTP(authRec, authReq)
		if authRec.Code != http.StatusOK {
			t.Fatalf("authenticated %s GET %s status = %d, want 200", tc.label, tc.path, authRec.Code)
		}
		if cc := authRec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("authenticated %s GET %s Cache-Control = %q, want private, no-store", tc.label, tc.path, cc)
		}
	}
}

// TestJoinError_RendersHTML_Integration pins S2: POST /modules/{slug}/join
// failures render the HTML feedback view, never plain text.
func TestJoinError_RendersHTML_Integration(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	clk := &handlerClock{now: time.Date(2026, 5, 12, 8, 0, 0, 0, loc)}
	sched := domain.NewSchedule(loc)

	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")
	queueSvc := service.NewQueueService(store, sched, clk.Now)

	if err := authSvc.BootstrapAdmin(ctx, "admin@joinerr.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@joinerr.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	ana, anaPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Join", Email: "ana-join@test.local", ModuleID: mods[0].ID, Room: "1A", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create ana: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		AdminUsers:    adminUserSvc,
		Queue:         queueSvc,
		Schedule:      sched,
		SecureCookies: true,
	})

	form := url.Values{"email": {ana.Email}, "password": {anaPass}}
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther {
		t.Fatalf("login = %d", loginRec.Code)
	}
	var anaCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			anaCookie = c
		}
	}
	if anaCookie == nil {
		t.Fatal("missing session cookie")
	}

	// Ana uses her weekly quota and leaves no active turn: book -> start -> release.
	anaBook, err := queueSvc.BookWasher(ctx, ana, mods[0].Slug)
	if err != nil {
		t.Fatalf("ana book: %v", err)
	}
	if _, err := queueSvc.StartTurn(ctx, ana, anaBook.WasherTurn.ID); err != nil {
		t.Fatalf("ana start: %v", err)
	}
	if _, err := queueSvc.ReleaseTurn(ctx, ana, anaBook.WasherTurn.ID); err != nil {
		t.Fatalf("ana release: %v", err)
	}

	// Full-page join again -> 409 HTML with the quota message.
	joinReq := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
	joinReq.AddCookie(anaCookie)
	joinRec := httptest.NewRecorder()
	router.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusConflict {
		t.Fatalf("join status = %d, want 409", joinRec.Code)
	}
	if ct := joinRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("join content-type = %q, want text/html", ct)
	}
	if !strings.Contains(joinRec.Body.String(), "ya utilizaste tu turno semanal de lavarropas") {
		t.Fatalf("join body missing quota message: %s", joinRec.Body.String())
	}

	// HTMX join again -> 409 HTML fragment with the same message.
	hxReq := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
	hxReq.AddCookie(anaCookie)
	hxReq.Header.Set("HX-Request", "true")
	hxRec := httptest.NewRecorder()
	router.ServeHTTP(hxRec, hxReq)
	if hxRec.Code != http.StatusConflict {
		t.Fatalf("htmx join status = %d, want 409", hxRec.Code)
	}
	if ct := hxRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("htmx join content-type = %q, want text/html", ct)
	}
	if !strings.Contains(hxRec.Body.String(), "ya utilizaste tu turno semanal de lavarropas") {
		t.Fatalf("htmx join body missing quota message: %s", hxRec.Body.String())
	}
}

// TestCancelRelease_HTMX_FreshTurnCard_Integration pins S3: after a successful
// HTMX cancel or release, the response replaces the whole turn card with the
// new state — no stale status line or action buttons.
func TestCancelRelease_HTMX_FreshTurnCard_Integration(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	clk := &handlerClock{now: time.Date(2026, 5, 12, 8, 0, 0, 0, loc)}
	sched := domain.NewSchedule(loc)

	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminUserSvc := service.NewAdminUserService(store, clk.Now, "549")
	queueSvc := service.NewQueueService(store, sched, clk.Now)

	if err := authSvc.BootstrapAdmin(ctx, "admin@card.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@card.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	ana, anaPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Card", Email: "ana-card@test.local", ModuleID: mods[0].ID, Room: "1A", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create ana: %v", err)
	}
	beto, betoPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto Card", Email: "beto-card@test.local", ModuleID: mods[0].ID, Room: "2B", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create beto: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		AdminUsers:    adminUserSvc,
		Queue:         queueSvc,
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

	anaCookie := login(ana.Email, anaPass)
	betoCookie := login(beto.Email, betoPass)

	// Ana books and cancels via HTMX.
	anaBook, err := queueSvc.BookWasher(ctx, ana, mods[0].Slug)
	if err != nil {
		t.Fatalf("ana book: %v", err)
	}
	anaTurnURL := "/turns/" + strconv.FormatInt(anaBook.WasherTurn.ID, 10)

	viewReq := httptest.NewRequest(http.MethodGet, anaTurnURL, nil)
	viewReq.AddCookie(anaCookie)
	viewReq.Header.Set("HX-Request", "true")
	viewRec := httptest.NewRecorder()
	router.ServeHTTP(viewRec, viewReq)
	if viewRec.Code != http.StatusOK || !strings.Contains(viewRec.Body.String(), ">Cancelar<") {
		t.Fatalf("ana turn view missing Cancelar: %s", viewRec.Body.String())
	}

	cancelReq := httptest.NewRequest(http.MethodPost, anaTurnURL+"/cancel", nil)
	cancelReq.AddCookie(anaCookie)
	cancelReq.Header.Set("HX-Request", "true")
	cancelRec := httptest.NewRecorder()
	router.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", cancelRec.Code, cancelRec.Body.String())
	}
	cancelBody := cancelRec.Body.String()
	if !strings.Contains(cancelBody, `data-turn-status="cancelled"`) {
		t.Fatalf("cancel body missing cancelled status: %s", cancelBody)
	}
	if !strings.Contains(cancelBody, "Turno cancelado") {
		t.Fatalf("cancel body missing feedback notice: %s", cancelBody)
	}
	if strings.Contains(cancelBody, `data-turn-status="waiting"`) {
		t.Fatalf("cancel body kept stale waiting status: %s", cancelBody)
	}
	if strings.Contains(cancelBody, ">Cancelar<") {
		t.Fatalf("cancel body kept stale Cancelar button: %s", cancelBody)
	}

	// Beto books, starts, then releases via HTMX.
	betoBook, err := queueSvc.BookWasher(ctx, beto, mods[0].Slug)
	if err != nil {
		t.Fatalf("beto book: %v", err)
	}
	if _, err := queueSvc.StartTurn(ctx, beto, betoBook.WasherTurn.ID); err != nil {
		t.Fatalf("beto start: %v", err)
	}
	betoTurnURL := "/turns/" + strconv.FormatInt(betoBook.WasherTurn.ID, 10)

	relReq := httptest.NewRequest(http.MethodPost, betoTurnURL+"/release", nil)
	relReq.AddCookie(betoCookie)
	relReq.Header.Set("HX-Request", "true")
	relRec := httptest.NewRecorder()
	router.ServeHTTP(relRec, relReq)
	if relRec.Code != http.StatusOK {
		t.Fatalf("release status = %d, body = %s", relRec.Code, relRec.Body.String())
	}
	relBody := relRec.Body.String()
	if !strings.Contains(relBody, `data-turn-status="completed"`) {
		t.Fatalf("release body missing completed status: %s", relBody)
	}
	if !strings.Contains(relBody, "Turno marcado como libre") {
		t.Fatalf("release body missing feedback notice: %s", relBody)
	}
	if strings.Contains(relBody, ">Marcar libre<") {
		t.Fatalf("release body kept stale Marcar libre button: %s", relBody)
	}
	if strings.Contains(relBody, `data-turn-status="running"`) {
		t.Fatalf("release body kept stale running status: %s", relBody)
	}
}
