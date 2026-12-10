package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestAuthAndAdminUsersIntegration(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()

	clk := &testClock{now: time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)}
	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminSvc := service.NewAdminUserService(store, clk.Now, "549")

	// 1. BootstrapAdmin skips when credentials are blank, then creates idempotently.
	if err := authSvc.BootstrapAdmin(ctx, "", ""); err != nil {
		t.Fatalf("BootstrapAdmin empty err = %v", err)
	}
	count, err := store.Queries().CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins: %v", err)
	}
	if count != 0 {
		t.Fatalf("CountAdmins after empty bootstrap = %d, want 0", count)
	}

	if err := authSvc.BootstrapAdmin(ctx, "admin@lavadero.local", "AdminPass123!"); err != nil {
		t.Fatalf("BootstrapAdmin first err = %v", err)
	}
	if err := authSvc.BootstrapAdmin(ctx, "other@lavadero.local", "OtherPass123!"); err != nil {
		t.Fatalf("BootstrapAdmin second (idempotent) err = %v", err)
	}
	count, err = store.Queries().CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins: %v", err)
	}
	if count != 1 {
		t.Fatalf("CountAdmins = %d, want 1", count)
	}

	// Admin logs in case-insensitively.
	adminUser, adminTok, err := authSvc.Login(ctx, "ADMIN@LAVADERO.LOCAL", "AdminPass123!")
	if err != nil {
		t.Fatalf("admin Login err = %v", err)
	}
	if adminUser.Name != "Admin" || adminUser.Room != "Admin" || !adminUser.IsAdmin() {
		t.Fatalf("unexpected bootstrap admin user: %+v", adminUser)
	}
	authedAdmin, err := authSvc.Authenticate(ctx, adminTok)
	if err != nil || authedAdmin.ID != adminUser.ID {
		t.Fatalf("Authenticate admin = (%+v, %v), want id %d", authedAdmin, err, adminUser.ID)
	}

	// 2. Admin creates resident + duplicate case-insensitive email conflict.
	modules, err := adminSvc.ListModules(ctx)
	if err != nil || len(modules) < 2 {
		t.Fatalf("ListModules = (%v, %v)", modules, err)
	}
	mod1 := modules[0]
	mod2 := modules[1]

	resident, initPass, err := adminSvc.CreateUser(ctx, adminUser, service.CreateUserInput{
		Name:     "Juan Perez",
		Email:    "Juan@Example.com",
		ModuleID: mod1.ID,
		Room:     "Hab 12",
		Phone:    "011 4567-8901",
		Role:     domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("CreateUser resident err = %v", err)
	}
	if len(initPass) != 6 {
		t.Fatalf("len(initPass) = %d, want 6", len(initPass))
	}
	if resident.Phone != "5491145678901" {
		t.Fatalf("resident.Phone = %q, want 5491145678901", resident.Phone)
	}

	_, _, err = adminSvc.CreateUser(ctx, adminUser, service.CreateUserInput{
		Name:     "Otro Juan",
		Email:    "juan@example.com",
		ModuleID: mod1.ID,
		Room:     "Hab 13",
		Role:     domain.RoleResident,
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate email CreateUser err = %v, want ErrConflict", err)
	}

	// Non-admin actor is forbidden on all admin operations.
	if _, err := adminSvc.ListUsers(ctx, resident); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident ListUsers err = %v, want ErrForbidden", err)
	}
	if _, _, err := adminSvc.CreateUser(ctx, resident, service.CreateUserInput{
		Name: "X", Email: "x@example.com", ModuleID: mod1.ID, Room: "1A", Role: domain.RoleResident,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident CreateUser err = %v, want ErrForbidden", err)
	}
	if _, err := adminSvc.UpdateUser(ctx, resident, resident.ID, service.UpdateUserInput{
		Name: "X", Email: "juan@example.com", ModuleID: mod1.ID, Room: "1A", Role: domain.RoleResident,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident UpdateUser err = %v, want ErrForbidden", err)
	}
	if _, err := adminSvc.ResetPassword(ctx, resident, resident.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident ResetPassword err = %v, want ErrForbidden", err)
	}
	if _, err := adminSvc.SetUserActive(ctx, resident, resident.ID, false); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("resident SetUserActive err = %v, want ErrForbidden", err)
	}

	// 3. Resident login, bad password, authenticate, logout, expiry.
	if _, _, err := authSvc.Login(ctx, "juan@example.com", "WRONG!"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("wrong password Login err = %v, want ErrInvalidCredentials", err)
	}

	_, resTok, err := authSvc.Login(ctx, "JUAN@EXAMPLE.COM", initPass)
	if err != nil {
		t.Fatalf("resident Login err = %v", err)
	}
	authedRes, err := authSvc.Authenticate(ctx, resTok)
	if err != nil || authedRes.ID != resident.ID {
		t.Fatalf("Authenticate resident = (%+v, %v)", authedRes, err)
	}

	// Logout deletes session.
	if err := authSvc.Logout(ctx, resTok); err != nil {
		t.Fatalf("Logout err = %v", err)
	}
	if _, err := authSvc.Authenticate(ctx, resTok); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("Authenticate after logout err = %v, want ErrInvalidCredentials", err)
	}

	// 4. Profile update & password change.
	if _, err := authSvc.UpdateProfile(ctx, resident.ID, "   ", "1122334455"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty name UpdateProfile err = %v, want ErrValidation", err)
	}
	updatedProfile, err := authSvc.UpdateProfile(ctx, resident.ID, "Juan P.", "+54 9 11 9999-8888")
	if err != nil {
		t.Fatalf("UpdateProfile err = %v", err)
	}
	if updatedProfile.Name != "Juan P." || updatedProfile.Phone != "5491199998888" {
		t.Fatalf("unexpected updated profile: %+v", updatedProfile)
	}

	if err := authSvc.ChangePassword(ctx, resident.ID, "wrong", "newpass123"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("ChangePassword wrong current err = %v, want ErrInvalidCredentials", err)
	}
	if err := authSvc.ChangePassword(ctx, resident.ID, initPass, "12345"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ChangePassword short new err = %v, want ErrValidation", err)
	}
	if err := authSvc.ChangePassword(ctx, resident.ID, initPass, "NewPass99"); err != nil {
		t.Fatalf("ChangePassword err = %v", err)
	}
	if _, _, err := authSvc.Login(ctx, "juan@example.com", initPass); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("old password still accepted")
	}
	_, resTok2, err := authSvc.Login(ctx, "juan@example.com", "NewPass99")
	if err != nil {
		t.Fatalf("login with new password err = %v", err)
	}

	// 5. Admin UpdateUser.
	updatedByAdmin, err := adminSvc.UpdateUser(ctx, adminUser, resident.ID, service.UpdateUserInput{
		Name:     "Juan Carlos",
		Email:    "juancarlos@example.com",
		ModuleID: mod2.ID,
		Room:     "Hab 22",
		Phone:    "11 5555-6666",
		Role:     domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("UpdateUser err = %v", err)
	}
	if updatedByAdmin.ModuleID != mod2.ID || updatedByAdmin.Room != "Hab 22" || updatedByAdmin.Phone != "5491155556666" {
		t.Fatalf("unexpected admin updated user: %+v", updatedByAdmin)
	}

	// 6. Admin ResetPassword revokes existing sessions and sets new 6-char code.
	resetPass, err := adminSvc.ResetPassword(ctx, adminUser, resident.ID)
	if err != nil {
		t.Fatalf("ResetPassword err = %v", err)
	}
	if len(resetPass) != 6 {
		t.Fatalf("len(resetPass) = %d, want 6", len(resetPass))
	}
	if _, err := authSvc.Authenticate(ctx, resTok2); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("existing session should be revoked after ResetPassword, got err = %v", err)
	}
	_, resTok3, err := authSvc.Login(ctx, "juancarlos@example.com", resetPass)
	if err != nil {
		t.Fatalf("Login with reset password err = %v", err)
	}

	// 7. Admin SetUserActive(false) revokes sessions and blocks login; reactivate restores login.
	deactivated, err := adminSvc.SetUserActive(ctx, adminUser, resident.ID, false)
	if err != nil {
		t.Fatalf("SetUserActive(false) err = %v", err)
	}
	if deactivated.Active {
		t.Fatalf("expected active = false")
	}
	if _, err := authSvc.Authenticate(ctx, resTok3); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("session after deactivation err = %v, want ErrInvalidCredentials", err)
	}
	if _, _, err := authSvc.Login(ctx, "juancarlos@example.com", resetPass); !errors.Is(err, domain.ErrUserInactive) {
		t.Fatalf("Login when inactive err = %v, want ErrUserInactive", err)
	}

	reactivated, err := adminSvc.SetUserActive(ctx, adminUser, resident.ID, true)
	if err != nil || !reactivated.Active {
		t.Fatalf("SetUserActive(true) = (%+v, %v)", reactivated, err)
	}
	_, resTok4, err := authSvc.Login(ctx, "juancarlos@example.com", resetPass)
	if err != nil {
		t.Fatalf("Login after reactivation err = %v", err)
	}

	// 8. Session expiry after 30 days.
	clk.Advance(30*24*time.Hour + time.Minute)
	if _, err := authSvc.Authenticate(ctx, resTok4); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("expired session Authenticate err = %v, want ErrInvalidCredentials", err)
	}
}

func TestAuthService_ChangePasswordRevokesActiveSessions(t *testing.T) {
	store := setupServiceTestDB(t)
	ctx := context.Background()

	clk := &testClock{now: time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)}
	authSvc := service.NewAuthService(store, clk.Now, "549")
	adminSvc := service.NewAdminUserService(store, clk.Now, "549")

	if err := authSvc.BootstrapAdmin(ctx, "admin@lavadero.local", "AdminPass123!"); err != nil {
		t.Fatalf("BootstrapAdmin: %v", err)
	}
	adminUser, _, err := authSvc.Login(ctx, "admin@lavadero.local", "AdminPass123!")
	if err != nil {
		t.Fatalf("admin Login: %v", err)
	}
	mods, err := adminSvc.ListModules(ctx)
	if err != nil || len(mods) == 0 {
		t.Fatalf("ListModules: %v", err)
	}
	resident, initPass, err := adminSvc.CreateUser(ctx, adminUser, service.CreateUserInput{
		Name:     "Lucia Paz",
		Email:    "lucia@example.com",
		ModuleID: mods[0].ID,
		Room:     "Hab 5",
		Role:     domain.RoleResident,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Simulate two active sessions (e.g. phone + laptop).
	_, tok1, err := authSvc.Login(ctx, "lucia@example.com", initPass)
	if err != nil {
		t.Fatalf("Login 1: %v", err)
	}
	_, tok2, err := authSvc.Login(ctx, "lucia@example.com", initPass)
	if err != nil {
		t.Fatalf("Login 2: %v", err)
	}

	// Rejected ChangePassword must leave active sessions untouched.
	if err := authSvc.ChangePassword(ctx, resident.ID, "WRONG!", "NewPass123"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("wrong current password err = %v, want ErrInvalidCredentials", err)
	}
	if _, err := authSvc.Authenticate(ctx, tok1); err != nil {
		t.Fatalf("tok1 should stay valid after failed ChangePassword: %v", err)
	}

	// Successful ChangePassword revokes all active sessions atomically.
	if err := authSvc.ChangePassword(ctx, resident.ID, initPass, "NewPass123"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if _, err := authSvc.Authenticate(ctx, tok1); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("tok1 should be revoked after ChangePassword, got err = %v", err)
	}
	if _, err := authSvc.Authenticate(ctx, tok2); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("tok2 should be revoked after ChangePassword, got err = %v", err)
	}

	// Old password fails; new password logs in cleanly.
	if _, _, err := authSvc.Login(ctx, "lucia@example.com", initPass); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("old password should fail after ChangePassword, got %v", err)
	}
	if _, _, err := authSvc.Login(ctx, "lucia@example.com", "NewPass123"); err != nil {
		t.Fatalf("new password Login err = %v", err)
	}
}
