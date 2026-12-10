package service

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/auth"
	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
)

type AdminUserService struct {
	store              *db.Store
	clock              func() time.Time
	defaultPhonePrefix string
}

func NewAdminUserService(store *db.Store, clock func() time.Time, defaultPhonePrefix string) *AdminUserService {
	if clock == nil {
		clock = time.Now
	}
	if strings.TrimSpace(defaultPhonePrefix) == "" {
		defaultPhonePrefix = domain.DefaultPhonePrefix
	}
	return &AdminUserService{
		store:              store,
		clock:              clock,
		defaultPhonePrefix: defaultPhonePrefix,
	}
}

type CreateUserInput struct {
	Name     string
	Email    string
	ModuleID int64
	Room     string
	Phone    string
	Role     domain.UserRole
}

type UpdateUserInput struct {
	Name     string
	Email    string
	ModuleID int64
	Room     string
	Phone    string
	Role     domain.UserRole
}

func (s *AdminUserService) ListModules(ctx context.Context) ([]domain.Module, error) {
	rows, err := s.store.Queries().ListModules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list modules: %w", err)
	}
	out := make([]domain.Module, 0, len(rows))
	for _, m := range rows {
		out = append(out, domain.Module{
			ID:        m.ID,
			Slug:      m.Slug,
			Name:      m.Name,
			CreatedAt: m.CreatedAt,
		})
	}
	return out, nil
}

func (s *AdminUserService) ListUsers(ctx context.Context, actor domain.User) ([]domain.User, error) {
	if !isActiveAdmin(actor) {
		return nil, domain.ErrForbidden
	}

	rows, err := s.store.Queries().ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := make([]domain.User, 0, len(rows))
	for _, u := range rows {
		out = append(out, dbUserToDomain(u))
	}
	return out, nil
}

func (s *AdminUserService) GetUser(ctx context.Context, actor domain.User, userID int64) (domain.User, error) {
	if !isActiveAdmin(actor) {
		return domain.User{}, domain.ErrForbidden
	}

	u, err := s.store.Queries().GetUserByID(ctx, userID)
	if err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, domain.ErrNotFound
		}
		return domain.User{}, fmt.Errorf("get user: %w", err)
	}
	return dbUserToDomain(u), nil
}

func (s *AdminUserService) CreateUser(ctx context.Context, actor domain.User, in CreateUserInput) (domain.User, string, error) {
	if !isActiveAdmin(actor) {
		return domain.User{}, "", domain.ErrForbidden
	}

	name, email, room, role, err := validateUserFields(in.Name, in.Email, in.ModuleID, in.Room, in.Role)
	if err != nil {
		return domain.User{}, "", err
	}

	if _, err := s.store.Queries().GetModuleByID(ctx, in.ModuleID); err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, "", fmt.Errorf("%w: invalid module_id", domain.ErrValidation)
		}
		return domain.User{}, "", fmt.Errorf("lookup module: %w", err)
	}

	plainPass, err := auth.GenerateInitialPassword()
	if err != nil {
		return domain.User{}, "", fmt.Errorf("generate initial password: %w", err)
	}
	passHash, err := auth.HashPassword(plainPass)
	if err != nil {
		return domain.User{}, "", fmt.Errorf("hash initial password: %w", err)
	}

	normPhone := domain.NormalizePhone(in.Phone, s.defaultPhonePrefix)
	created, err := s.store.Queries().CreateUser(ctx, db.CreateUserParams{
		ModuleID:     in.ModuleID,
		Name:         name,
		Email:        email,
		Room:         room,
		Phone:        optionalStringPtr(normPhone),
		PasswordHash: passHash,
		Role:         string(role),
		Active:       true,
	})
	if err != nil {
		if db.IsUniqueViolation(err, "users_email_lower_uq") {
			return domain.User{}, "", domain.ErrConflict
		}
		return domain.User{}, "", fmt.Errorf("create user: %w", err)
	}

	return dbUserToDomain(created), plainPass, nil
}

func (s *AdminUserService) UpdateUser(ctx context.Context, actor domain.User, userID int64, in UpdateUserInput) (domain.User, error) {
	if !isActiveAdmin(actor) {
		return domain.User{}, domain.ErrForbidden
	}

	name, email, room, role, err := validateUserFields(in.Name, in.Email, in.ModuleID, in.Room, in.Role)
	if err != nil {
		return domain.User{}, err
	}

	if _, err := s.store.Queries().GetModuleByID(ctx, in.ModuleID); err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, fmt.Errorf("%w: invalid module_id", domain.ErrValidation)
		}
		return domain.User{}, fmt.Errorf("lookup module: %w", err)
	}

	normPhone := domain.NormalizePhone(in.Phone, s.defaultPhonePrefix)
	updated, err := s.store.Queries().UpdateUserAdmin(ctx, db.UpdateUserAdminParams{
		ID:       userID,
		Name:     name,
		Email:    email,
		ModuleID: in.ModuleID,
		Room:     room,
		Phone:    optionalStringPtr(normPhone),
		Role:     string(role),
	})
	if err != nil {
		if db.IsNotFound(err) {
			return domain.User{}, domain.ErrNotFound
		}
		if db.IsUniqueViolation(err, "users_email_lower_uq") {
			return domain.User{}, domain.ErrConflict
		}
		return domain.User{}, fmt.Errorf("update user: %w", err)
	}

	return dbUserToDomain(updated), nil
}

func (s *AdminUserService) ResetPassword(ctx context.Context, actor domain.User, userID int64) (string, error) {
	if !isActiveAdmin(actor) {
		return "", domain.ErrForbidden
	}

	plainPass, err := auth.GenerateInitialPassword()
	if err != nil {
		return "", fmt.Errorf("generate reset password: %w", err)
	}
	passHash, err := auth.HashPassword(plainPass)
	if err != nil {
		return "", fmt.Errorf("hash reset password: %w", err)
	}

	err = s.store.InTx(ctx, func(q *db.Queries) error {
		rows, err := q.UpdateUserPassword(ctx, db.UpdateUserPasswordParams{
			ID:           userID,
			PasswordHash: passHash,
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
	if err != nil {
		return "", err
	}

	return plainPass, nil
}

func (s *AdminUserService) SetUserActive(ctx context.Context, actor domain.User, userID int64, active bool) (domain.User, error) {
	if !isActiveAdmin(actor) {
		return domain.User{}, domain.ErrForbidden
	}

	var out domain.User
	err := s.store.InTx(ctx, func(q *db.Queries) error {
		updated, err := q.SetUserActive(ctx, db.SetUserActiveParams{
			ID:     userID,
			Active: active,
		})
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("set user active: %w", err)
		}
		if !active {
			if _, err := q.DeleteSessionsByUserID(ctx, userID); err != nil {
				return fmt.Errorf("revoke sessions on deactivation: %w", err)
			}
		}
		out = dbUserToDomain(updated)
		return nil
	})
	if err != nil {
		return domain.User{}, err
	}

	return out, nil
}

func isActiveAdmin(actor domain.User) bool {
	return actor.IsAdmin() && actor.Active
}

func validateUserFields(rawName, rawEmail string, moduleID int64, rawRoom string, role domain.UserRole) (string, string, string, domain.UserRole, error) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return "", "", "", "", fmt.Errorf("%w: name is required", domain.ErrValidation)
	}
	email := strings.TrimSpace(rawEmail)
	if email == "" {
		return "", "", "", "", fmt.Errorf("%w: email is required", domain.ErrValidation)
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "", "", "", "", fmt.Errorf("%w: invalid email", domain.ErrValidation)
	}
	if moduleID <= 0 {
		return "", "", "", "", fmt.Errorf("%w: module_id is required", domain.ErrValidation)
	}
	room := strings.TrimSpace(rawRoom)
	if room == "" {
		return "", "", "", "", fmt.Errorf("%w: room is required", domain.ErrValidation)
	}
	if role != domain.RoleResident && role != domain.RoleAdmin {
		return "", "", "", "", fmt.Errorf("%w: invalid role", domain.ErrValidation)
	}
	return name, email, room, role, nil
}
