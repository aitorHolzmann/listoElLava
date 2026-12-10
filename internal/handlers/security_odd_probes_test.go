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

func TestSecurityHardening_ODDProbes_TimerJS429AndXFFSpoofing(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	clk := &handlerTestClock{now: time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        stubPinger{},
		Clock:         clk.Now,
		SecureCookies: true,
	})

	// S7 & S8: timer.js must configure htmx:beforeSwap to swap 429 error responses.
	jsReq := httptest.NewRequest(http.MethodGet, "/static/timer.js", nil)
	jsRec := httptest.NewRecorder()
	router.ServeHTTP(jsRec, jsReq)
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /static/timer.js status = %d, want 200", jsRec.Code)
	}
	if !strings.Contains(jsRec.Body.String(), "429") {
		t.Fatalf("timer.js htmx:beforeSwap must allow swapping 429 responses; got:\n%s", jsRec.Body.String())
	}

	// S7: Rotating spoofed X-Forwarded-For / X-Real-IP headers must NOT bypass per-IP limit.
	for i := 1; i <= 20; i++ {
		form := url.Values{"email": {"probe" + strconv.Itoa(i) + "@example.com"}, "password": {"bad"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", "203.0.113."+strconv.Itoa(i))
		req.Header.Set("X-Real-IP", "198.51.100."+strconv.Itoa(i))
		req.RemoteAddr = "192.0.2.77:54321"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d unexpectedly hit 429", i)
		}
	}

	spoofForm := url.Values{"email": {"probe21@example.com"}, "password": {"bad"}}
	spoofReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(spoofForm.Encode()))
	spoofReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	spoofReq.Header.Set("X-Forwarded-For", "203.0.113.250")
	spoofReq.Header.Set("X-Real-IP", "198.51.100.250")
	spoofReq.RemoteAddr = "192.0.2.77:60000" // new ephemeral port, same client IP
	spoofRec := httptest.NewRecorder()
	router.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusTooManyRequests {
		t.Fatalf("21st attempt with spoofed XFF/X-Real-IP and new source port status = %d, want 429", spoofRec.Code)
	}
}

func TestSecurityHardening_ODDProbes_LazyExpiredTurnRedirectsAnonymous(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	clk := &handlerClock{now: time.Date(2026, 5, 12, 9, 0, 0, 0, loc)}
	sched := domain.NewSchedule(loc)

	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminSvc := service.NewAdminUserService(store, clk.Now, "549")
	queueSvc := service.NewQueueService(store, sched, clk.Now)

	if err := authSvc.BootstrapAdmin(ctx, "admin@secprobe.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminUser, _, err := authSvc.Login(ctx, "admin@secprobe.test", "AdminPass123")
	if err != nil {
		t.Fatalf("admin Login: %v", err)
	}
	mods, err := adminSvc.ListModules(ctx)
	if err != nil || len(mods) == 0 {
		t.Fatalf("ListModules: %v", err)
	}
	res, _, err := adminSvc.CreateUser(ctx, adminUser, service.CreateUserInput{
		Name: "Sofia Rios", Email: "sofia@secprobe.test", ModuleID: mods[0].ID, Room: "7A", Phone: "11 4444 3333", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	booked, err := queueSvc.BookWasher(ctx, res, mods[0].Slug)
	if err != nil {
		t.Fatalf("BookWasher: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		Queue:         queueSvc,
		Schedule:      sched,
		SecureCookies: true,
	})

	turnPath := "/turns/" + strconv.FormatInt(booked.WasherTurn.ID, 10)

	// S3 & S10: While active, anonymous GET succeeds with Name (Room) only and no private Cache-Control.
	activeReq := httptest.NewRequest(http.MethodGet, turnPath, nil)
	activeRec := httptest.NewRecorder()
	router.ServeHTTP(activeRec, activeReq)
	if activeRec.Code != http.StatusOK || !strings.Contains(activeRec.Body.String(), "Sofia Rios (7A)") {
		t.Fatalf("active anonymous GET %s = (%d, %q)", turnPath, activeRec.Code, activeRec.Body.String())
	}
	if strings.Contains(activeRec.Body.String(), "4444") || strings.Contains(activeRec.Body.String(), "sofia@secprobe.test") {
		t.Fatalf("active anonymous GET leaked private contact data")
	}
	if activeRec.Header().Get("Cache-Control") != "" {
		t.Fatalf("unauthenticated GET set Cache-Control = %q, want empty", activeRec.Header().Get("Cache-Control"))
	}

	// S10: Advance past next-day 06:00 WITHOUT calling RunDailyReset explicitly.
	// Lazy reset inside GetTurnDetail must expire the turn and immediately redirect anonymous HTMX/HTTP callers.
	clk.Set(time.Date(2026, 5, 13, 6, 1, 0, 0, loc))

	hxExpiredReq := httptest.NewRequest(http.MethodGet, turnPath, nil)
	hxExpiredReq.Header.Set("HX-Request", "true")
	hxExpiredRec := httptest.NewRecorder()
	router.ServeHTTP(hxExpiredRec, hxExpiredReq)
	if hxExpiredRec.Code != http.StatusOK || hxExpiredRec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("lazy-expired HTMX GET %s = (%d, HX-Redirect=%q), want (200, /login)", turnPath, hxExpiredRec.Code, hxExpiredRec.Header().Get("HX-Redirect"))
	}
	if strings.Contains(hxExpiredRec.Body.String(), "Sofia Rios") {
		t.Fatalf("lazy-expired HTMX GET leaked resident name: %q", hxExpiredRec.Body.String())
	}
}
