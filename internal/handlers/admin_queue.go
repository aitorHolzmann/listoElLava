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

type adminQueueHandler struct {
	logger     *slog.Logger
	adminQueue *service.AdminQueueService
}

func (h *adminQueueHandler) postAddTurn(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminQueue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	userID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("user_id")), 10, 64)
	if err != nil || userID <= 0 {
		http.Error(w, "user_id inválido", http.StatusBadRequest)
		return
	}
	moduleID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("module_id")), 10, 64)
	if err != nil || moduleID <= 0 {
		http.Error(w, "module_id inválido", http.StatusBadRequest)
		return
	}
	kind := domain.MachineKind(strings.TrimSpace(r.FormValue("kind")))
	if kind == "" {
		kind = domain.KindWasher
	}
	includeDryer := parseCheckboxBool(r.FormValue("include_dryer"))

	res, err := h.adminQueue.AddTurn(r.Context(), actor, service.AdminAddTurnInput{
		UserID:       userID,
		ModuleID:     moduleID,
		Kind:         kind,
		IncludeDryer: includeDryer,
	})
	if err != nil {
		writeAdminQueueError(w, h.logger, r, err)
		return
	}

	turnURL := "/turns/" + strconv.FormatInt(res.PrimaryTurn.ID, 10)
	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.ActionFeedbackFragment(views.ActionFeedbackProps{
			Title:   "Turno agregado",
			Notice:  "Turno agregado manualmente.",
			BackURL: turnURL,
		}))
		return
	}
	http.Redirect(w, r, turnURL, http.StatusSeeOther)
}

func (h *adminQueueHandler) postReorderMachine(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminQueue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	machineID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid machine id", http.StatusBadRequest)
		return
	}

	orderedIDs, err := parseOrderedTurnIDs(r)
	if err != nil {
		http.Error(w, "turn_ids inválidos", http.StatusBadRequest)
		return
	}

	if err := h.adminQueue.ReorderQueue(r.Context(), actor, machineID, orderedIDs); err != nil {
		writeAdminQueueError(w, h.logger, r, err)
		return
	}

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.ActionFeedbackFragment(views.ActionFeedbackProps{
			Title:   "Cola reordenada",
			Notice:  "Cola reordenada.",
			BackURL: "/admin",
		}))
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (h *adminQueueHandler) postToggleMachine(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.adminQueue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor, _ := UserFromContext(r.Context())

	machineID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid machine id", http.StatusBadRequest)
		return
	}

	enabledRaw := strings.TrimSpace(r.FormValue("enabled"))
	if enabledRaw == "" {
		http.Error(w, "enabled requerido", http.StatusBadRequest)
		return
	}
	enabled, err := strconv.ParseBool(enabledRaw)
	if err != nil {
		http.Error(w, "enabled inválido", http.StatusBadRequest)
		return
	}

	machine, err := h.adminQueue.ToggleMachine(r.Context(), actor, machineID, enabled)
	if err != nil {
		writeAdminQueueError(w, h.logger, r, err)
		return
	}

	stateLabel := "deshabilitado"
	if machine.Enabled {
		stateLabel = "habilitado"
	}

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.ActionFeedbackFragment(views.ActionFeedbackProps{
			Title:   "Máquina actualizada",
			Notice:  machine.Name + " " + stateLabel + ".",
			BackURL: "/admin",
		}))
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func parseCheckboxBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "on", "yes":
		return true
	default:
		return false
	}
}

func parseOrderedTurnIDs(r *http.Request) ([]int64, error) {
	var rawTokens []string
	for _, key := range []string{"turn_ids", "turn_ids[]", "ordered_turn_ids"} {
		for _, v := range r.Form[key] {
			for _, part := range strings.Split(v, ",") {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" {
					rawTokens = append(rawTokens, trimmed)
				}
			}
		}
	}

	ids := make([]int64, 0, len(rawTokens))
	for _, tok := range rawTokens {
		id, err := strconv.ParseInt(tok, 10, 64)
		if err != nil || id <= 0 {
			return nil, domain.ErrValidation
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func writeAdminQueueError(w http.ResponseWriter, logger *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		http.Error(w, "acción no autorizada", http.StatusForbidden)
	case errors.Is(err, domain.ErrNotFound):
		http.Error(w, "recurso no encontrado", http.StatusNotFound)
	case errors.Is(err, domain.ErrUserInactive):
		http.Error(w, "el usuario está inactivo", http.StatusUnprocessableEntity)
	case errors.Is(err, domain.ErrValidation):
		http.Error(w, "datos inválidos para la cola", http.StatusUnprocessableEntity)
	case errors.Is(err, domain.ErrConflict):
		http.Error(w, "conflicto al actualizar la cola", http.StatusConflict)
	default:
		logger.ErrorContext(r.Context(), "admin queue handler error",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		http.Error(w, "error interno del servidor", http.StatusInternalServerError)
	}
}
