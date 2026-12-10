package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/aitorHolzmann/listoElLava/internal/views"
)

type adminUsersHandler struct {
	logger     *slog.Logger
	adminUsers *service.AdminUserService
}

func (h *adminUsersHandler) getAdmin(w http.ResponseWriter, r *http.Request) {
	actor, _ := UserFromContext(r.Context())
	h.renderAdminPage(w, r, actor, http.StatusOK, "", "", "")
}

func (h *adminUsersHandler) postCreateUser(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminUsers == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	moduleID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("module_id")), 10, 64)
	if err != nil {
		h.renderAdminPage(w, r, actor, http.StatusUnprocessableEntity, "", "", "Módulo inválido.")
		return
	}

	created, oneTimePass, err := h.adminUsers.CreateUser(r.Context(), actor, service.CreateUserInput{
		Name:     r.FormValue("name"),
		Email:    r.FormValue("email"),
		ModuleID: moduleID,
		Room:     r.FormValue("room"),
		Phone:    r.FormValue("phone"),
		Role:     domain.UserRole(strings.TrimSpace(r.FormValue("role"))),
	})
	if err != nil {
		status, msg := mapAdminUserError(h.logger, r, err, "No se pudo crear el usuario.")
		h.renderAdminPage(w, r, actor, status, "", "", msg)
		return
	}

	h.renderAdminPage(w, r, actor, http.StatusCreated, oneTimePass, "Usuario creado: "+created.Name, "")
}

func (h *adminUsersHandler) postUpdateUser(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminUsers == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || userID <= 0 {
		h.renderAdminPage(w, r, actor, http.StatusBadRequest, "", "", "ID de usuario inválido.")
		return
	}
	moduleID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("module_id")), 10, 64)
	if err != nil {
		h.renderAdminPage(w, r, actor, http.StatusUnprocessableEntity, "", "", "Módulo inválido.")
		return
	}

	updated, err := h.adminUsers.UpdateUser(r.Context(), actor, userID, service.UpdateUserInput{
		Name:     r.FormValue("name"),
		Email:    r.FormValue("email"),
		ModuleID: moduleID,
		Room:     r.FormValue("room"),
		Phone:    r.FormValue("phone"),
		Role:     domain.UserRole(strings.TrimSpace(r.FormValue("role"))),
	})
	if err != nil {
		status, msg := mapAdminUserError(h.logger, r, err, "No se pudo actualizar el usuario.")
		h.renderAdminPage(w, r, actor, status, "", "", msg)
		return
	}

	h.renderAdminPage(w, r, actor, http.StatusOK, "", "Usuario actualizado: "+updated.Name, "")
}

func (h *adminUsersHandler) postResetPassword(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminUsers == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || userID <= 0 {
		h.renderAdminPage(w, r, actor, http.StatusBadRequest, "", "", "ID de usuario inválido.")
		return
	}

	oneTimePass, err := h.adminUsers.ResetPassword(r.Context(), actor, userID)
	if err != nil {
		status, msg := mapAdminUserError(h.logger, r, err, "No se pudo resetear la contraseña.")
		h.renderAdminPage(w, r, actor, status, "", "", msg)
		return
	}

	h.renderAdminPage(w, r, actor, http.StatusOK, oneTimePass, "Contraseña reseteada.", "")
}

func (h *adminUsersHandler) postToggleActive(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminUsers == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || userID <= 0 {
		h.renderAdminPage(w, r, actor, http.StatusBadRequest, "", "", "ID de usuario inválido.")
		return
	}

	var nextActive bool
	activeRaw := strings.TrimSpace(r.FormValue("active"))
	if activeRaw != "" {
		nextActive, err = strconv.ParseBool(activeRaw)
		if err != nil {
			h.renderAdminPage(w, r, actor, http.StatusBadRequest, "", "", "Valor active inválido.")
			return
		}
	} else {
		existing, getErr := h.adminUsers.GetUser(r.Context(), actor, userID)
		if getErr != nil {
			status, msg := mapAdminUserError(h.logger, r, getErr, "No se pudo obtener el usuario.")
			h.renderAdminPage(w, r, actor, status, "", "", msg)
			return
		}
		nextActive = !existing.Active
	}

	updated, err := h.adminUsers.SetUserActive(r.Context(), actor, userID, nextActive)
	if err != nil {
		status, msg := mapAdminUserError(h.logger, r, err, "No se pudo actualizar el estado del usuario.")
		h.renderAdminPage(w, r, actor, status, "", "", msg)
		return
	}

	stateLabel := "Inactivo"
	if updated.Active {
		stateLabel = "Activo"
	}
	h.renderAdminPage(w, r, actor, http.StatusOK, "", "Estado actualizado ("+stateLabel+"): "+updated.Name, "")
}

func (h *adminUsersHandler) renderAdminPage(w http.ResponseWriter, r *http.Request, actor domain.User, status int, oneTimePass, notice, errMsg string) {
	props := views.AdminUsersPageProps{
		OneTimePassword: oneTimePass,
		Notice:          notice,
		Error:           errMsg,
	}
	if h.adminUsers != nil {
		if users, err := h.adminUsers.ListUsers(r.Context(), actor); err == nil {
			props.Users = users
		} else {
			h.logger.ErrorContext(r.Context(), "list users failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
		}
		if modules, err := h.adminUsers.ListModules(r.Context()); err == nil {
			props.Modules = modules
		}
	}
	renderComponent(w, h.logger, r, status, views.AdminUsersPage(props))
}

func mapAdminUserError(logger *slog.Logger, r *http.Request, err error, fallback string) (int, string) {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return http.StatusForbidden, "Acción no autorizada."
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, "Usuario no encontrado."
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict, "Ya existe un usuario con ese email."
	case errors.Is(err, domain.ErrValidation):
		return http.StatusUnprocessableEntity, "Datos inválidos. Revisá los campos."
	default:
		logger.ErrorContext(r.Context(), "admin user action failed",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		return http.StatusInternalServerError, fallback
	}
}
