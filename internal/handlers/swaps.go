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

type swapsHandler struct {
	logger *slog.Logger
	swaps  *service.SwapService
}

func (h *swapsHandler) postRequestSwap(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.swaps == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	reqTurnID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("requester_turn_id")), 10, 64)
	if err != nil || reqTurnID <= 0 {
		http.Error(w, "invalid requester_turn_id", http.StatusBadRequest)
		return
	}
	tgtTurnID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("target_turn_id")), 10, 64)
	if err != nil || tgtTurnID <= 0 {
		http.Error(w, "invalid target_turn_id", http.StatusBadRequest)
		return
	}

	user, _ := UserFromContext(r.Context())
	res, err := h.swaps.RequestSwap(r.Context(), user, reqTurnID, tgtTurnID)
	if err != nil {
		writeSwapError(w, h.logger, r, err)
		return
	}

	renderActionFeedback(w, h.logger, r, views.ActionFeedbackProps{
		Title:    "Intercambio solicitado",
		Notice:   "Solicitud de intercambio enviada.",
		BackURL:  "/turns/" + strconv.FormatInt(res.RequesterTurn.ID, 10),
		WhatsApp: res.WhatsApp,
	})
}

func (h *swapsHandler) postAcceptSwap(w http.ResponseWriter, r *http.Request) {
	if h.swaps == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	swapID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid swap id", http.StatusBadRequest)
		return
	}

	user, _ := UserFromContext(r.Context())
	res, err := h.swaps.AcceptSwap(r.Context(), user, swapID)
	if err != nil {
		writeSwapError(w, h.logger, r, err)
		return
	}

	renderActionFeedback(w, h.logger, r, views.ActionFeedbackProps{
		Title:    "Intercambio aceptado",
		Notice:   "Intercambio aceptado.",
		BackURL:  "/turns/" + strconv.FormatInt(res.TargetTurn.ID, 10),
		WhatsApp: res.WhatsApp,
	})
}

func (h *swapsHandler) postRejectSwap(w http.ResponseWriter, r *http.Request) {
	if h.swaps == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	swapID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid swap id", http.StatusBadRequest)
		return
	}

	user, _ := UserFromContext(r.Context())
	res, err := h.swaps.RejectSwap(r.Context(), user, swapID)
	if err != nil {
		writeSwapError(w, h.logger, r, err)
		return
	}

	renderActionFeedback(w, h.logger, r, views.ActionFeedbackProps{
		Title:    "Intercambio rechazado",
		Notice:   "Intercambio rechazado.",
		BackURL:  "/notifications",
		WhatsApp: res.WhatsApp,
	})
}

func (h *swapsHandler) postCancelSwap(w http.ResponseWriter, r *http.Request) {
	if h.swaps == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	swapID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid swap id", http.StatusBadRequest)
		return
	}

	user, _ := UserFromContext(r.Context())
	if err := h.swaps.CancelSwap(r.Context(), user, swapID); err != nil {
		writeSwapError(w, h.logger, r, err)
		return
	}

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.ActionFeedbackFragment(views.ActionFeedbackProps{
			Title:   "Solicitud cancelada",
			Notice:  "Solicitud de intercambio cancelada.",
			BackURL: "/notifications",
		}))
		return
	}
	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

func renderActionFeedback(w http.ResponseWriter, logger *slog.Logger, r *http.Request, props views.ActionFeedbackProps) {
	if isHTMX(r) {
		renderComponent(w, logger, r, http.StatusOK, views.ActionFeedbackFragment(props))
		return
	}
	renderComponent(w, logger, r, http.StatusOK, views.ActionFeedbackPage(props))
}

func writeSwapError(w http.ResponseWriter, logger *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		http.Error(w, "intercambio o turno no encontrado", http.StatusNotFound)
	case errors.Is(err, domain.ErrForbidden):
		http.Error(w, "acción no permitida", http.StatusForbidden)
	case errors.Is(err, domain.ErrUserInactive):
		http.Error(w, "tu cuenta está inactiva", http.StatusForbidden)
	case errors.Is(err, domain.ErrSwapNotEligible):
		http.Error(w, "los turnos no son elegibles para intercambio", http.StatusUnprocessableEntity)
	case errors.Is(err, domain.ErrInvalidTransition), errors.Is(err, domain.ErrConflict):
		http.Error(w, "la solicitud ya no está pendiente o existe otra activa", http.StatusConflict)
	case errors.Is(err, domain.ErrValidation):
		http.Error(w, "datos inválidos", http.StatusBadRequest)
	default:
		logger.ErrorContext(r.Context(), "swap handler error",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		http.Error(w, "error interno del servidor", http.StatusInternalServerError)
	}
}
