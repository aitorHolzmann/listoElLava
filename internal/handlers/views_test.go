package handlers_test

import (
	"context"
	"errors"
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

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

func TestStaticAssets_TimerJS(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        stubPinger{},
		SecureCookies: true,
	})

	req := httptest.NewRequest(http.MethodGet, "/static/timer.js", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/timer.js status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/javascript") {
		t.Fatalf("Content-Type = %q, want application/javascript", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}
	etag := rec.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) || len(etag) < 10 {
		t.Fatalf("ETag = %q, want quoted sha256", etag)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "data-timer-since") || !strings.Contains(body, "htmx:beforeSwap") {
		t.Fatalf("timer.js missing expected listeners/attributes: %s", body)
	}

	// Conditional request with matching ETag returns 304 Not Modified.
	req304 := httptest.NewRequest(http.MethodGet, "/static/timer.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	router.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 response should have empty body, got %d bytes", rec304.Body.Len())
	}

	// Unknown and path-traversal static requests never succeed (404 or redirect to 404).
	for _, badPath := range []string{
		"/static/missing.js",
		"/static/..%2fauth.templ",
		"/static/..%5cauth.templ",
		"/static/sub/timer.js",
	} {
		badReq := httptest.NewRequest(http.MethodGet, badPath, nil)
		badRec := httptest.NewRecorder()
		router.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", badPath, badRec.Code)
		}
	}
	for _, travPath := range []string{
		"/static/../auth.templ",
		"/static/%2e%2e/auth.templ",
	} {
		travReq := httptest.NewRequest(http.MethodGet, travPath, nil)
		travRec := httptest.NewRecorder()
		router.ServeHTTP(travRec, travReq)
		if travRec.Code != http.StatusNotFound && travRec.Code != http.StatusMovedPermanently && travRec.Code != http.StatusTemporaryRedirect {
			t.Fatalf("GET %s status = %d, want 404 or clean redirect", travPath, travRec.Code)
		}
		if loc := travRec.Header().Get("Location"); loc != "" {
			followReq := httptest.NewRequest(http.MethodGet, loc, nil)
			followRec := httptest.NewRecorder()
			router.ServeHTTP(followRec, followReq)
			if followRec.Code != http.StatusNotFound {
				t.Fatalf("GET %s redirect target %s status = %d, want 404", travPath, loc, followRec.Code)
			}
		}
	}
}

func TestHomeQueueAndViews_Integration(t *testing.T) {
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

	if err := authSvc.BootstrapAdmin(ctx, "admin@views.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@views.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	u1, u1Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Perez", Email: "ana-private@views.test", ModuleID: mods[0].ID, Room: "1A", Phone: "11 1111 1111", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	u2, u2Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto Diaz", Email: "beto-private@views.test", ModuleID: mods[0].ID, Room: "2B", Phone: "11 2222 2222", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create u2: %v", err)
	}
	u3, u3Pass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Cora Lima", Email: "cora-private@views.test", ModuleID: mods[0].ID, Room: "3C", Phone: "", Role: domain.RoleResident,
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

	adminCookie := login("admin@views.test", "AdminPass123")
	u1Cookie := login(u1.Email, u1Pass)
	u2Cookie := login(u2.Email, u2Pass)
	u3Cookie := login(u3.Email, u3Pass)

	// Book u1, u2, u3 in modulo-1.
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

	// u3 requests swap with u2 so both have pending swaps.
	if _, err := swapSvc.RequestSwap(ctx, u3, b3.WasherTurn.ID, b2.WasherTurn.ID); err != nil {
		t.Fatalf("RequestSwap u3->u2: %v", err)
	}

	// 1. Anonymous GET / renders full page with Layout, tabs, polling, and strict privacy.
	anonReq := httptest.NewRequest(http.MethodGet, "/", nil)
	anonRec := httptest.NewRecorder()
	router.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, body = %s", anonRec.Code, anonRec.Body.String())
	}
	anonBody := anonRec.Body.String()
	for _, want := range []string{
		"<!doctype html>",
		`/static/timer.js`,
		`htmx.min.js`,
		`id="queue-panel"`,
		`hx-get="/?module=modulo-1&amp;machine=washer"`,
		`hx-trigger="every 12s"`,
		`hx-swap="outerHTML"`,
		"Módulo 1",
		"Módulo 2",
		"Lavarropas",
		"Secarropas",
		"Turno actual",
		"Ana Perez (1A)",
		"Beto Diaz (2B)",
		"Cora Lima (3C)",
		"08:00 – 08:45",
		"Iniciá sesión para anotarte",
		`/login`,
	} {
		if !strings.Contains(anonBody, want) {
			t.Fatalf("anonymous GET / missing %q in:\n%s", want, anonBody)
		}
	}
	for _, secret := range []string{
		"ana-private@views.test",
		"beto-private@views.test",
		"cora-private@views.test",
		"5491111111111",
		"5491122222222",
		"https://wa.me/",
	} {
		if strings.Contains(anonBody, secret) {
			t.Fatalf("anonymous GET / leaked %q", secret)
		}
	}

	// Unknown module slug returns 404.
	unknownModReq := httptest.NewRequest(http.MethodGet, "/?module=modulo-99", nil)
	unknownModRec := httptest.NewRecorder()
	router.ServeHTTP(unknownModRec, unknownModReq)
	if unknownModRec.Code != http.StatusNotFound {
		t.Fatalf("GET /?module=modulo-99 = %d, want 404", unknownModRec.Code)
	}

	// HTMX GET / returns fragment ONLY (no doctype).
	hxHomeReq := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=washer", nil)
	hxHomeReq.Header.Set("HX-Request", "true")
	hxHomeRec := httptest.NewRecorder()
	router.ServeHTTP(hxHomeRec, hxHomeReq)
	if hxHomeRec.Code != http.StatusOK {
		t.Fatalf("HTMX GET / = %d", hxHomeRec.Code)
	}
	hxHomeBody := hxHomeRec.Body.String()
	if strings.Contains(strings.ToLower(hxHomeBody), "<!doctype html>") {
		t.Fatalf("HTMX GET / returned full document instead of fragment")
	}
	if !strings.Contains(hxHomeBody, `id="queue-panel"`) || !strings.Contains(hxHomeBody, "Ana Perez (1A)") {
		t.Fatalf("HTMX GET / fragment missing expected markers: %s", hxHomeBody)
	}

	// 2. Authenticated resident (u2) holds an active turn, so the join CTA is
	// replaced by the eligibility reason; swap forms, pending swap box, nav badge, and NO private data remain.
	u2Req := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=washer", nil)
	u2Req.AddCookie(u2Cookie)
	u2Rec := httptest.NewRecorder()
	router.ServeHTTP(u2Rec, u2Req)
	if u2Rec.Code != http.StatusOK {
		t.Fatalf("u2 GET / = %d", u2Rec.Code)
	}
	u2Body := u2Rec.Body.String()
	for _, want := range []string{
		`id="nav-unread-badge"`,
		"Ya tenés un turno activo en el lavarropas",
		`action="/swaps"`,
		"Pedir intercambio",
		"Aceptar",
		"Rechazar",
	} {
		if !strings.Contains(u2Body, want) {
			t.Fatalf("u2 GET / missing %q in:\n%s", want, u2Body)
		}
	}
	if strings.Contains(u2Body, `action="/modules/modulo-1/join"`) || strings.Contains(u2Body, "+ Anotame (") {
		t.Fatalf("u2 GET / should hide + Anotame CTA while holding an active turn:\n%s", u2Body)
	}
	for _, secret := range []string{"ana-private@views.test", "5491111111111", "https://wa.me/"} {
		if strings.Contains(u2Body, secret) {
			t.Fatalf("u2 GET / leaked %q", secret)
		}
	}

	// u3 sees outgoing swap cancel button.
	u3Req := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=washer", nil)
	u3Req.AddCookie(u3Cookie)
	u3Rec := httptest.NewRecorder()
	router.ServeHTTP(u3Rec, u3Req)
	if !strings.Contains(u3Rec.Body.String(), "Cancelar pedido") {
		t.Fatalf("u3 GET / missing outgoing swap cancel button")
	}

	// 3. Authenticated Admin on GET / sees Admin nav and wa.me links for turns with phone.
	admHomeReq := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=washer", nil)
	admHomeReq.AddCookie(adminCookie)
	admHomeRec := httptest.NewRecorder()
	router.ServeHTTP(admHomeRec, admHomeReq)
	admHomeBody := admHomeRec.Body.String()
	if !strings.Contains(admHomeBody, `href="/admin"`) || !strings.Contains(admHomeBody, "https://wa.me/5491111111111") {
		t.Fatalf("admin GET / missing admin nav or wa.me link: %s", admHomeBody)
	}

	// 4. u1 starts washer, advances to overtime -> GET /turns/{id} shows live timer + Avisar atraso + Tomar turno (Start) + admin wa.me.
	if _, err := queueSvc.StartTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("start b1: %v", err)
	}
	clk.Set(time.Date(2026, 5, 12, 8, 50, 0, 0, loc))

	// Resident u2 (next) views b1 turn detail -> sees Avisar atraso and Tomar turno, NO wa.me leak.
	turnPath := "/turns/" + strconv.FormatInt(b1.WasherTurn.ID, 10)
	u2TurnReq := httptest.NewRequest(http.MethodGet, turnPath, nil)
	u2TurnReq.AddCookie(u2Cookie)
	u2TurnRec := httptest.NewRecorder()
	router.ServeHTTP(u2TurnRec, u2TurnReq)
	u2TurnBody := u2TurnRec.Body.String()
	for _, want := range []string{
		"<!doctype html>",
		`hx-get="` + turnPath + `"`,
		`hx-trigger="every 12s"`,
		`data-timer-kind="overtime"`,
		`data-timer-since=`,
		`data-cycle-minutes="45"`,
		"Tiempo desde que terminó",
		turnPath + `/nudge`,
		"Avisar atraso",
		"Tomar turno (Start)",
		`id="action-feedback"`,
	} {
		if !strings.Contains(u2TurnBody, want) {
			t.Fatalf("u2 GET %s missing %q in:\n%s", turnPath, want, u2TurnBody)
		}
	}
	if strings.Contains(u2TurnBody, "https://wa.me/") || strings.Contains(u2TurnBody, "5491111111111") {
		t.Fatalf("resident GET %s leaked wa.me/phone", turnPath)
	}

	// HTMX GET /turns/{id} returns fragment only.
	hxTurnReq := httptest.NewRequest(http.MethodGet, turnPath, nil)
	hxTurnReq.Header.Set("HX-Request", "true")
	hxTurnReq.AddCookie(u2Cookie)
	hxTurnRec := httptest.NewRecorder()
	router.ServeHTTP(hxTurnRec, hxTurnReq)
	if strings.Contains(strings.ToLower(hxTurnRec.Body.String()), "<!doctype html>") {
		t.Fatalf("HTMX GET %s returned full page", turnPath)
	}

	// Admin GET /turns/{id} sees coordination wa.me link.
	admTurnReq := httptest.NewRequest(http.MethodGet, turnPath, nil)
	admTurnReq.AddCookie(adminCookie)
	admTurnRec := httptest.NewRecorder()
	router.ServeHTTP(admTurnRec, admTurnReq)
	if !strings.Contains(admTurnRec.Body.String(), "https://wa.me/5491111111111") {
		t.Fatalf("admin GET %s missing wa.me link", turnPath)
	}

	// 5. Disabled Secarropas & Disabled Lavarropas asymmetric views.
	if _, err := adminQueueSvc.ToggleMachine(ctx, admin, b1.DryerTurn.MachineID, false); err != nil {
		t.Fatalf("disable dryer: %v", err)
	}
	dryerReq := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=dryer", nil)
	dryerReq.AddCookie(u1Cookie)
	dryerRec := httptest.NewRecorder()
	router.ServeHTTP(dryerRec, dryerReq)
	dryerBody := dryerRec.Body.String()
	for _, want := range []string{
		`data-disabled="true"`,
		`machine-disabled`,
		"Secarropas deshabilitado — la fila se mantiene ordenada",
	} {
		if !strings.Contains(dryerBody, want) {
			t.Fatalf("disabled dryer view missing %q in:\n%s", want, dryerBody)
		}
	}
	if strings.Contains(dryerBody, "/start") || strings.Contains(dryerBody, "/cancel") {
		t.Fatalf("disabled dryer view should not expose resident action buttons: %s", dryerBody)
	}

	if _, err := adminQueueSvc.ToggleMachine(ctx, admin, b1.WasherTurn.MachineID, false); err != nil {
		t.Fatalf("disable washer: %v", err)
	}
	disWasherReq := httptest.NewRequest(http.MethodGet, "/?module=modulo-1&machine=washer", nil)
	disWasherReq.AddCookie(u1Cookie)
	disWasherRec := httptest.NewRecorder()
	router.ServeHTTP(disWasherRec, disWasherReq)
	disWasherBody := disWasherRec.Body.String()
	if !strings.Contains(disWasherBody, "Lavarropas fuera de servicio") {
		t.Fatalf("disabled washer view missing banner: %s", disWasherBody)
	}
	if strings.Contains(disWasherBody, `action="/modules/modulo-1/join"`) {
		t.Fatalf("disabled washer view should hide + Anotame form: %s", disWasherBody)
	}

	// Re-enable washer for subsequent tests.
	if _, err := adminQueueSvc.ToggleMachine(ctx, admin, b1.WasherTurn.MachineID, true); err != nil {
		t.Fatalf("re-enable washer: %v", err)
	}

	// 6. Notifications polling & OOB nav-unread-badge on POST /notifications/{id}/read.
	notifGetReq := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	notifGetReq.AddCookie(u2Cookie)
	notifGetRec := httptest.NewRecorder()
	router.ServeHTTP(notifGetRec, notifGetReq)
	if !strings.Contains(notifGetRec.Body.String(), `hx-get="/notifications"`) || !strings.Contains(notifGetRec.Body.String(), `hx-trigger="every 15s"`) {
		t.Fatalf("GET /notifications missing 15s polling attrs: %s", notifGetRec.Body.String())
	}

	u2Inbox, err := notifSvc.ListForUser(ctx, u2.ID, 10)
	if err != nil || len(u2Inbox.Items) == 0 {
		t.Fatalf("expected u2 notification, got %+v (err=%v)", u2Inbox, err)
	}
	readReq := httptest.NewRequest(http.MethodPost, "/notifications/"+strconv.FormatInt(u2Inbox.Items[0].ID, 10)+"/read", nil)
	readReq.Header.Set("HX-Request", "true")
	readReq.AddCookie(u2Cookie)
	readRec := httptest.NewRecorder()
	router.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("POST read = %d", readRec.Code)
	}
	readBody := readRec.Body.String()
	if !strings.Contains(readBody, `id="nav-unread-badge"`) || !strings.Contains(readBody, `hx-swap-oob="true"`) {
		t.Fatalf("POST read HTMX missing OOB nav-unread-badge update: %s", readBody)
	}

	// 7. Authenticated GET /login with HX-Request: true returns 200 + HX-Redirect: /.
	authLoginReq := httptest.NewRequest(http.MethodGet, "/login", nil)
	authLoginReq.Header.Set("HX-Request", "true")
	authLoginReq.AddCookie(u1Cookie)
	authLoginRec := httptest.NewRecorder()
	router.ServeHTTP(authLoginRec, authLoginReq)
	if authLoginRec.Code != http.StatusOK || authLoginRec.Header().Get("HX-Redirect") != "/" {
		t.Fatalf("authenticated HTMX GET /login = (%d, %q), want (200, /)", authLoginRec.Code, authLoginRec.Header().Get("HX-Redirect"))
	}

	// 8. Complete Admin page renders inline user edit, manual turn override, machine toggle & reorder forms.
	adminReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	adminReq.AddCookie(adminCookie)
	adminRec := httptest.NewRecorder()
	router.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d", adminRec.Code)
	}
	adminBody := adminRec.Body.String()
	for _, want := range []string{
		`action="/admin/users/` + strconv.FormatInt(u1.ID, 10) + `"`,
		`action="/admin/turns"`,
		`name="include_dryer"`,
		`action="/admin/machines/` + strconv.FormatInt(b1.WasherTurn.MachineID, 10) + `/toggle"`,
		`action="/admin/machines/` + strconv.FormatInt(b1.DryerTurn.MachineID, 10) + `/toggle"`,
		`action="/admin/machines/` + strconv.FormatInt(b1.WasherTurn.MachineID, 10) + `/reorder"`,
		`name="turn_ids"`,
		"Módulo 1",
		"Módulo 2",
	} {
		if !strings.Contains(adminBody, want) {
			t.Fatalf("GET /admin missing %q in:\n%s", want, adminBody)
		}
	}
	// Ensure one-time password attr regex stays intact when no reset happened.
	if regexp.MustCompile(`data-initial-password=`).MatchString(adminBody) {
		t.Fatalf("GET /admin should not show empty data-initial-password")
	}

	// 9. Public read of Modulo 2 works for u1 (resident of Modulo 1) without + Anotame CTA.
	mod2Req := httptest.NewRequest(http.MethodGet, "/?module=modulo-2&machine=washer", nil)
	mod2Req.AddCookie(u1Cookie)
	mod2Rec := httptest.NewRecorder()
	router.ServeHTTP(mod2Rec, mod2Req)
	if mod2Rec.Code != http.StatusOK {
		t.Fatalf("GET /?module=modulo-2 = %d", mod2Rec.Code)
	}
	if strings.Contains(mod2Rec.Body.String(), `action="/modules/modulo-2/join"`) {
		t.Fatalf("modulo-1 resident should not see join form on modulo-2")
	}

	// 10. Admin-only phone helpers enforce ErrForbidden for residents and inactive admins.
	if _, err := queueSvc.GetTurnOwnerPhoneForAdmin(ctx, u1, b1.WasherTurn.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident GetTurnOwnerPhoneForAdmin err = %v, want ErrForbidden", err)
	}
	if _, err := queueSvc.GetModuleTurnPhonesForAdmin(ctx, u1, mods[0].ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident GetModuleTurnPhonesForAdmin err = %v, want ErrForbidden", err)
	}
	inactiveAdmin := admin
	inactiveAdmin.Active = false
	if _, err := queueSvc.GetTurnOwnerPhoneForAdmin(ctx, inactiveAdmin, b1.WasherTurn.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("inactive admin GetTurnOwnerPhoneForAdmin err = %v, want ErrForbidden", err)
	}

	// 11. Waiting-start and elapsed timer kinds render accurately on TurnDetail.
	b2TurnPath := "/turns/" + strconv.FormatInt(b2.WasherTurn.ID, 10)
	// b1 is running (overtime), b2 is waiting; let's check b1 elapsed before overtime vs b2 waiting:
	// Release b1 so b2 becomes ready (waiting_start), then start b2 -> elapsed.
	if _, err := queueSvc.ReleaseTurn(ctx, u1, b1.WasherTurn.ID); err != nil {
		t.Fatalf("release b1: %v", err)
	}
	b2ReadyReq := httptest.NewRequest(http.MethodGet, b2TurnPath, nil)
	b2ReadyReq.AddCookie(u2Cookie)
	b2ReadyRec := httptest.NewRecorder()
	router.ServeHTTP(b2ReadyRec, b2ReadyReq)
	if !strings.Contains(b2ReadyRec.Body.String(), `data-timer-kind="waiting_start"`) {
		t.Fatalf("ready turn missing waiting_start timer kind: %s", b2ReadyRec.Body.String())
	}
	if _, err := queueSvc.StartTurn(ctx, u2, b2.WasherTurn.ID); err != nil {
		t.Fatalf("start b2: %v", err)
	}
	b2RunReq := httptest.NewRequest(http.MethodGet, b2TurnPath, nil)
	b2RunReq.AddCookie(u2Cookie)
	b2RunRec := httptest.NewRecorder()
	router.ServeHTTP(b2RunRec, b2RunReq)
	if !strings.Contains(b2RunRec.Body.String(), `data-timer-kind="elapsed"`) {
		t.Fatalf("running turn missing elapsed timer kind: %s", b2RunRec.Body.String())
	}
}

// TestHomeJoinCTA_Eligibility_Integration pins S1: the "+ Anotame" CTA only
// renders when the viewer can actually book; otherwise a visible reason replaces it.
func TestHomeJoinCTA_Eligibility_Integration(t *testing.T) {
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

	if err := authSvc.BootstrapAdmin(ctx, "admin@cta.test", "AdminPass123"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminRow, err := store.Queries().GetUserByEmailLower(ctx, "admin@cta.test")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	admin := domain.User{ID: adminRow.ID, ModuleID: adminRow.ModuleID, Role: domain.RoleAdmin, Active: true}

	mods, err := adminUserSvc.ListModules(ctx)
	if err != nil {
		t.Fatalf("ListModules: %v", err)
	}

	ana, anaPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Ana Cta", Email: "ana-cta@test.local", ModuleID: mods[0].ID, Room: "1A", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create ana: %v", err)
	}
	beto, betoPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Beto Cta", Email: "beto-cta@test.local", ModuleID: mods[0].ID, Room: "2B", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create beto: %v", err)
	}
	cara, caraPass, err := adminUserSvc.CreateUser(ctx, admin, service.CreateUserInput{
		Name: "Cara Cta", Email: "cara-cta@test.local", ModuleID: mods[0].ID, Room: "3C", Role: domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("create cara: %v", err)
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

	anaCookie := login(ana.Email, anaPass)
	betoCookie := login(beto.Email, betoPass)
	caraCookie := login(cara.Email, caraPass)

	// Ana uses her weekly quota: book -> start -> release (completed counts toward quota, no active turn left).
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

	// Beto holds an active waiting turn.
	if _, err := queueSvc.BookWasher(ctx, beto, mods[0].Slug); err != nil {
		t.Fatalf("beto book: %v", err)
	}

	getHome := func(cookie *http.Cookie) string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / status = %d", rec.Code)
		}
		return rec.Body.String()
	}

	// Weekly quota used -> reason shown, no CTA.
	anaBody := getHome(anaCookie)
	if !strings.Contains(anaBody, "Ya usaste tu turno semanal de lavarropas") {
		t.Fatalf("ana home missing weekly-quota reason: %s", anaBody)
	}
	if strings.Contains(anaBody, "+ Anotame") {
		t.Fatalf("ana home should not show + Anotame with quota used: %s", anaBody)
	}

	// Active turn on washer -> reason shown, no CTA.
	betoBody := getHome(betoCookie)
	if !strings.Contains(betoBody, "Ya tenés un turno activo en el lavarropas") {
		t.Fatalf("beto home missing active-turn reason: %s", betoBody)
	}
	if strings.Contains(betoBody, "+ Anotame") {
		t.Fatalf("beto home should not show + Anotame with active turn: %s", betoBody)
	}

	// Eligible viewer -> CTA shown.
	caraBody := getHome(caraCookie)
	if !strings.Contains(caraBody, "+ Anotame") {
		t.Fatalf("cara home missing + Anotame CTA: %s", caraBody)
	}
}
