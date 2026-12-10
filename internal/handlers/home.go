package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/aitorHolzmann/listoElLava/internal/views"
)

type homeHandler struct {
	logger        *slog.Logger
	queue         *service.QueueService
	swaps         *service.SwapService
	notifications *service.NotificationService
	sched         domain.Schedule
}

func (h *homeHandler) getHome(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.Home().Render(r.Context(), w); err != nil {
			h.logger.ErrorContext(r.Context(), "render home failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
		return
	}

	moduleSlug := strings.TrimSpace(r.URL.Query().Get("module"))
	if moduleSlug == "" {
		moduleSlug = "modulo-1"
	}
	activeMachine := strings.TrimSpace(r.URL.Query().Get("machine"))
	if activeMachine != "dryer" {
		activeMachine = "washer"
	}

	modQueue, err := h.queue.GetModuleQueue(r.Context(), moduleSlug)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			http.Error(w, "módulo no encontrado", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "get module queue failed",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		http.Error(w, "error interno del servidor", http.StatusInternalServerError)
		return
	}

	var viewerPtr *domain.User
	if viewer, ok := UserFromContext(r.Context()); ok {
		viewerPtr = &viewer
	}

	loc := h.sched.Loc
	if loc == nil {
		loc = time.UTC
	}

	selected := modQueue.Washer
	if activeMachine == "dryer" {
		selected = modQueue.Dryer
	}

	washerByID := make(map[int64]domain.Turn, len(modQueue.Washer.Turns))
	washerTurns := make([]domain.Turn, 0, len(modQueue.Washer.Turns))
	var myUnstartedWasherTurnID int64
	for _, wt := range modQueue.Washer.Turns {
		washerByID[wt.Turn.ID] = wt.Turn
		washerTurns = append(washerTurns, wt.Turn)
		if viewerPtr != nil && viewerPtr.Active && viewerPtr.ModuleID == modQueue.Module.ID &&
			wt.Turn.UserID == viewerPtr.ID &&
			(wt.Turn.Status == domain.StatusWaiting || wt.Turn.Status == domain.StatusReady) {
			myUnstartedWasherTurnID = wt.Turn.ID
		}
	}

	nextStart := h.sched.EstimateNextWasherStart(modQueue.Now, modQueue.ServiceDate, washerTurns)
	cycleMins := modQueue.Washer.Machine.CycleDurationMinutes
	if cycleMins <= 0 {
		cycleMins = 45
	}
	nextEnd := nextStart.Add(time.Duration(cycleMins) * time.Minute)
	nextWasherWindow := fmt.Sprintf("%s – %s", nextStart.In(loc).Format("15:04"), nextEnd.In(loc).Format("15:04"))

	var adminPhones map[int64]string
	var pendingSwapItems []views.PendingSwapViewItem
	var unreadCount int64

	if viewerPtr != nil {
		if viewerPtr.IsAdmin() {
			phones, phoneErr := h.queue.GetModuleTurnPhonesForAdmin(r.Context(), *viewerPtr, modQueue.Module.ID)
			if phoneErr != nil {
				h.logger.ErrorContext(r.Context(), "get admin module phones failed",
					slog.String("request_id", RequestIDFromContext(r.Context())),
					slog.String("error", phoneErr.Error()),
				)
			} else {
				adminPhones = phones
			}
		}
		if h.swaps != nil {
			swaps, swapErr := h.swaps.ListPendingSwapsForUser(r.Context(), viewerPtr.ID)
			if swapErr != nil {
				h.logger.ErrorContext(r.Context(), "list pending swaps for home failed",
					slog.String("request_id", RequestIDFromContext(r.Context())),
					slog.String("error", swapErr.Error()),
				)
			} else {
				pendingSwapItems = make([]views.PendingSwapViewItem, 0, len(swaps))
				for _, sw := range swaps {
					pendingSwapItems = append(pendingSwapItems, views.PendingSwapViewItem{
						ID:                   sw.ID,
						RequesterPublicLabel: sw.RequesterPublicLabel,
						TargetPublicLabel:    sw.TargetPublicLabel,
						ModuleName:           sw.ModuleName,
						MachineName:          sw.MachineName,
						IsIncoming:           sw.IsIncoming,
						IsOutgoing:           sw.IsOutgoing,
					})
				}
			}
		}
		unreadCount = unreadCountFor(r.Context(), h.logger, r, h.notifications, viewerPtr)
	}

	items := make([]views.QueueTurnItem, 0, len(selected.Turns))
	for i, qt := range selected.Turns {
		timerLabel, timerSinceISO, timerElapsed := formatTimerDisplay(qt.TimerKind, qt.TimerSince, qt.Turn.TimerDuration(modQueue.Now))
		estWindow := fmt.Sprintf("%s – %s", qt.EstimatedStart.In(loc).Format("15:04"), qt.EstimatedEnd.In(loc).Format("15:04"))

		var canStart, canTakeOver, canRelease, canCancel, canNudge, canRequestSwap bool
		if viewerPtr != nil && viewerPtr.Active {
			isDisabledDryerForResident := selected.Machine.Kind == domain.KindDryer && !selected.Machine.Enabled && !viewerPtr.IsAdmin()
			if !isDisabledDryerForResident {
				canStart = viewerPtr.ID == qt.Turn.UserID && qt.Turn.CanResidentStart(modQueue.Now, selected.Machine, h.sched) == nil
				if i == 0 && qt.Turn.Status == domain.StatusRunning && len(selected.Turns) > 1 && viewerPtr.ID == selected.Turns[1].Turn.UserID {
					linkedWasher := resolveLinkedWasher(selected.Turns[1], washerByID)
					canTakeOver = qt.Turn.CanTakeOver(modQueue.Now, selected.Turns[1].Turn, selected.Machine, linkedWasher, h.sched) == nil
					canNudge = qt.Turn.IsOvertime(modQueue.Now) && (selected.Machine.Kind != domain.KindDryer || selected.Machine.Enabled)
				}
				canRelease = qt.Turn.Status == domain.StatusRunning &&
					(viewerPtr.IsAdmin() || (viewerPtr.ID == qt.Turn.UserID && (selected.Machine.Kind != domain.KindDryer || selected.Machine.Enabled)))
				canCancel = qt.Turn.IsActive() &&
					(viewerPtr.IsAdmin() || (viewerPtr.ID == qt.Turn.UserID && qt.Turn.CanResidentCancel(selected.Machine) == nil))
			}
			canRequestSwap = selected.Machine.Kind == domain.KindWasher &&
				myUnstartedWasherTurnID > 0 &&
				myUnstartedWasherTurnID != qt.Turn.ID &&
				qt.Turn.UserID != viewerPtr.ID &&
				(qt.Turn.Status == domain.StatusWaiting || qt.Turn.Status == domain.StatusReady)
		}

		var adminWA string
		if viewerPtr != nil && viewerPtr.IsAdmin() && adminPhones != nil {
			if phone := adminPhones[qt.Turn.ID]; phone != "" {
				adminWA = notify.BuildWhatsAppURL(phone, "")
			}
		}

		items = append(items, views.QueueTurnItem{
			TurnID:               qt.Turn.ID,
			QueuePosition:        qt.Turn.QueuePosition,
			PublicLabel:          qt.PublicLabel,
			Status:               string(qt.Turn.Status),
			EstimatedWindow:      estWindow,
			TimerLabel:           timerLabel,
			TimerKind:            string(qt.TimerKind),
			TimerSinceISO:        timerSinceISO,
			TimerElapsedText:     timerElapsed,
			CycleDurationMinutes: qt.Turn.CycleDurationMinutes,
			CanStart:             canStart,
			CanTakeOver:          canTakeOver,
			CanRelease:           canRelease,
			CanCancel:            canCancel,
			CanNudge:             canNudge,
			CanRequestSwap:       canRequestSwap,
			AdminWhatsAppURL:     adminWA,
		})
	}

	var currentTurn *views.QueueTurnItem
	waitingTurns := items
	if len(items) > 0 && (items[0].Status == string(domain.StatusRunning) || items[0].Status == string(domain.StatusReady)) {
		c := items[0]
		currentTurn = &c
		waitingTurns = items[1:]
	}

	canJoinModule := viewerPtr != nil && viewerPtr.Active && viewerPtr.ModuleID == modQueue.Module.ID

	joinReason := ""
	if canJoinModule && h.queue != nil {
		if err := h.queue.JoinEligibility(r.Context(), *viewerPtr, modQueue.Module.Slug); err != nil {
			switch {
			case errors.Is(err, domain.ErrWeeklyQuotaExceeded):
				joinReason = "Ya usaste tu turno semanal de lavarropas."
			case errors.Is(err, domain.ErrAlreadyQueuedOnMachine):
				joinReason = "Ya tenés un turno activo en el lavarropas."
			}
		}
	}

	panel := views.QueuePanelProps{
		ModuleSlug:              modQueue.Module.Slug,
		ModuleName:              modQueue.Module.Name,
		ActiveMachine:           activeMachine,
		MachineName:             selected.Machine.Name,
		MachineEnabled:          selected.Machine.Enabled,
		NextWasherWindow:        nextWasherWindow,
		CanJoinModule:           canJoinModule,
		JoinReason:              joinReason,
		MyUnstartedWasherTurnID: myUnstartedWasherTurnID,
		Viewer:                  viewerPtr,
		CurrentTurn:             currentTurn,
		WaitingTurns:            waitingTurns,
		PendingSwaps:            pendingSwapItems,
	}

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.QueuePanelFragment(panel))
		return
	}
	renderComponent(w, h.logger, r, http.StatusOK, views.HomeQueuePage(views.HomeQueuePageProps{
		Panel:       panel,
		Viewer:      viewerPtr,
		UnreadCount: unreadCount,
	}))
}

func resolveLinkedWasher(dryerItem service.QueueTurnView, washerByID map[int64]domain.Turn) *domain.Turn {
	if dryerItem.Turn.LinkedTurnID == nil {
		return nil
	}
	if lw, ok := washerByID[*dryerItem.Turn.LinkedTurnID]; ok {
		copyLW := lw
		return &copyLW
	}
	if dryerItem.LinkedWasherStatus != nil {
		return &domain.Turn{Status: *dryerItem.LinkedWasherStatus}
	}
	return nil
}

func formatTimerDisplay(kind domain.TimerKind, since *time.Time, dur time.Duration) (label, sinceISO, elapsedText string) {
	switch kind {
	case domain.TimerWaitingStart:
		label = "Esperando Start"
	case domain.TimerElapsed:
		label = "Tiempo transcurrido"
	case domain.TimerOvertime:
		label = "Tiempo desde que terminó"
	default:
		return "", "", ""
	}
	if since != nil {
		sinceISO = since.UTC().Format(time.RFC3339)
		elapsedText = formatDurationMMSS(dur)
	}
	return label, sinceISO, elapsedText
}
