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
	"sync/atomic"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

type handlerTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *handlerTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *handlerTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestRateLimit_PostLogin_IPAndEmail(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	clk := &handlerTestClock{now: time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        stubPinger{},
		Clock:         clk.Now,
		SecureCookies: true,
	})

	postLogin := func(remoteAddr, email string, htmx bool) *httptest.ResponseRecorder {
		form := url.Values{"email": {email}, "password": {"wrong-pass"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Per-email limit (10 attempts across distinct IPs -> 11th returns 429).
	for i := 1; i <= 10; i++ {
		rec := postLogin("10.0.0."+strconv.Itoa(i)+":12345", "victim@example.com", false)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d unexpectedly rate limited (429)", i)
		}
	}
	rec11 := postLogin("10.0.0.99:12345", "VICTIM@example.com", false)
	if rec11.Code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt same email status = %d, want 429", rec11.Code)
	}
	if ra := rec11.Header().Get("Retry-After"); ra == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	// HTMX rate-limited POST /login returns 429 cleanly with alert fragment and Retry-After.
	recHTMX := postLogin("10.0.0.100:12345", "victim@example.com", true)
	if recHTMX.Code != http.StatusTooManyRequests {
		t.Fatalf("HTMX rate-limited POST /login status = %d, want 429", recHTMX.Code)
	}
	if ra := recHTMX.Header().Get("Retry-After"); ra == "" {
		t.Fatalf("expected Retry-After header on HTMX 429")
	}
	if strings.Contains(strings.ToLower(recHTMX.Body.String()), "<!doctype html>") {
		t.Fatalf("HTMX 429 should return fragment, not full page: %q", recHTMX.Body.String())
	}

	// 2. Per-IP limit (20 attempts from one IP across distinct emails -> 21st returns 429), tested concurrently under -race.
	var allowedCount atomic.Int32
	var limitedCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := postLogin("10.1.2.3:50000", "user"+strconv.Itoa(idx)+"@example.com", false)
			if r.Code == http.StatusTooManyRequests {
				limitedCount.Add(1)
			} else {
				allowedCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if allowedCount.Load() != 20 || limitedCount.Load() != 10 {
		t.Fatalf("concurrent per-IP login results: allowed=%d limited=%d, want allowed=20 limited=10", allowedCount.Load(), limitedCount.Load())
	}

	// 3. Advancing clock past the 5-minute window resets both IP and email limits.
	clk.Advance(5*time.Minute + time.Second)
	recAfterWindow := postLogin("10.1.2.3:50000", "victim@example.com", false)
	if recAfterWindow.Code == http.StatusTooManyRequests {
		t.Fatalf("POST /login after window expired still rate limited (429)")
	}
}

func TestRateLimit_PostProfilePassword_UserAndIP(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	clk := &handlerTestClock{now: time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)}

	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminSvc := service.NewAdminUserService(store, clk.Now, "549")
	if err := authSvc.BootstrapAdmin(ctx, "admin@lavadero.local", "AdminSecret123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminUser, _, err := authSvc.Login(ctx, "admin@lavadero.local", "AdminSecret123")
	if err != nil {
		t.Fatalf("admin Login: %v", err)
	}
	mods, err := adminSvc.ListModules(ctx)
	if err != nil || len(mods) == 0 {
		t.Fatalf("ListModules: %v", err)
	}

	// Create 4 residents so we can test both per-user (5) and per-IP (15) limits.
	var cookies []*http.Cookie
	for i := 1; i <= 4; i++ {
		email := "rl" + strconv.Itoa(i) + "@example.com"
		_, initPass, err := adminSvc.CreateUser(ctx, adminUser, service.CreateUserInput{
			Name:     "User " + strconv.Itoa(i),
			Email:    email,
			ModuleID: mods[0].ID,
			Room:     "1" + strconv.Itoa(i),
			Role:     domain.RoleResident,
		})
		if err != nil {
			t.Fatalf("CreateUser %d: %v", i, err)
		}
		_, tok, err := authSvc.Login(ctx, email, initPass)
		if err != nil {
			t.Fatalf("Login %d: %v", i, err)
		}
		cookies = append(cookies, &http.Cookie{Name: handlers.SessionCookieName, Value: tok})
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		Clock:         clk.Now,
		SecureCookies: true,
	})

	postPw := func(remoteAddr string, cookie *http.Cookie, htmx bool) *httptest.ResponseRecorder {
		form := url.Values{"current_password": {"WRONG1"}, "new_password": {"NewPass123"}}
		req := httptest.NewRequest(http.MethodPost, "/profile/password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		req.RemoteAddr = remoteAddr
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Per-user limit (5 attempts across distinct IPs -> 6th returns 429).
	for i := 1; i <= 5; i++ {
		rec := postPw("10.2.0."+strconv.Itoa(i)+":1111", cookies[0], false)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("user 0 attempt %d status = %d, want 401", i, rec.Code)
		}
	}
	rec6 := postPw("10.2.0.99:1111", cookies[0], false)
	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("user 0 6th attempt status = %d, want 429", rec6.Code)
	}
	if rec6.Header().Get("Retry-After") == "" {
		t.Fatalf("missing Retry-After on password 429")
	}
	if rec6.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("authenticated 429 Cache-Control = %q, want private, no-store", rec6.Header().Get("Cache-Control"))
	}

	// HTMX 429 on /profile/password returns fragment + Retry-After + private, no-store.
	rec6HTMX := postPw("10.2.0.100:1111", cookies[0], true)
	if rec6HTMX.Code != http.StatusTooManyRequests {
		t.Fatalf("HTMX password 429 status = %d, want 429", rec6HTMX.Code)
	}
	if rec6HTMX.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("HTMX authenticated 429 Cache-Control = %q, want private, no-store", rec6HTMX.Header().Get("Cache-Control"))
	}
	if strings.Contains(strings.ToLower(rec6HTMX.Body.String()), "<!doctype html>") {
		t.Fatalf("HTMX password 429 should return fragment, not full page")
	}

	// 2. Per-IP limit (15 attempts across users 1, 2, 3 from one IP -> 16th returns 429).
	sharedIP := "10.9.9.9:2222"
	for uIdx := 1; uIdx <= 3; uIdx++ {
		for attempt := 1; attempt <= 5; attempt++ {
			rec := postPw(sharedIP, cookies[uIdx], false)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("sharedIP user %d attempt %d status = %d, want 401", uIdx, attempt, rec.Code)
			}
		}
	}
	// Advance clock by 0; user 0 is already limited, wait: test IP limit with admin cookie on same sharedIP!
	_, adminTok, err := authSvc.Login(ctx, "admin@lavadero.local", "AdminSecret123")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	adminCookie := &http.Cookie{Name: handlers.SessionCookieName, Value: adminTok}
	recIP16 := postPw(sharedIP, adminCookie, false)
	if recIP16.Code != http.StatusTooManyRequests {
		t.Fatalf("16th password attempt from sharedIP status = %d, want 429", recIP16.Code)
	}

	// 3. Advancing clock past 5 minutes restores both user and IP buckets.
	clk.Advance(5*time.Minute + time.Second)
	recRecovered := postPw(sharedIP, cookies[0], false)
	if recRecovered.Code != http.StatusUnauthorized {
		t.Fatalf("password attempt after window expired status = %d, want 401", recRecovered.Code)
	}
}
