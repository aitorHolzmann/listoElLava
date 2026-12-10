package handlers_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func setupHandlerTestStore(t *testing.T) *db.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping testcontainers handler integration test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	ctr, err := postgres.Run(
		ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("lavadero_test"),
		postgres.WithUsername("lavadero"),
		postgres.WithPassword("lavadero"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		termCtx, termCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer termCancel()
		if termErr := ctr.Terminate(termCtx); termErr != nil {
			t.Errorf("terminate postgres container: %v", termErr)
		}
	})

	connStr, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	sqlDB, err := sql.Open("pgx", connStr)
	if err != nil {
		t.Fatalf("open sql db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqlDB, "../../migrations"); err != nil {
		t.Fatalf("goose up: %v", err)
	}

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("pgxpool new: %v", err)
	}
	t.Cleanup(pool.Close)

	return db.NewStore(pool)
}

func TestAuthHandlers_GuardsCSRFAndBodyLimit(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        stubPinger{},
		SecureCookies: true,
	})

	t.Run("GET /login renders form", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `action="/login"`) {
			t.Fatalf("login page missing form action: %q", rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `<link rel="icon" href="data:,">`) {
			t.Fatalf("layout missing inline data favicon link: %q", rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc == "private, no-store" {
			t.Fatalf("unauthenticated GET /login should not set authenticated Cache-Control, got %q", cc)
		}
	})

	guardPaths := []string{"/profile", "/admin"}
	for _, p := range guardPaths {
		t.Run("unauthenticated GET "+p+" redirects 303", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "/login" {
				t.Fatalf("Location = %q, want /login", loc)
			}
		})

		t.Run("unauthenticated HTMX GET "+p+" returns HX-Redirect", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			req.Header.Set("HX-Request", "true")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if hx := rec.Header().Get("HX-Redirect"); hx != "/login" {
				t.Fatalf("HX-Redirect = %q, want /login", hx)
			}
		})
	}

	t.Run("POST /login oversized body returns 413", func(t *testing.T) {
		oversized := strings.Repeat("a", 70*1024)
		form := url.Values{"email": {"a@b.com"}, "password": {oversized}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("cross-site POST rejected by CrossOriginProtection", func(t *testing.T) {
		form := url.Values{"email": {"a@b.com"}, "password": {"secret"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})
}

func TestAuthAndAdminHandlers_Integration(t *testing.T) {
	store := setupHandlerTestStore(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	authSvc := service.NewAuthService(store, time.Now, "549")
	adminSvc := service.NewAdminUserService(store, time.Now, "549")
	if err := authSvc.BootstrapAdmin(ctx, "admin@lavadero.local", "AdminSecret123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        store,
		Auth:          authSvc,
		AdminUsers:    adminSvc,
		SecureCookies: true,
	})

	// 1. Failed login returns 401, sets no cookie, leaks no sensitive info.
	badForm := url.Values{"email": {"admin@lavadero.local"}, "password": {"wrong-pass"}}
	badReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(badForm.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)

	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("failed login status = %d, want 401", badRec.Code)
	}
	if len(badRec.Result().Cookies()) != 0 {
		t.Fatalf("failed login should not set cookies")
	}
	if strings.Contains(badRec.Body.String(), "admin@lavadero.local") || strings.Contains(badRec.Body.String(), "argon2id") {
		t.Fatalf("failed login leaked email or hash: %q", badRec.Body.String())
	}

	// 2. Successful admin login sets HttpOnly, SameSite=Lax, Secure cookie.
	loginForm := url.Values{"email": {"admin@lavadero.local"}, "password": {"AdminSecret123"}}
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(loginForm.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)

	if loginRec.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, want 303", loginRec.Code)
	}
	var adminCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			adminCookie = c
			break
		}
	}
	if adminCookie == nil || adminCookie.Value == "" {
		t.Fatalf("missing %s cookie on login", handlers.SessionCookieName)
	}
	if !adminCookie.HttpOnly || adminCookie.SameSite != http.SameSiteLaxMode || !adminCookie.Secure || adminCookie.Path != "/" || adminCookie.MaxAge != 30*24*3600 {
		t.Fatalf("unexpected cookie attributes: %+v", adminCookie)
	}

	// HTMX login returns 200 with HX-Redirect: /.
	htmxLoginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(loginForm.Encode()))
	htmxLoginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	htmxLoginReq.Header.Set("HX-Request", "true")
	htmxLoginRec := httptest.NewRecorder()
	router.ServeHTTP(htmxLoginRec, htmxLoginReq)
	if htmxLoginRec.Code != http.StatusOK || htmxLoginRec.Header().Get("HX-Redirect") != "/" {
		t.Fatalf("HTMX login = (%d, %q), want (200, /)", htmxLoginRec.Code, htmxLoginRec.Header().Get("HX-Redirect"))
	}

	// 3. Admin creates resident via POST /admin/users and sees one-time 6-char password.
	mods, err := adminSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}
	createForm := url.Values{
		"name":      {"Maria Gomez"},
		"email":     {"maria@example.com"},
		"module_id": {strconv.FormatInt(mods[0].ID, 10)},
		"room":      {"3B"},
		"phone":     {"011 5555-1234"},
		"role":      {"resident"},
	}
	createReq := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(createForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createReq.AddCookie(adminCookie)
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)

	if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
		t.Fatalf("create user status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	createBody := createRec.Body.String()
	if strings.Contains(createBody, "$argon2id$") {
		t.Fatalf("create user leaked password hash")
	}
	passRe := regexp.MustCompile(`data-initial-password="([23456789ABCDEFGHJKLMNPQRSTUVWXYZ]{6})"`)
	m := passRe.FindStringSubmatch(createBody)
	if len(m) != 2 {
		t.Fatalf("expected one-time 6-char password marker in response, got: %s", createBody)
	}
	mariaInitialPass := m[1]

	// Duplicate email returns 409 Conflict.
	dupReq := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(createForm.Encode()))
	dupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dupReq.AddCookie(adminCookie)
	dupRec := httptest.NewRecorder()
	router.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate create user status = %d, want 409", dupRec.Code)
	}

	// Lookup Maria's ID via DB.
	mariaDB, err := store.Queries().GetUserByEmailLower(ctx, "maria@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmailLower: %v", err)
	}
	mariaIDStr := strconv.FormatInt(mariaDB.ID, 10)

	// 4. Maria logs in and updates profile & password, and is blocked (403) from /admin*.
	mariaLoginForm := url.Values{"email": {"maria@example.com"}, "password": {mariaInitialPass}}
	mariaLoginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(mariaLoginForm.Encode()))
	mariaLoginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mariaLoginRec := httptest.NewRecorder()
	router.ServeHTTP(mariaLoginRec, mariaLoginReq)
	if mariaLoginRec.Code != http.StatusSeeOther {
		t.Fatalf("maria login status = %d, want 303", mariaLoginRec.Code)
	}
	var mariaCookie *http.Cookie
	for _, c := range mariaLoginRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			mariaCookie = c
			break
		}
	}
	if mariaCookie == nil {
		t.Fatalf("missing maria session cookie")
	}

	// Maria GET /profile sets private, no-store + Vary: Cookie.
	profReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
	profReq.AddCookie(mariaCookie)
	profRec := httptest.NewRecorder()
	router.ServeHTTP(profRec, profReq)
	if profRec.Code != http.StatusOK || !strings.Contains(profRec.Body.String(), "Maria Gomez") {
		t.Fatalf("GET /profile = (%d, %q)", profRec.Code, profRec.Body.String())
	}
	if cc := profRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("authenticated GET /profile Cache-Control = %q, want %q", cc, "private, no-store")
	}
	if vary := profRec.Header().Get("Vary"); vary != "Cookie" {
		t.Fatalf("authenticated GET /profile Vary = %q, want %q", vary, "Cookie")
	}

	// Open a second session for Maria to verify ChangePassword revokes ALL sessions.
	mariaSecondLoginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(mariaLoginForm.Encode()))
	mariaSecondLoginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mariaSecondLoginRec := httptest.NewRecorder()
	router.ServeHTTP(mariaSecondLoginRec, mariaSecondLoginReq)
	if mariaSecondLoginRec.Code != http.StatusSeeOther {
		t.Fatalf("maria second login status = %d, want 303", mariaSecondLoginRec.Code)
	}
	var mariaSecondCookie *http.Cookie
	for _, c := range mariaSecondLoginRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			mariaSecondCookie = c
			break
		}
	}
	if mariaSecondCookie == nil {
		t.Fatalf("missing maria second session cookie")
	}

	// Maria POST /profile.
	updProfForm := url.Values{"name": {"Maria G."}, "phone": {"11 9876-5432"}}
	updProfReq := httptest.NewRequest(http.MethodPost, "/profile", strings.NewReader(updProfForm.Encode()))
	updProfReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updProfReq.AddCookie(mariaCookie)
	updProfRec := httptest.NewRecorder()
	router.ServeHTTP(updProfRec, updProfReq)
	if updProfRec.Code != http.StatusOK || !strings.Contains(updProfRec.Body.String(), "5491198765432") {
		t.Fatalf("POST /profile = (%d, %q)", updProfRec.Code, updProfRec.Body.String())
	}

	// Maria POST /profile/password rejects wrong current password with 401.
	badPwForm := url.Values{"current_password": {"WRONG1"}, "new_password": {"MariaNewPass1"}}
	badPwReq := httptest.NewRequest(http.MethodPost, "/profile/password", strings.NewReader(badPwForm.Encode()))
	badPwReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badPwReq.AddCookie(mariaCookie)
	badPwRec := httptest.NewRecorder()
	router.ServeHTTP(badPwRec, badPwReq)
	if badPwRec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /profile/password wrong current status = %d, want 401", badPwRec.Code)
	}

	// Maria POST /profile/password succeeds, clears cookie, revokes all sessions, and redirects to /login.
	pwForm := url.Values{"current_password": {mariaInitialPass}, "new_password": {"MariaNewPass1"}}
	pwReq := httptest.NewRequest(http.MethodPost, "/profile/password", strings.NewReader(pwForm.Encode()))
	pwReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	pwReq.AddCookie(mariaCookie)
	pwRec := httptest.NewRecorder()
	router.ServeHTTP(pwRec, pwReq)
	if pwRec.Code != http.StatusSeeOther || pwRec.Header().Get("Location") != "/login" {
		t.Fatalf("POST /profile/password = (%d, Location=%q), want (303, /login)", pwRec.Code, pwRec.Header().Get("Location"))
	}
	var pwClearedCookie bool
	for _, c := range pwRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName && c.MaxAge < 0 {
			pwClearedCookie = true
		}
	}
	if !pwClearedCookie {
		t.Fatalf("POST /profile/password did not clear session cookie")
	}

	// Both old sessions for Maria must now be rejected.
	for i, oldCookie := range []*http.Cookie{mariaCookie, mariaSecondCookie} {
		chkReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
		chkReq.AddCookie(oldCookie)
		chkRec := httptest.NewRecorder()
		router.ServeHTTP(chkRec, chkReq)
		if chkRec.Code != http.StatusSeeOther || chkRec.Header().Get("Location") != "/login" {
			t.Fatalf("old maria session #%d still accepted after password change: status=%d", i+1, chkRec.Code)
		}
	}

	// Maria logs in with new password, then tests HTMX password change redirect too.
	mariaReloginForm := url.Values{"email": {"maria@example.com"}, "password": {"MariaNewPass1"}}
	mariaReloginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(mariaReloginForm.Encode()))
	mariaReloginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mariaReloginRec := httptest.NewRecorder()
	router.ServeHTTP(mariaReloginRec, mariaReloginReq)
	if mariaReloginRec.Code != http.StatusSeeOther {
		t.Fatalf("maria relogin status = %d, want 303", mariaReloginRec.Code)
	}
	mariaCookie = nil
	for _, c := range mariaReloginRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			mariaCookie = c
			break
		}
	}
	if mariaCookie == nil {
		t.Fatalf("missing maria fresh session cookie after relogin")
	}

	// HTMX POST /profile/password returns 200 with HX-Redirect: /login and clears cookie.
	htmxPwForm := url.Values{"current_password": {"MariaNewPass1"}, "new_password": {"MariaNewPass2"}}
	htmxPwReq := httptest.NewRequest(http.MethodPost, "/profile/password", strings.NewReader(htmxPwForm.Encode()))
	htmxPwReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	htmxPwReq.Header.Set("HX-Request", "true")
	htmxPwReq.AddCookie(mariaCookie)
	htmxPwRec := httptest.NewRecorder()
	router.ServeHTTP(htmxPwRec, htmxPwReq)
	if htmxPwRec.Code != http.StatusOK || htmxPwRec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("HTMX POST /profile/password = (%d, HX-Redirect=%q), want (200, /login)", htmxPwRec.Code, htmxPwRec.Header().Get("HX-Redirect"))
	}

	// Re-login with MariaNewPass2 for subsequent admin-block & reset-password checks.
	mariaRelogin2Form := url.Values{"email": {"maria@example.com"}, "password": {"MariaNewPass2"}}
	mariaRelogin2Req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(mariaRelogin2Form.Encode()))
	mariaRelogin2Req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mariaRelogin2Rec := httptest.NewRecorder()
	router.ServeHTTP(mariaRelogin2Rec, mariaRelogin2Req)
	if mariaRelogin2Rec.Code != http.StatusSeeOther {
		t.Fatalf("maria relogin 2 status = %d, want 303", mariaRelogin2Rec.Code)
	}
	mariaCookie = nil
	for _, c := range mariaRelogin2Rec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName {
			mariaCookie = c
			break
		}
	}
	if mariaCookie == nil {
		t.Fatalf("missing maria fresh session cookie after relogin 2")
	}

	// Maria blocked from /admin routes with 403.
	adminRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/admin"},
		{http.MethodPost, "/admin/users"},
		{http.MethodPost, "/admin/users/" + mariaIDStr},
		{http.MethodPost, "/admin/users/" + mariaIDStr + "/reset-password"},
		{http.MethodPost, "/admin/users/" + mariaIDStr + "/toggle-active"},
	}
	for _, rt := range adminRoutes {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		req.AddCookie(mariaCookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("resident %s %s status = %d, want 403", rt.method, rt.path, rec.Code)
		}
	}

	// 5. Admin resets Maria's password -> revokes Maria's session.
	resetReq := httptest.NewRequest(http.MethodPost, "/admin/users/"+mariaIDStr+"/reset-password", nil)
	resetReq.AddCookie(adminCookie)
	resetRec := httptest.NewRecorder()
	router.ServeHTTP(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("reset password status = %d, body = %s", resetRec.Code, resetRec.Body.String())
	}
	if !strings.HasPrefix(resetRec.Body.String(), "<!doctype html>") {
		t.Fatalf("expected HTML response")
	}
	resetMatch := passRe.FindStringSubmatch(resetRec.Body.String())
	if len(resetMatch) != 2 {
		t.Fatalf("reset password response missing 6-char code: %s", resetRec.Body.String())
	}
	mariaResetPass := resetMatch[1]

	// Maria's old cookie is now rejected -> redirects to /login.
	staleReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
	staleReq.AddCookie(mariaCookie)
	staleRec := httptest.NewRecorder()
	router.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusSeeOther {
		t.Fatalf("revoked session GET /profile status = %d, want 303", staleRec.Code)
	}

	// 6. Admin edits Maria and toggles active off/on.
	editForm := url.Values{
		"name":      {"Maria Updated"},
		"email":     {"maria@example.com"},
		"module_id": {strconv.FormatInt(mods[1].ID, 10)},
		"room":      {"4C"},
		"phone":     {"11 2222-3333"},
		"role":      {"resident"},
	}
	editReq := httptest.NewRequest(http.MethodPost, "/admin/users/"+mariaIDStr, strings.NewReader(editForm.Encode()))
	editReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	editReq.AddCookie(adminCookie)
	editRec := httptest.NewRecorder()
	router.ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK || !strings.Contains(editRec.Body.String(), "Maria Updated") {
		t.Fatalf("edit user = (%d, %q)", editRec.Code, editRec.Body.String())
	}

	toggleForm := url.Values{"active": {"false"}}
	toggleReq := httptest.NewRequest(http.MethodPost, "/admin/users/"+mariaIDStr+"/toggle-active", strings.NewReader(toggleForm.Encode()))
	toggleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	toggleReq.AddCookie(adminCookie)
	toggleRec := httptest.NewRecorder()
	router.ServeHTTP(toggleRec, toggleReq)
	if toggleRec.Code != http.StatusOK || !strings.Contains(toggleRec.Body.String(), "Inactivo") {
		t.Fatalf("toggle-active = (%d, %q)", toggleRec.Code, toggleRec.Body.String())
	}

	// Deactivated Maria cannot log in (403, no email/hash leak).
	inactiveLoginForm := url.Values{"email": {"maria@example.com"}, "password": {mariaResetPass}}
	inactiveLoginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(inactiveLoginForm.Encode()))
	inactiveLoginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	inactiveLoginRec := httptest.NewRecorder()
	router.ServeHTTP(inactiveLoginRec, inactiveLoginReq)
	if inactiveLoginRec.Code != http.StatusForbidden {
		t.Fatalf("inactive login status = %d, want 403", inactiveLoginRec.Code)
	}
	if strings.Contains(inactiveLoginRec.Body.String(), "maria@example.com") || strings.Contains(inactiveLoginRec.Body.String(), "$argon2id$") {
		t.Fatalf("inactive login leaked sensitive data")
	}

	// 7. Admin GET /admin renders user list.
	adminPageReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	adminPageReq.AddCookie(adminCookie)
	adminPageRec := httptest.NewRecorder()
	router.ServeHTTP(adminPageRec, adminPageReq)
	if adminPageRec.Code != http.StatusOK || !strings.Contains(adminPageRec.Body.String(), "Maria Updated") {
		t.Fatalf("GET /admin = (%d, %q)", adminPageRec.Code, adminPageRec.Body.String())
	}

	// 8. Logout clears cookie and revokes session.
	logoutReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	logoutReq.AddCookie(adminCookie)
	logoutRec := httptest.NewRecorder()
	router.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusSeeOther {
		t.Fatalf("logout status = %d, want 303", logoutRec.Code)
	}
	var cleared bool
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == handlers.SessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expected cleared session cookie on logout")
	}

	afterLogoutReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	afterLogoutReq.AddCookie(adminCookie)
	afterLogoutRec := httptest.NewRecorder()
	router.ServeHTTP(afterLogoutRec, afterLogoutReq)
	if afterLogoutRec.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin after logout status = %d, want 303", afterLogoutRec.Code)
	}
}
