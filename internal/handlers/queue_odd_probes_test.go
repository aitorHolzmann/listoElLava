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
	"sync"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

type handlerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *handlerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *handlerClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func TestQueueHandlers_ODDProbes_PrivacyTimersCSRFAndValidation(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	// Start at 07:45 (before 08:00) so booked turn is initially waiting.
	clk := &handlerClock{now: time.Date(2026, 5, 12, 7, 45, 0, 0, loc)}
	sched := domain.NewSchedule(loc)

	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminSvc := service.NewAdminUserService(store, clk.Now, "549")
	queueSvc := service.NewQueueService(store, sched, clk.Now)

	if err := authSvc.BootstrapAdmin(ctx, "admin@oddprobe.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@oddprobe.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	u1, u1Pass, err := adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Lucia Gomez", Email: "lucia-private@example.com", ModuleID: mods[0].ID, Room: "4C", Phone: "11 5555 1234", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	u2, u2Pass, err := adminSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Mateo Silva", Email: "mateo-private@example.com", ModuleID: mods[0].ID, Room: "5D", Phone: "11 6666 7890", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u2: %v", err)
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

	login := func(email, pass string) *http.Cookie {
		form := url.Values{"email": {email}, "password": {pass}}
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
		t.Fatalf("missing session cookie for %s", email)
		return nil
	}

	u1Cookie := login(u1.Email, u1Pass)
	u2Cookie := login(u2.Email, u2Pass)

	// 1. CSRF cross-origin protection rejects cross-site POSTs and preserves state.
	for _, path := range []string{"/modules/modulo-1/join", "/turns/1/start", "/turns/1/release", "/turns/1/cancel"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Host = "lavadero.local"
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.AddCookie(u1Cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("CSRF cross-site POST %s status = %d, want 403", path, rec.Code)
		}
	}

	// Verify no turns were created by blocked CSRF POST.
	activeBefore, err := store.Queries().ListActiveTurnsByModule(ctx, mods[0].ID)
	if err != nil {
		t.Fatalf("ListActiveTurnsByModule: %v", err)
	}
	if len(activeBefore) != 0 {
		t.Fatalf("expected 0 turns after blocked CSRF POST, got %d", len(activeBefore))
	}

	// 2. Book u1 and u2 via handler.
	bookViaHTTP := func(c *http.Cookie) int64 {
		req := httptest.NewRequest(http.MethodPost, "/modules/modulo-1/join", nil)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("join status = %d, body=%s", rec.Code, rec.Body.String())
		}
		locHdr := rec.Header().Get("Location")
		id, err := strconv.ParseInt(strings.TrimPrefix(locHdr, "/turns/"), 10, 64)
		if err != nil {
			t.Fatalf("parse turn id from %q: %v", locHdr, err)
		}
		return id
	}

	w1ID := bookViaHTTP(u1Cookie)
	w2ID := bookViaHTTP(u2Cookie)

	// 3. Invalid and non-existent turn IDs across GET and POST routes.
	for _, bad := range []string{"0", "-5", "abc"} {
		getReq := httptest.NewRequest(http.MethodGet, "/turns/"+bad, nil)
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, getReq)
		if getRec.Code != http.StatusBadRequest {
			t.Fatalf("GET /turns/%s status = %d, want 400", bad, getRec.Code)
		}
		for _, act := range []string{"/start", "/release", "/cancel"} {
			pReq := httptest.NewRequest(http.MethodPost, "/turns/"+bad+act, nil)
			pReq.AddCookie(u1Cookie)
			pRec := httptest.NewRecorder()
			router.ServeHTTP(pRec, pReq)
			if pRec.Code != http.StatusBadRequest {
				t.Fatalf("POST /turns/%s%s status = %d, want 400", bad, act, pRec.Code)
			}
		}
	}

	for _, act := range []string{"", "/start", "/release", "/cancel"} {
		method := http.MethodPost
		if act == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "/turns/999999"+act, nil)
		if method == http.MethodPost {
			req.AddCookie(u1Cookie)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s /turns/999999%s status = %d, want 404", method, act, rec.Code)
		}
	}

	// 4. Privacy & Timers progression:
	assertPrivacy := func(body string) {
		t.Helper()
		if !strings.Contains(body, "Lucia Gomez (4C)") {
			t.Fatalf("body missing public label Lucia Gomez (4C): %s", body)
		}
		for _, secret := range []string{"lucia-private@example.com", "mateo-private@example.com", "5555", "1234", "54911"} {
			if strings.Contains(body, secret) {
				t.Fatalf("privacy leak: body contains %q: %s", secret, body)
			}
		}
	}

	getTurnHTML := func(id int64, cookie *http.Cookie, htmx bool) string {
		req := httptest.NewRequest(http.MethodGet, "/turns/"+strconv.FormatInt(id, 10), nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /turns/%d status = %d, body=%s", id, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 07:45 waiting -> no active timer label.
	waitHTML := getTurnHTML(w1ID, nil, false)
	assertPrivacy(waitHTML)
	if strings.Contains(waitHTML, "Esperando Start") || strings.Contains(waitHTML, "Tiempo transcurrido") || strings.Contains(waitHTML, "Tiempo desde que terminó") {
		t.Fatalf("waiting turn at 07:45 should not render active timer: %s", waitHTML)
	}

	// 08:07 ready -> "Esperando Start" (07:00), HTMX returns fragment without <!DOCTYPE html>.
	clk.Set(time.Date(2026, 5, 12, 8, 7, 0, 0, loc))
	readyFrag := getTurnHTML(w1ID, u2Cookie, true)
	assertPrivacy(readyFrag)
	if strings.Contains(readyFrag, "<!DOCTYPE html>") {
		t.Fatalf("HTMX GET /turns/%d should return fragment, not full page", w1ID)
	}
	if !strings.Contains(readyFrag, "Esperando Start") || !strings.Contains(readyFrag, "07:00") || !strings.Contains(readyFrag, "data-timer-since=") {
		t.Fatalf("ready turn missing Esperando Start / 07:00 timer: %s", readyFrag)
	}

	// u1 starts w1 at 08:07 -> at 08:22 shows "Tiempo transcurrido" (15:00).
	startReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(w1ID, 10)+"/start", nil)
	startReq.AddCookie(u1Cookie)
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusSeeOther {
		t.Fatalf("start w1 status = %d", startRec.Code)
	}

	clk.Set(time.Date(2026, 5, 12, 8, 22, 0, 0, loc))
	elapsedHTML := getTurnHTML(w1ID, nil, false)
	assertPrivacy(elapsedHTML)
	if !strings.Contains(elapsedHTML, "Tiempo transcurrido") || !strings.Contains(elapsedHTML, "15:00") {
		t.Fatalf("running turn missing Tiempo transcurrido / 15:00: %s", elapsedHTML)
	}

	// At 09:02 (08:07 + 45m = 08:52 -> 10m overtime) -> shows "Tiempo desde que terminó" (10:00).
	clk.Set(time.Date(2026, 5, 12, 9, 2, 0, 0, loc))
	overtimeHTML := getTurnHTML(w1ID, u2Cookie, false)
	assertPrivacy(overtimeHTML)
	if !strings.Contains(overtimeHTML, "Tiempo desde que terminó") || !strings.Contains(overtimeHTML, "10:00") {
		t.Fatalf("overtime turn missing Tiempo desde que terminó / 10:00: %s", overtimeHTML)
	}
	if !strings.Contains(overtimeHTML, "Tomar turno (Start)") {
		t.Fatalf("overtime washer turn viewed by next user u2 missing Tomar turno (Start): %s", overtimeHTML)
	}

	// 5. Linked dryer takeover button must NOT appear while u2's washer is not completed/overtime.
	d1, err := store.Queries().GetTurnByLinkedTurnID(ctx, &w1ID)
	if err != nil {
		t.Fatalf("get d1: %v", err)
	}
	d2, err := store.Queries().GetTurnByLinkedTurnID(ctx, &w2ID)
	if err != nil {
		t.Fatalf("get d2: %v", err)
	}

	// u1 releases w1 -> d1 ready, w2 ready. u1 starts d1 at 09:02.
	relReq := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(w1ID, 10)+"/release", nil)
	relReq.AddCookie(u1Cookie)
	relRec := httptest.NewRecorder()
	router.ServeHTTP(relRec, relReq)
	if relRec.Code != http.StatusSeeOther {
		t.Fatalf("release w1 status = %d", relRec.Code)
	}
	startD1 := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(d1.ID, 10)+"/start", nil)
	startD1.AddCookie(u1Cookie)
	startD1Rec := httptest.NewRecorder()
	router.ServeHTTP(startD1Rec, startD1)
	if startD1Rec.Code != http.StatusSeeOther {
		t.Fatalf("start d1 status = %d", startD1Rec.Code)
	}

	// Advance to 09:47 -> d1 is in overtime, w2 is still ready (not started).
	clk.Set(time.Date(2026, 5, 12, 9, 47, 0, 0, loc))
	d1ForU2 := getTurnHTML(d1.ID, u2Cookie, false)
	if strings.Contains(d1ForU2, "Tomar turno (Start)") {
		t.Fatalf("overtime dryer page advertised Tomar turno (Start) to u2 while u2 washer is ready: %s", d1ForU2)
	}
	d2ForU2 := getTurnHTML(d2.ID, u2Cookie, false)
	if strings.Contains(d2ForU2, "Tomar turno (Start)") {
		t.Fatalf("waiting dryer page advertised Tomar turno (Start) to u2 while u2 washer is ready: %s", d2ForU2)
	}

	// Once u2 starts and releases w2 (completed), overtime dryer page DOES advertise Tomar turno (Start).
	startW2 := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(w2ID, 10)+"/start", nil)
	startW2.AddCookie(u2Cookie)
	startW2Rec := httptest.NewRecorder()
	router.ServeHTTP(startW2Rec, startW2)
	if startW2Rec.Code != http.StatusSeeOther {
		t.Fatalf("start w2 status = %d", startW2Rec.Code)
	}
	relW2 := httptest.NewRequest(http.MethodPost, "/turns/"+strconv.FormatInt(w2ID, 10)+"/release", nil)
	relW2.AddCookie(u2Cookie)
	relW2Rec := httptest.NewRecorder()
	router.ServeHTTP(relW2Rec, relW2)
	if relW2Rec.Code != http.StatusSeeOther {
		t.Fatalf("release w2 status = %d", relW2Rec.Code)
	}

	d1ForU2After := getTurnHTML(d1.ID, u2Cookie, false)
	if !strings.Contains(d1ForU2After, "Tomar turno (Start)") {
		t.Fatalf("overtime dryer page missing Tomar turno (Start) after u2 washer completed: %s", d1ForU2After)
	}
}
