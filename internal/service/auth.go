package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/auth"
	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
)

const SessionTTL = 30 * 24 * time.Hour

type AuthService struct {
	store              *db.Store
	clock              func() time.Time
	defaultPhonePrefix string
}

func NewAuthService(store *db.Store, clock func() time.Time, defaultPhonePrefix string) *AuthService {
	if clock == nil {
		clock = time.Now
	}
	if strings.TrimSpace(defaultPhonePrefix) == "" {
		defaultPhonePrefix = domain.DefaultPhonePrefix
	}
	return &AuthService{
		store:              store,
		clock:              clock,
		defaultPhonePrefix: defaultPhonePrefix,
	}
}

// BootstrapAdmin idempotently creates the first admin user in modulo-1 when zero admins exist.
func (s *AuthService) BootstrapAdmin(ctx context.Context, email, password string) error {
	trimmedEmail := strings.TrimSpace(email)
	if trimmedEmail == "" || password == "" {
		return nil
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash bootstrap password: %w", err)
	}

	return s.store.InTx(ctx, func(q *db.Queries) error {
		adminCount, err := q.CountAdmins(ctx)
		if err != nil {
			return fmt.Errorf("count admins: %w", err)
		}
		if adminCount > 0 {
			return nil
		}

		mod, err := q.GetModuleBySlug(ctx, "modulo-1")
		if err != nil {
			return fmt.Errorf("get modulo-1: %w", err)
		}

		if _, err := q.CreateUser(ctx, db.CreateUserParams{
			ModuleID:     mod.ID,
			Name:         "Admin",
			Email:        trimmedEmail,
			Room:         "Admin",
			Phone:        nil,
			PasswordHash: hash,
			Role:         string(domain.RoleAdmin),
			Active:       true,
		}); err != nil {
			if db.IsUniqueViolation(err, "users_email_lower_uq") {
				return domain.ErrConflict
			}
			return fmt.Errorf("create bootstrap admin: %w", err)
		}
		return nil
	})
}

func (s *AuthService) Login(ctx context.Context, email, password string) (domain.User, string, error) {
	trimmedEmail := strings.TrimSpace(email)
	if trimmedEmail == "" || password == "" {
		return domain.User{}, "", domain.ErrInvalidCredentials
	}

	u, err := s.store.Queries().GetUserByEmailLower(ctx, trimmedEmail)
	if err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, "", domain.ErrInvalidCredentials
		}
		return domain.User{}, "", fmt.Errorf("lookup user by email: %w", err)
	}

	ok, err := auth.VerifyPassword(password, u.PasswordHash)
	if err != nil {
		return domain.User{}, "", fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return domain.User{}, "", domain.ErrInvalidCredentials
	}
	if !u.Active {
		return domain.User{}, "", domain.ErrUserInactive
	}

	rawToken, tokenHash, err := auth.GenerateSessionToken()
	if err != nil {
		return domain.User{}, "", fmt.Errorf("generate session token: %w", err)
	}

	expiresAt := s.clock().UTC().Add(SessionTTL)
	if _, err := s.store.Queries().CreateSession(ctx, db.CreateSessionParams{
		TokenHash: tokenHash,
		UserID:    u.ID,
		ExpiresAt: expiresAt,
	}); err != nil {
		return domain.User{}, "", fmt.Errorf("create session: %w", err)
	}

	return dbUserToDomain(u), rawToken, nil
}

func (s *AuthService) Authenticate(ctx context.Context, rawToken string) (domain.User, error) {
	if strings.TrimSpace(rawToken) == "" {
		return domain.User{}, domain.ErrInvalidCredentials
	}

	tokenHash := auth.HashSessionToken(rawToken)
	row, err := s.store.Queries().GetSessionWithUser(ctx, tokenHash)
	if err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, domain.ErrInvalidCredentials
		}
		return domain.User{}, fmt.Errorf("lookup session: %w", err)
	}

	now := s.clock().UTC()
	if !row.ExpiresAt.After(now) {
		_, _ = s.store.Queries().DeleteSession(ctx, tokenHash)
		return domain.User{}, domain.ErrInvalidCredentials
	}

	if !row.Active {
		return domain.User{}, domain.ErrUserInactive
	}

	return sessionRowToDomain(row), nil
}

func (s *AuthService) Logout(ctx context.Context, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	tokenHash := auth.HashSessionToken(rawToken)
	if _, err := s.store.Queries().DeleteSession(ctx, tokenHash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *AuthService) UpdateProfile(ctx context.Context, userID int64, name, phone string) (domain.User, error) {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return domain.User{}, fmt.Errorf("%w: name is required", domain.ErrValidation)
	}

	normPhone := domain.NormalizePhone(phone, s.defaultPhonePrefix)
	u, err := s.store.Queries().UpdateUserProfile(ctx, db.UpdateUserProfileParams{
		ID:    userID,
		Name:  trimmedName,
		Phone: optionalStringPtr(normPhone),
	})
	if err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, domain.ErrNotFound
		}
		return domain.User{}, fmt.Errorf("update profile: %w", err)
	}

	return dbUserToDomain(u), nil
}

func (s *AuthService) ChangePassword(ctx context.Context, userID int64, currentPassword, newPassword string) error {
	if len(newPassword) < 6 {
		return fmt.Errorf("%w: password must be at least 6 characters", domain.ErrValidation)
	}

	u, err := s.store.Queries().GetUserByID(ctx, userID)
	if err != nil {
		if db.IsNotFound(err) {
			return domain.ErrNotFound
		}
		return fmt.Errorf("get user: %w", err)
	}

	ok, err := auth.VerifyPassword(currentPassword, u.PasswordHash)
	if err != nil {
		return fmt.Errorf("verify current password: %w", err)
	}
	if !ok {
		return domain.ErrInvalidCredentials
	}

	newHash, err := auth.HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("hash new password: %w", err)
	}

	return s.store.InTx(ctx, func(q *db.Queries) error {
		rows, err := q.UpdateUserPassword(ctx, db.UpdateUserPasswordParams{
			ID:           userID,
			PasswordHash: newHash,
		})
		if err != nil {
			return fmt.Errorf("update password: %w", err)
		}
		if rows == 0 {
			return domain.ErrNotFound
		}
		if _, err := q.DeleteSessionsByUserID(ctx, userID); err != nil {
			return fmt.Errorf("revoke sessions: %w", err)
		}
		return nil
	})
}

func dbUserToDomain(u db.User) domain.User {
	var phone string
	if u.Phone != nil {
		phone = *u.Phone
	}
	return domain.User{
		ID:        u.ID,
		ModuleID:  u.ModuleID,
		Name:      u.Name,
		Email:     u.Email,
		Room:      u.Room,
		Phone:     phone,
		Role:      domain.UserRole(u.Role),
		Active:    u.Active,
		CreatedAt: u.CreatedAt,
		UpdatedAt: u.UpdatedAt,
	}
}

func sessionRowToDomain(r db.GetSessionWithUserRow) domain.User {
	var phone string
	if r.Phone != nil {
		phone = *r.Phone
	}
	return domain.User{
		ID:        r.ID,
		ModuleID:  r.ModuleID,
		Name:      r.Name,
		Email:     r.Email,
		Room:      r.Room,
		Phone:     phone,
		Role:      domain.UserRole(r.Role),
		Active:    r.Active,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}
}

func optionalStringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
