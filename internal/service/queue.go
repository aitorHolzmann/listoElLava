package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
)

type QueueService struct {
	store    *db.Store
	sched    domain.Schedule
	clock    func() time.Time
	notifier notify.Notifier
}

func NewQueueService(store *db.Store, sched domain.Schedule, clock func() time.Time) *QueueService {
	if clock == nil {
		clock = time.Now
	}
	if sched.Loc == nil {
		sched = domain.NewSchedule(time.UTC)
	}
	return &QueueService{
		store:    store,
		sched:    sched,
		clock:    clock,
		notifier: notify.NewInAppNotifier(store, clock),
	}
}

func (s *QueueService) SetNotifier(n notify.Notifier) {
	if n == nil {
		s.notifier = notify.NewInAppNotifier(s.store, s.clock)
		return
	}
	s.notifier = n
}

type TurnWithUser struct {
	Turn        domain.Turn
	User        domain.User
	PublicLabel string
}

type BookResult struct {
	WasherTurn domain.Turn
	DryerTurn  domain.Turn
	Module     domain.Module
	Washer     domain.Machine
	Dryer      domain.Machine
}

type StartResult struct {
	StartedTurn   domain.Turn
	TakenOverTurn *domain.Turn
	Machine       domain.Machine
	Module        domain.Module
}

type ReleaseResult struct {
	ReleasedTurn domain.Turn
	NextTurn     *TurnWithUser
	Machine      domain.Machine
	Module       domain.Module
	WhatsApp     *notify.WhatsAppPrompt
}

type CancelResult struct {
	CancelledTurn     domain.Turn
	CascadedDryerTurn *domain.Turn
	ShiftedTurns      []TurnWithUser
	Machine           domain.Machine
	Module            domain.Module
	WhatsApp          *notify.WhatsAppPrompt
}

type NudgeResult struct {
	Turn         domain.Turn
	NextTurn     domain.Turn
	Machine      domain.Machine
	Module       domain.Module
	OvertimeMins int
	WhatsApp     notify.WhatsAppPrompt
}

type QueueTurnView struct {
	Turn               domain.Turn
	PublicLabel        string
	EstimatedStart     time.Time
	EstimatedEnd       time.Time
	TimerKind          domain.TimerKind
	TimerSince         *time.Time
	IsOvertime         bool
	LinkedWasherStatus *domain.TurnStatus
}

type MachineQueueView struct {
	Machine domain.Machine
	Turns   []QueueTurnView
}

type ModuleQueueView struct {
	Module      domain.Module
	Now         time.Time
	ServiceDate time.Time
	Washer      MachineQueueView
	Dryer       MachineQueueView
}

type TurnActions struct {
	CanStart    bool
	CanTakeOver bool
	CanRelease  bool
	CanCancel   bool
	CanNudge    bool
}

type TurnDetailView struct {
	Turn                       domain.Turn
	Machine                    domain.Machine
	Module                     domain.Module
	OwnerPublicLabel           string
	Now                        time.Time
	EstimatedStart             *time.Time
	EstimatedEnd               *time.Time
	TimerKind                  domain.TimerKind
	TimerDuration              time.Duration
	TimerSince                 *time.Time
	IsOvertime                 bool
	LinkedDryerTurn            *domain.Turn
	LinkedWasherTurn           *domain.Turn
	PrevActiveTurn             *domain.Turn
	NextActiveTurn             *domain.Turn
	NextActiveLinkedWasherTurn *domain.Turn
}

func (v TurnDetailView) ActionsFor(viewer *domain.User, sched domain.Schedule) TurnActions {
	if viewer == nil || !viewer.Active {
		return TurnActions{}
	}
	canStart := viewer.ID == v.Turn.UserID && v.Turn.CanResidentStart(v.Now, v.Machine, sched) == nil

	var canTakeOver bool
	if v.Turn.Status == domain.StatusWaiting && v.PrevActiveTurn != nil && viewer.ID == v.Turn.UserID {
		canTakeOver = v.PrevActiveTurn.CanTakeOver(v.Now, v.Turn, v.Machine, v.LinkedWasherTurn, sched) == nil
	} else if v.Turn.Status == domain.StatusRunning && v.NextActiveTurn != nil && viewer.ID == v.NextActiveTurn.UserID {
		canTakeOver = v.Turn.CanTakeOver(v.Now, *v.NextActiveTurn, v.Machine, v.NextActiveLinkedWasherTurn, sched) == nil
	}

	canRelease := v.Turn.Status == domain.StatusRunning &&
		(viewer.IsAdmin() || (viewer.ID == v.Turn.UserID && (v.Machine.Kind != domain.KindDryer || v.Machine.Enabled)))

	canCancel := v.Turn.IsActive() &&
		(viewer.IsAdmin() || (viewer.ID == v.Turn.UserID && v.Turn.CanResidentCancel(v.Machine) == nil))

	canNudge := v.Turn.Status == domain.StatusRunning &&
		v.Turn.IsOvertime(v.Now) &&
		v.NextActiveTurn != nil &&
		viewer.ID == v.NextActiveTurn.UserID

	return TurnActions{
		CanStart:    canStart,
		CanTakeOver: canTakeOver,
		CanRelease:  canRelease,
		CanCancel:   canCancel,
		CanNudge:    canNudge,
	}
}

// RunDailyReset expires all active turns from prior operating dates using the 06:00 schedule.
func (s *QueueService) RunDailyReset(ctx context.Context) (int, error) {
	now := s.clock()
	var expiredCount int
	err := s.store.InTx(ctx, func(q *db.Queries) error {
		n, err := s.expirePriorDaysInTx(ctx, q, now)
		if err != nil {
			return err
		}
		expiredCount = n
		return nil
	})
	if err != nil {
		return 0, err
	}
	return expiredCount, nil
}

func (s *QueueService) BookWasher(ctx context.Context, actor domain.User, moduleSlug string) (BookResult, error) {
	if actor.ID <= 0 {
		return BookResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return BookResult{}, domain.ErrUserInactive
	}

	now := s.clock()
	var res BookResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		modRow, err := q.GetModuleBySlug(ctx, moduleSlug)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get module: %w", err)
		}

		washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}

		if _, err := s.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}

		washerRow, dryerRow, err = loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}

		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		dbUser, err := q.GetUserByID(ctx, actor.ID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get user: %w", err)
		}

		washerTurnsDB, err := q.ListActiveTurnsByMachine(ctx, washerRow.ID)
		if err != nil {
			return fmt.Errorf("list active washer turns: %w", err)
		}

		serviceDate := s.sched.ActiveServiceDate(now)
		mon, fri := s.sched.WeekBounds(now)

		weeklyCount, err := q.CountWeeklyWasherTurns(ctx, db.CountWeeklyWasherTurnsParams{
			UserID:    dbUser.ID,
			StartDate: dateParam(mon),
			EndDate:   dateParam(fri),
		})
		if err != nil {
			return fmt.Errorf("count weekly washer turns: %w", err)
		}

		hasActive, err := q.HasActiveTurnOnMachine(ctx, db.HasActiveTurnOnMachineParams{
			MachineID: washerRow.ID,
			UserID:    dbUser.ID,
		})
		if err != nil {
			return fmt.Errorf("check active turn on washer: %w", err)
		}

		domUser := dbUserToDomain(dbUser)
		domWasher := dbMachineToDomain(washerRow)
		domDryer := dbMachineToDomain(dryerRow)

		if err := domain.CanResidentBook(domain.BookingCheck{
			Now:               now,
			ServiceDate:       serviceDate,
			Schedule:          s.sched,
			User:              domUser,
			Washer:            domWasher,
			WeeklyWashCount:   int(weeklyCount),
			HasActiveOnWasher: hasActive,
			ActiveWasherQueue: s.dbTurnsToDomain(washerTurnsDB),
		}); err != nil {
			return err
		}

		maxWasherPos, err := q.MaxActiveQueuePosition(ctx, washerRow.ID)
		if err != nil {
			return fmt.Errorf("max washer queue pos: %w", err)
		}
		maxDryerPos, err := q.MaxActiveQueuePosition(ctx, dryerRow.ID)
		if err != nil {
			return fmt.Errorf("max dryer queue pos: %w", err)
		}

		nowUTC := now.UTC()
		sdParam := dateParam(serviceDate)

		washerTurnRow, err := q.CreateTurn(ctx, db.CreateTurnParams{
			MachineID:            washerRow.ID,
			UserID:               dbUser.ID,
			LinkedTurnID:         nil,
			ServiceDate:          sdParam,
			QueuePosition:        maxWasherPos + 1,
			Status:               string(domain.StatusWaiting),
			CycleDurationMinutes: washerRow.CycleDurationMinutes,
			BypassWeeklyLimit:    false,
			CreatedByUserID:      dbUser.ID,
			RequestedAt:          nowUTC,
		})
		if err != nil {
			if db.IsUniqueViolation(err, "turns_one_active_resident_per_machine_uq") {
				return domain.ErrAlreadyQueuedOnMachine
			}
			return fmt.Errorf("create washer turn: %w", err)
		}

		dryerTurnRow, err := q.CreateTurn(ctx, db.CreateTurnParams{
			MachineID:            dryerRow.ID,
			UserID:               dbUser.ID,
			LinkedTurnID:         &washerTurnRow.ID,
			ServiceDate:          sdParam,
			QueuePosition:        maxDryerPos + 1,
			Status:               string(domain.StatusWaiting),
			CycleDurationMinutes: dryerRow.CycleDurationMinutes,
			BypassWeeklyLimit:    false,
			CreatedByUserID:      dbUser.ID,
			RequestedAt:          nowUTC,
		})
		if err != nil {
			if db.IsUniqueViolation(err, "turns_one_active_resident_per_machine_uq") {
				return domain.ErrAlreadyQueuedOnMachine
			}
			return fmt.Errorf("create linked dryer turn: %w", err)
		}

		if err := insertTurnEvent(ctx, q, &washerTurnRow.ID, washerRow.ID, &dbUser.ID, domain.EventTurnCreated, map[string]any{
			"kind":           "washer",
			"linked_dryer":   dryerTurnRow.ID,
			"queue_position": washerTurnRow.QueuePosition,
		}, nowUTC); err != nil {
			return err
		}
		if err := insertTurnEvent(ctx, q, &dryerTurnRow.ID, dryerRow.ID, &dbUser.ID, domain.EventTurnCreated, map[string]any{
			"kind":           "dryer",
			"linked_washer":  washerTurnRow.ID,
			"queue_position": dryerTurnRow.QueuePosition,
		}, nowUTC); err != nil {
			return err
		}

		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		washerFinal, err := q.GetTurnByID(ctx, washerTurnRow.ID)
		if err != nil {
			return fmt.Errorf("reload washer turn: %w", err)
		}
		dryerFinal, err := q.GetTurnByID(ctx, dryerTurnRow.ID)
		if err != nil {
			return fmt.Errorf("reload dryer turn: %w", err)
		}

		res = BookResult{
			WasherTurn: s.dbTurnToDomain(washerFinal),
			DryerTurn:  s.dbTurnToDomain(dryerFinal),
			Module:     dbModuleToDomain(modRow),
			Washer:     domWasher,
			Dryer:      domDryer,
		}
		return nil
	})
	if err != nil {
		return BookResult{}, err
	}
	return res, nil
}

func (s *QueueService) StartTurn(ctx context.Context, actor domain.User, turnID int64) (StartResult, error) {
	if actor.ID <= 0 {
		return StartResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return StartResult{}, domain.ErrUserInactive
	}

	now := s.clock()
	var res StartResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		tc, err := s.loadLockedTurnContextInTx(ctx, q, now, actor.ID, turnID)
		if err != nil {
			return err
		}
		dbUser := tc.actor
		targetTurnRow := tc.turn
		targetMachineRow := tc.machine
		modRow := tc.module
		domMachine := dbMachineToDomain(targetMachineRow)
		domTarget := s.dbTurnToDomain(targetTurnRow)

		if !domTarget.IsActive() {
			return domain.ErrInvalidTransition
		}

		activeRows, err := q.ListActiveTurnsByMachine(ctx, targetMachineRow.ID)
		if err != nil {
			return fmt.Errorf("list active turns: %w", err)
		}

		nowUTC := now.UTC()

		// Path 1: Normal start (ready -> running) by turn owner.
		if domTarget.Status == domain.StatusReady {
			if domTarget.UserID != dbUser.ID {
				return domain.ErrForbidden
			}
			if err := domTarget.CanResidentStart(now, domMachine, s.sched); err != nil {
				return err
			}
			rows, err := q.StartTurn(ctx, db.StartTurnParams{
				ID:        domTarget.ID,
				StartedAt: &nowUTC,
			})
			if err != nil {
				if db.IsUniqueViolation(err, "turns_one_running_per_machine_uq") {
					return domain.ErrConflict
				}
				return fmt.Errorf("start turn: %w", err)
			}
			if rows == 0 {
				return domain.ErrConflict
			}
			if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
				TurnID:     domTarget.ID,
				ResolvedAt: &nowUTC,
			}); err != nil {
				return fmt.Errorf("cancel swaps on start: %w", err)
			}
			if err := insertTurnEvent(ctx, q, &domTarget.ID, targetMachineRow.ID, &dbUser.ID, domain.EventTurnStarted, map[string]any{}, nowUTC); err != nil {
				return err
			}
			if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
				return err
			}
			startedRow, err := q.GetTurnByID(ctx, domTarget.ID)
			if err != nil {
				return fmt.Errorf("reload started turn: %w", err)
			}
			res = StartResult{
				StartedTurn: s.dbTurnToDomain(startedRow),
				Machine:     domMachine,
				Module:      dbModuleToDomain(modRow),
			}
			return nil
		}

		// Path 2: Overtime takeover OR pre-open error.
		var currentRow, nextRow db.Turn
		switch domTarget.Status {
		case domain.StatusWaiting:
			if domTarget.UserID != dbUser.ID {
				return domain.ErrForbidden
			}
			if len(activeRows) > 0 && activeRows[0].ID == domTarget.ID {
				if !domMachine.Enabled {
					return domain.ErrMachineDisabled
				}
				if !s.sched.IsMachineOpen(now, domTarget.ServiceDate) {
					return domain.ErrMachineNotOpenYet
				}
				return domain.ErrInvalidTransition
			}
			if len(activeRows) < 2 || activeRows[1].ID != domTarget.ID || activeRows[0].Status != string(domain.StatusRunning) {
				return domain.ErrInvalidTransition
			}
			currentRow = activeRows[0]
			nextRow = activeRows[1]
		case domain.StatusRunning:
			if len(activeRows) == 0 || activeRows[0].ID != domTarget.ID {
				return domain.ErrInvalidTransition
			}
			if domTarget.UserID == dbUser.ID {
				return domain.ErrInvalidTransition
			}
			if len(activeRows) < 2 || activeRows[1].UserID != dbUser.ID {
				return domain.ErrForbidden
			}
			currentRow = activeRows[0]
			nextRow = activeRows[1]
		default:
			return domain.ErrInvalidTransition
		}

		domCurrent := s.dbTurnToDomain(currentRow)
		domNext := s.dbTurnToDomain(nextRow)
		var nextLinkedWasher *domain.Turn
		if domMachine.Kind == domain.KindDryer && domNext.LinkedTurnID != nil {
			lwRow, err := q.GetTurnByID(ctx, *domNext.LinkedTurnID)
			if err != nil && !db.IsNotFound(err) {
				return fmt.Errorf("get next linked washer: %w", err)
			}
			if err == nil {
				lw := s.dbTurnToDomain(lwRow)
				nextLinkedWasher = &lw
			}
		}
		if err := domCurrent.CanTakeOver(now, domNext, domMachine, nextLinkedWasher, s.sched); err != nil {
			return err
		}

		closeReason := string(domain.CloseTakenOverByNext)
		completedRows, err := q.CompleteTurn(ctx, db.CompleteTurnParams{
			ID:             domCurrent.ID,
			FinishedAt:     &nowUTC,
			ClosedByUserID: &dbUser.ID,
			CloseReason:    &closeReason,
		})
		if err != nil {
			return fmt.Errorf("complete overtime turn on takeover: %w", err)
		}
		if completedRows == 0 {
			return domain.ErrConflict
		}
		if err := insertTurnEvent(ctx, q, &domCurrent.ID, targetMachineRow.ID, &dbUser.ID, domain.EventTurnTakenOver, map[string]any{
			"taken_over_by_turn_id": domNext.ID,
		}, nowUTC); err != nil {
			return err
		}

		startedRows, err := q.StartTurn(ctx, db.StartTurnParams{
			ID:        domNext.ID,
			StartedAt: &nowUTC,
		})
		if err != nil {
			if db.IsUniqueViolation(err, "turns_one_running_per_machine_uq") {
				return domain.ErrConflict
			}
			return fmt.Errorf("start next turn on takeover: %w", err)
		}
		if startedRows == 0 {
			return domain.ErrConflict
		}
		if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
			TurnID:     domNext.ID,
			ResolvedAt: &nowUTC,
		}); err != nil {
			return fmt.Errorf("cancel swaps on takeover start: %w", err)
		}
		if err := insertTurnEvent(ctx, q, &domNext.ID, targetMachineRow.ID, &dbUser.ID, domain.EventTurnStarted, map[string]any{
			"takeover_of_turn_id": domCurrent.ID,
		}, nowUTC); err != nil {
			return err
		}

		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		takenOverFinal, err := q.GetTurnByID(ctx, domCurrent.ID)
		if err != nil {
			return fmt.Errorf("reload taken over turn: %w", err)
		}
		startedFinal, err := q.GetTurnByID(ctx, domNext.ID)
		if err != nil {
			return fmt.Errorf("reload started takeover turn: %w", err)
		}
		domTakenOver := s.dbTurnToDomain(takenOverFinal)
		res = StartResult{
			StartedTurn:   s.dbTurnToDomain(startedFinal),
			TakenOverTurn: &domTakenOver,
			Machine:       domMachine,
			Module:        dbModuleToDomain(modRow),
		}
		return nil
	})
	if err != nil {
		return StartResult{}, err
	}
	return res, nil
}

func (s *QueueService) ReleaseTurn(ctx context.Context, actor domain.User, turnID int64) (ReleaseResult, error) {
	if actor.ID <= 0 {
		return ReleaseResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return ReleaseResult{}, domain.ErrUserInactive
	}

	now := s.clock()
	var res ReleaseResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		tc, err := s.loadLockedTurnContextInTx(ctx, q, now, actor.ID, turnID)
		if err != nil {
			return err
		}
		dbUser := tc.actor
		turnRow := tc.turn
		machineRow := tc.machine
		modRow := tc.module

		domActor := dbUserToDomain(dbUser)
		isOwner := turnRow.UserID == domActor.ID
		if !isOwner && !domActor.IsAdmin() {
			return domain.ErrForbidden
		}
		if !domActor.IsAdmin() && machineRow.Kind == string(domain.KindDryer) && !machineRow.Enabled {
			return domain.ErrMachineDisabled
		}
		if turnRow.Status != string(domain.StatusRunning) {
			return domain.ErrInvalidTransition
		}

		closeReason := string(domain.CloseOwnerReleased)
		if !isOwner && domActor.IsAdmin() {
			closeReason = string(domain.CloseAdminCompleted)
		}

		nowUTC := now.UTC()
		rows, err := q.CompleteTurn(ctx, db.CompleteTurnParams{
			ID:             turnRow.ID,
			FinishedAt:     &nowUTC,
			ClosedByUserID: &domActor.ID,
			CloseReason:    &closeReason,
		})
		if err != nil {
			return fmt.Errorf("complete turn on release: %w", err)
		}
		if rows == 0 {
			return domain.ErrConflict
		}
		if err := insertTurnEvent(ctx, q, &turnRow.ID, machineRow.ID, &domActor.ID, domain.EventTurnReleased, map[string]any{
			"close_reason": closeReason,
		}, nowUTC); err != nil {
			return err
		}

		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		releasedFinal, err := q.GetTurnByID(ctx, turnRow.ID)
		if err != nil {
			return fmt.Errorf("reload released turn: %w", err)
		}

		var nextTurn *TurnWithUser
		var waPrompt *notify.WhatsAppPrompt
		activeAfter, err := q.ListActiveTurnsByMachine(ctx, machineRow.ID)
		if err != nil {
			return fmt.Errorf("list active after release: %w", err)
		}
		if len(activeAfter) > 0 {
			nextOwner, err := q.GetUserByID(ctx, activeAfter[0].UserID)
			if err != nil {
				return fmt.Errorf("get next owner: %w", err)
			}
			domNextOwner := dbUserToDomain(nextOwner)
			nextTurnDomain := s.dbTurnToDomain(activeAfter[0])
			label := domain.FormatPublicLabel(domNextOwner.Name, domNextOwner.Room)
			nextTurn = &TurnWithUser{
				Turn:        nextTurnDomain,
				User:        domNextOwner,
				PublicLabel: label,
			}

			msg := notify.ReleaseMessage(machineRow.Name, modRow.Name)
			if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
				UserID:     domNextOwner.ID,
				TurnID:     &nextTurnDomain.ID,
				Kind:       "turn_released",
				Message:    msg,
				OccurredAt: nowUTC,
			}); err != nil {
				return err
			}
			wp := notify.BuildWhatsAppPrompt(label, domNextOwner.Phone, msg)
			waPrompt = &wp
		}

		res = ReleaseResult{
			ReleasedTurn: s.dbTurnToDomain(releasedFinal),
			NextTurn:     nextTurn,
			Machine:      dbMachineToDomain(machineRow),
			Module:       dbModuleToDomain(modRow),
			WhatsApp:     waPrompt,
		}
		return nil
	})
	if err != nil {
		return ReleaseResult{}, err
	}
	return res, nil
}

func (s *QueueService) CancelTurn(ctx context.Context, actor domain.User, turnID int64) (CancelResult, error) {
	if actor.ID <= 0 {
		return CancelResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return CancelResult{}, domain.ErrUserInactive
	}

	now := s.clock()
	var res CancelResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		tc, err := s.loadLockedTurnContextInTx(ctx, q, now, actor.ID, turnID)
		if err != nil {
			return err
		}
		dbUser := tc.actor
		turnRow := tc.turn
		machineRow := tc.machine
		modRow := tc.module

		domActor := dbUserToDomain(dbUser)
		domMachine := dbMachineToDomain(machineRow)
		domTurn := s.dbTurnToDomain(turnRow)

		if !domTurn.IsActive() {
			return domain.ErrInvalidTransition
		}

		var closeReason string
		if domActor.IsAdmin() {
			if domTurn.UserID == domActor.ID && domTurn.Status != domain.StatusRunning {
				closeReason = string(domain.CloseOwnerCancelled)
			} else {
				closeReason = string(domain.CloseAdminCancelled)
			}
		} else {
			if domTurn.UserID != domActor.ID {
				return domain.ErrForbidden
			}
			if err := domTurn.CanResidentCancel(domMachine); err != nil {
				return err
			}
			closeReason = string(domain.CloseOwnerCancelled)
		}

		activeBefore, err := q.ListActiveTurnsByMachine(ctx, machineRow.ID)
		if err != nil {
			return fmt.Errorf("list active turns before cancel: %w", err)
		}
		var shifted []TurnWithUser
		foundTarget := false
		for _, row := range activeBefore {
			if row.ID == turnRow.ID {
				foundTarget = true
				continue
			}
			if foundTarget {
				ownerRow, err := q.GetUserByID(ctx, row.UserID)
				if err != nil {
					return fmt.Errorf("get shifted turn owner: %w", err)
				}
				domOwner := dbUserToDomain(ownerRow)
				shifted = append(shifted, TurnWithUser{
					Turn:        s.dbTurnToDomain(row),
					User:        domOwner,
					PublicLabel: domain.FormatPublicLabel(domOwner.Name, domOwner.Room),
				})
			}
		}

		nowUTC := now.UTC()
		rows, err := q.CancelTurn(ctx, db.CancelTurnParams{
			ID:             turnRow.ID,
			CancelledAt:    &nowUTC,
			ClosedByUserID: &domActor.ID,
			CloseReason:    &closeReason,
		})
		if err != nil {
			return fmt.Errorf("cancel turn: %w", err)
		}
		if rows == 0 {
			return domain.ErrConflict
		}
		if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
			TurnID:     turnRow.ID,
			ResolvedAt: &nowUTC,
		}); err != nil {
			return fmt.Errorf("cancel swaps on turn cancel: %w", err)
		}
		if err := insertTurnEvent(ctx, q, &turnRow.ID, machineRow.ID, &domActor.ID, domain.EventTurnCancelled, map[string]any{
			"close_reason": closeReason,
		}, nowUTC); err != nil {
			return err
		}

		var cascadedDryerID *int64
		if machineRow.Kind == string(domain.KindWasher) {
			linkedDryer, err := q.GetTurnByLinkedTurnID(ctx, &turnRow.ID)
			if err != nil && !db.IsNotFound(err) {
				return fmt.Errorf("lookup linked dryer turn: %w", err)
			}
			if err == nil && (linkedDryer.Status == string(domain.StatusWaiting) || linkedDryer.Status == string(domain.StatusReady)) {
				cascadeReason := string(domain.CloseCascadeFromWasher)
				cRows, err := q.CancelTurn(ctx, db.CancelTurnParams{
					ID:             linkedDryer.ID,
					CancelledAt:    &nowUTC,
					ClosedByUserID: &domActor.ID,
					CloseReason:    &cascadeReason,
				})
				if err != nil {
					return fmt.Errorf("cascade cancel dryer turn: %w", err)
				}
				if cRows == 0 {
					return domain.ErrConflict
				}
				if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
					TurnID:     linkedDryer.ID,
					ResolvedAt: &nowUTC,
				}); err != nil {
					return fmt.Errorf("cancel swaps on cascaded dryer: %w", err)
				}
				if err := insertTurnEvent(ctx, q, &linkedDryer.ID, linkedDryer.MachineID, &domActor.ID, domain.EventTurnCancelled, map[string]any{
					"close_reason":   cascadeReason,
					"washer_turn_id": turnRow.ID,
				}, nowUTC); err != nil {
					return err
				}
				cascadedDryerID = &linkedDryer.ID
			}
		}

		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		cancelledFinal, err := q.GetTurnByID(ctx, turnRow.ID)
		if err != nil {
			return fmt.Errorf("reload cancelled turn: %w", err)
		}
		var cascadedDryer *domain.Turn
		if cascadedDryerID != nil {
			cdRow, err := q.GetTurnByID(ctx, *cascadedDryerID)
			if err != nil {
				return fmt.Errorf("reload cascaded dryer: %w", err)
			}
			d := s.dbTurnToDomain(cdRow)
			cascadedDryer = &d
		}

		// Refresh shifted turn statuses after promotion so callers see updated ready status.
		var waPrompt *notify.WhatsAppPrompt
		if len(shifted) > 0 {
			msg := notify.CancelMessage(domMachine.Name, modRow.Name)
			for i := range shifted {
				refreshed, err := q.GetTurnByID(ctx, shifted[i].Turn.ID)
				if err != nil {
					return fmt.Errorf("reload shifted turn: %w", err)
				}
				shifted[i].Turn = s.dbTurnToDomain(refreshed)

				turnIDCopy := shifted[i].Turn.ID
				if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
					UserID:     shifted[i].User.ID,
					TurnID:     &turnIDCopy,
					Kind:       "turn_cancelled",
					Message:    msg,
					OccurredAt: nowUTC,
				}); err != nil {
					return err
				}
			}
			wp := notify.BuildWhatsAppPrompt(shifted[0].PublicLabel, shifted[0].User.Phone, msg)
			waPrompt = &wp
		}

		res = CancelResult{
			CancelledTurn:     s.dbTurnToDomain(cancelledFinal),
			CascadedDryerTurn: cascadedDryer,
			ShiftedTurns:      shifted,
			Machine:           domMachine,
			Module:            dbModuleToDomain(modRow),
			WhatsApp:          waPrompt,
		}
		return nil
	})
	if err != nil {
		return CancelResult{}, err
	}
	return res, nil
}

func (s *QueueService) NudgeOvertime(ctx context.Context, actor domain.User, turnID int64) (NudgeResult, error) {
	if actor.ID <= 0 {
		return NudgeResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return NudgeResult{}, domain.ErrUserInactive
	}

	now := s.clock()
	var res NudgeResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		tc, err := s.loadLockedTurnContextInTx(ctx, q, now, actor.ID, turnID)
		if err != nil {
			return err
		}
		dbUser := tc.actor
		turnRow := tc.turn
		machineRow := tc.machine
		modRow := tc.module

		domTurn := s.dbTurnToDomain(turnRow)
		domMachine := dbMachineToDomain(machineRow)
		domModule := dbModuleToDomain(modRow)

		if domTurn.Status != domain.StatusRunning || !domTurn.IsOvertime(now) {
			return domain.ErrNotInOvertime
		}

		activeRows, err := q.ListActiveTurnsByMachine(ctx, machineRow.ID)
		if err != nil {
			return fmt.Errorf("list active turns for nudge: %w", err)
		}
		if len(activeRows) < 2 || activeRows[0].ID != domTurn.ID || activeRows[1].UserID != dbUser.ID {
			return domain.ErrForbidden
		}

		nowUTC := now.UTC()
		lastNudge, err := q.GetLatestTurnEventByTurnAndType(ctx, db.GetLatestTurnEventByTurnAndTypeParams{
			TurnID:    &domTurn.ID,
			EventType: string(domain.EventNudgeSent),
		})
		if err != nil && !db.IsNotFound(err) {
			return fmt.Errorf("lookup latest nudge event: %w", err)
		}
		if err == nil && nowUTC.Sub(lastNudge.OccurredAt.UTC()) < domain.NudgeCooldown {
			return domain.ErrNudgeCooldown
		}

		overtimeMins := int(domTurn.TimerDuration(now) / time.Minute)
		if overtimeMins < 1 {
			overtimeMins = 1
		}

		ownerRow, err := q.GetUserByID(ctx, domTurn.UserID)
		if err != nil {
			return fmt.Errorf("get overtime owner: %w", err)
		}
		domOwner := dbUserToDomain(ownerRow)
		ownerLabel := domain.FormatPublicLabel(domOwner.Name, domOwner.Room)
		msg := notify.OvertimeNudgeMessage(domMachine.Name, domModule.Name, overtimeMins)

		if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
			UserID:     domOwner.ID,
			TurnID:     &domTurn.ID,
			Kind:       "overtime_nudge",
			Message:    msg,
			OccurredAt: nowUTC,
		}); err != nil {
			return err
		}

		if err := insertTurnEvent(ctx, q, &domTurn.ID, machineRow.ID, &dbUser.ID, domain.EventNudgeSent, map[string]any{
			"overtime_minutes": overtimeMins,
			"next_turn_id":     activeRows[1].ID,
		}, nowUTC); err != nil {
			return err
		}

		res = NudgeResult{
			Turn:         domTurn,
			NextTurn:     s.dbTurnToDomain(activeRows[1]),
			Machine:      domMachine,
			Module:       domModule,
			OvertimeMins: overtimeMins,
			WhatsApp:     notify.BuildWhatsAppPrompt(ownerLabel, domOwner.Phone, msg),
		}
		return nil
	})
	if err != nil {
		return NudgeResult{}, err
	}
	return res, nil
}

// JoinEligibility reports whether a resident may book the washer of a module.
// It returns nil when the viewer can join, or the domain error explaining the
// block: ErrWeeklyQuotaExceeded when the weekly washer quota is used, or
// ErrAlreadyQueuedOnMachine when the viewer already holds an active turn there.
func (s *QueueService) JoinEligibility(ctx context.Context, actor domain.User, moduleSlug string) error {
	if actor.ID <= 0 {
		return domain.ErrForbidden
	}
	if !actor.Active {
		return domain.ErrUserInactive
	}

	q := s.store.Queries()
	modRow, err := q.GetModuleBySlug(ctx, moduleSlug)
	if err != nil {
		if db.IsNotFound(err) {
			return domain.ErrNotFound
		}
		return fmt.Errorf("get module: %w", err)
	}
	if actor.ModuleID != modRow.ID {
		return domain.ErrForbidden
	}

	washerRow, _, err := loadModuleMachines(ctx, q, modRow.ID)
	if err != nil {
		return err
	}

	now := s.clock()

	// Mirror domain.CanResidentBook ordering: an active turn on the machine is
	// the immediate reason; the weekly quota only applies once no turn is held.
	hasActive, err := q.HasActiveTurnOnMachine(ctx, db.HasActiveTurnOnMachineParams{
		MachineID: washerRow.ID,
		UserID:    actor.ID,
	})
	if err != nil {
		return fmt.Errorf("check active turn on washer: %w", err)
	}
	if hasActive {
		return domain.ErrAlreadyQueuedOnMachine
	}

	mon, fri := s.sched.WeekBounds(now)
	weeklyCount, err := q.CountWeeklyWasherTurns(ctx, db.CountWeeklyWasherTurnsParams{
		UserID:    actor.ID,
		StartDate: dateParam(mon),
		EndDate:   dateParam(fri),
	})
	if err != nil {
		return fmt.Errorf("count weekly washer turns: %w", err)
	}
	if weeklyCount > 0 {
		return domain.ErrWeeklyQuotaExceeded
	}
	return nil
}

func (s *QueueService) GetModuleQueue(ctx context.Context, moduleSlug string) (ModuleQueueView, error) {
	now := s.clock()
	var view ModuleQueueView

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		modRow, err := q.GetModuleBySlug(ctx, moduleSlug)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get module: %w", err)
		}

		washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}
		if _, err := s.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		washerRow, dryerRow, err = loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}
		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		rows, err := q.ListActiveTurnsWithUsersByModule(ctx, modRow.ID)
		if err != nil {
			return fmt.Errorf("list active module turns: %w", err)
		}

		var washerRows, dryerRows []db.ListActiveTurnsWithUsersByModuleRow
		var washerTurns, dryerTurns []domain.Turn
		washerByID := make(map[int64]domain.Turn)

		for _, r := range rows {
			t := s.moduleRowToDomainTurn(r)
			switch domain.MachineKind(r.MachineKind) {
			case domain.KindWasher:
				washerRows = append(washerRows, r)
				washerTurns = append(washerTurns, t)
				washerByID[t.ID] = t
			case domain.KindDryer:
				dryerRows = append(dryerRows, r)
				dryerTurns = append(dryerTurns, t)
			}
		}

		serviceDate := s.sched.ActiveServiceDate(now)
		washerEst, dryerEst := s.sched.EstimateQueue(now, serviceDate, washerTurns, dryerTurns)

		washerViews := make([]QueueTurnView, 0, len(washerRows))
		for i, r := range washerRows {
			t := washerTurns[i]
			win := washerEst[t.ID]
			washerViews = append(washerViews, buildQueueTurnView(t, domain.FormatPublicLabel(r.UserName, r.UserRoom), win, now, nil))
		}

		dryerViews := make([]QueueTurnView, 0, len(dryerRows))
		for i, r := range dryerRows {
			t := dryerTurns[i]
			win := dryerEst[t.ID]
			var linkedStatus *domain.TurnStatus
			if t.LinkedTurnID != nil {
				if lw, ok := washerByID[*t.LinkedTurnID]; ok {
					st := lw.Status
					linkedStatus = &st
				} else {
					lwRow, err := q.GetTurnByID(ctx, *t.LinkedTurnID)
					if err == nil {
						st := domain.TurnStatus(lwRow.Status)
						linkedStatus = &st
					}
				}
			}
			dryerViews = append(dryerViews, buildQueueTurnView(t, domain.FormatPublicLabel(r.UserName, r.UserRoom), win, now, linkedStatus))
		}

		view = ModuleQueueView{
			Module:      dbModuleToDomain(modRow),
			Now:         now,
			ServiceDate: serviceDate,
			Washer: MachineQueueView{
				Machine: dbMachineToDomain(washerRow),
				Turns:   washerViews,
			},
			Dryer: MachineQueueView{
				Machine: dbMachineToDomain(dryerRow),
				Turns:   dryerViews,
			},
		}
		return nil
	})
	if err != nil {
		return ModuleQueueView{}, err
	}
	return view, nil
}

func (s *QueueService) GetTurnDetail(ctx context.Context, turnID int64) (TurnDetailView, error) {
	now := s.clock()
	var view TurnDetailView

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		turnRow, err := q.GetTurnByID(ctx, turnID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get turn: %w", err)
		}
		machineRow, err := q.GetMachineByID(ctx, turnRow.MachineID)
		if err != nil {
			return fmt.Errorf("get machine: %w", err)
		}
		modRow, err := q.GetModuleByID(ctx, machineRow.ModuleID)
		if err != nil {
			return fmt.Errorf("get module: %w", err)
		}

		washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}
		if _, err := s.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		turnRow, err = q.GetTurnByID(ctx, turnID)
		if err != nil {
			return fmt.Errorf("reload turn: %w", err)
		}
		machineRow, err = q.GetMachineByID(ctx, turnRow.MachineID)
		if err != nil {
			return fmt.Errorf("reload machine: %w", err)
		}
		ownerRow, err := q.GetUserByID(ctx, turnRow.UserID)
		if err != nil {
			return fmt.Errorf("get turn owner: %w", err)
		}

		domTurn := s.dbTurnToDomain(turnRow)
		domMachine := dbMachineToDomain(machineRow)

		var estStart, estEnd *time.Time
		var prevActive, nextActive *domain.Turn

		if domTurn.IsActive() {
			washerTurnsDB, err := q.ListActiveTurnsByMachine(ctx, washerRow.ID)
			if err != nil {
				return fmt.Errorf("list active washer turns: %w", err)
			}
			dryerTurnsDB, err := q.ListActiveTurnsByMachine(ctx, dryerRow.ID)
			if err != nil {
				return fmt.Errorf("list active dryer turns: %w", err)
			}
			washerTurns := s.dbTurnsToDomain(washerTurnsDB)
			dryerTurns := s.dbTurnsToDomain(dryerTurnsDB)

			washerEst, dryerEst := s.sched.EstimateQueue(now, s.sched.ActiveServiceDate(now), washerTurns, dryerTurns)
			var machineTurns []domain.Turn
			if domMachine.Kind == domain.KindWasher {
				if w, ok := washerEst[domTurn.ID]; ok {
					estStart, estEnd = &w.Start, &w.End
				}
				machineTurns = washerTurns
			} else {
				if w, ok := dryerEst[domTurn.ID]; ok {
					estStart, estEnd = &w.Start, &w.End
				}
				machineTurns = dryerTurns
			}

			for i := range machineTurns {
				if machineTurns[i].ID == domTurn.ID {
					if i > 0 {
						p := machineTurns[i-1]
						prevActive = &p
					}
					if i+1 < len(machineTurns) {
						n := machineTurns[i+1]
						nextActive = &n
					}
					break
				}
			}
		}

		var linkedDryer, linkedWasher, nextLinkedWasher *domain.Turn
		if domMachine.Kind == domain.KindWasher {
			ldRow, err := q.GetTurnByLinkedTurnID(ctx, &domTurn.ID)
			if err != nil && !db.IsNotFound(err) {
				return fmt.Errorf("get linked dryer: %w", err)
			}
			if err == nil {
				d := s.dbTurnToDomain(ldRow)
				linkedDryer = &d
			}
		} else {
			if domTurn.LinkedTurnID != nil {
				lwRow, err := q.GetTurnByID(ctx, *domTurn.LinkedTurnID)
				if err != nil && !db.IsNotFound(err) {
					return fmt.Errorf("get linked washer: %w", err)
				}
				if err == nil {
					w := s.dbTurnToDomain(lwRow)
					linkedWasher = &w
				}
			}
			if nextActive != nil && nextActive.LinkedTurnID != nil {
				nlwRow, err := q.GetTurnByID(ctx, *nextActive.LinkedTurnID)
				if err != nil && !db.IsNotFound(err) {
					return fmt.Errorf("get next active linked washer: %w", err)
				}
				if err == nil {
					nw := s.dbTurnToDomain(nlwRow)
					nextLinkedWasher = &nw
				}
			}
		}

		view = TurnDetailView{
			Turn:                       domTurn,
			Machine:                    domMachine,
			Module:                     dbModuleToDomain(modRow),
			OwnerPublicLabel:           domain.FormatPublicLabel(ownerRow.Name, ownerRow.Room),
			Now:                        now,
			EstimatedStart:             estStart,
			EstimatedEnd:               estEnd,
			TimerKind:                  domTurn.TimerKind(now),
			TimerDuration:              domTurn.TimerDuration(now),
			TimerSince:                 timerSinceFor(domTurn, now),
			IsOvertime:                 domTurn.IsOvertime(now),
			LinkedDryerTurn:            linkedDryer,
			LinkedWasherTurn:           linkedWasher,
			PrevActiveTurn:             prevActive,
			NextActiveTurn:             nextActive,
			NextActiveLinkedWasherTurn: nextLinkedWasher,
		}
		return nil
	})
	if err != nil {
		return TurnDetailView{}, err
	}
	return view, nil
}

// GetTurnOwnerPhoneForAdmin returns the turn owner's normalized phone only for active admins.
func (s *QueueService) GetTurnOwnerPhoneForAdmin(ctx context.Context, actor domain.User, turnID int64) (string, error) {
	if !actor.IsAdmin() || !actor.Active {
		return "", domain.ErrForbidden
	}
	if turnID <= 0 {
		return "", domain.ErrNotFound
	}
	turnRow, err := s.store.Queries().GetTurnByID(ctx, turnID)
	if err != nil {
		if db.IsNotFound(err) {
			return "", domain.ErrNotFound
		}
		return "", fmt.Errorf("get turn for admin phone: %w", err)
	}
	ownerRow, err := s.store.Queries().GetUserByID(ctx, turnRow.UserID)
	if err != nil {
		if db.IsNotFound(err) {
			return "", domain.ErrNotFound
		}
		return "", fmt.Errorf("get turn owner for admin phone: %w", err)
	}
	if ownerRow.Phone == nil {
		return "", nil
	}
	return *ownerRow.Phone, nil
}

// GetModuleTurnPhonesForAdmin returns a turn_id -> normalized_phone map only for active admins.
func (s *QueueService) GetModuleTurnPhonesForAdmin(ctx context.Context, actor domain.User, moduleID int64) (map[int64]string, error) {
	if !actor.IsAdmin() || !actor.Active {
		return nil, domain.ErrForbidden
	}
	if moduleID <= 0 {
		return nil, domain.ErrValidation
	}
	turns, err := s.store.Queries().ListActiveTurnsByModule(ctx, moduleID)
	if err != nil {
		return nil, fmt.Errorf("list active module turns for admin phones: %w", err)
	}
	if len(turns) == 0 {
		return map[int64]string{}, nil
	}
	users, err := s.store.Queries().ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users for admin phones: %w", err)
	}
	userPhones := make(map[int64]string, len(users))
	for _, u := range users {
		if u.Phone != nil && *u.Phone != "" {
			userPhones[u.ID] = *u.Phone
		}
	}
	out := make(map[int64]string, len(turns))
	for _, t := range turns {
		if phone, ok := userPhones[t.UserID]; ok {
			out[t.ID] = phone
		}
	}
	return out, nil
}

type lockedTurnContext struct {
	actor   db.User
	turn    db.Turn
	machine db.Machine
	module  db.Module
}

func (s *QueueService) loadLockedTurnContextInTx(ctx context.Context, q *db.Queries, now time.Time, actorID, turnID int64) (lockedTurnContext, error) {
	dbUser, err := q.GetUserByID(ctx, actorID)
	if err != nil {
		if db.IsNotFound(err) {
			return lockedTurnContext{}, domain.ErrNotFound
		}
		return lockedTurnContext{}, fmt.Errorf("get user: %w", err)
	}
	if !dbUser.Active {
		return lockedTurnContext{}, domain.ErrUserInactive
	}

	turnRow, err := q.GetTurnByID(ctx, turnID)
	if err != nil {
		if db.IsNotFound(err) {
			return lockedTurnContext{}, domain.ErrNotFound
		}
		return lockedTurnContext{}, fmt.Errorf("get turn: %w", err)
	}
	machineRow, err := q.GetMachineByID(ctx, turnRow.MachineID)
	if err != nil {
		return lockedTurnContext{}, fmt.Errorf("get machine: %w", err)
	}
	modRow, err := q.GetModuleByID(ctx, machineRow.ModuleID)
	if err != nil {
		return lockedTurnContext{}, fmt.Errorf("get module: %w", err)
	}

	washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
	if err != nil {
		return lockedTurnContext{}, err
	}
	if _, err := s.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
		return lockedTurnContext{}, err
	}
	if err := s.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
		return lockedTurnContext{}, err
	}

	turnRow, err = q.GetTurnByID(ctx, turnID)
	if err != nil {
		return lockedTurnContext{}, fmt.Errorf("reload turn: %w", err)
	}
	machineRow, err = q.GetMachineByID(ctx, turnRow.MachineID)
	if err != nil {
		return lockedTurnContext{}, fmt.Errorf("reload machine: %w", err)
	}

	return lockedTurnContext{
		actor:   dbUser,
		turn:    turnRow,
		machine: machineRow,
		module:  modRow,
	}, nil
}

func (s *QueueService) lockModuleAndResetInTx(ctx context.Context, q *db.Queries, now time.Time, moduleMachineIDs []int64) (int, error) {
	activeSD := s.sched.ActiveServiceDate(now)
	candidates, err := q.ListExpiredCandidateTurns(ctx, dateParam(activeSD))
	if err != nil {
		return 0, fmt.Errorf("list expired candidates: %w", err)
	}

	idSet := make(map[int64]struct{}, len(moduleMachineIDs)+len(candidates))
	for _, id := range moduleMachineIDs {
		idSet[id] = struct{}{}
	}
	for _, c := range candidates {
		idSet[c.MachineID] = struct{}{}
	}

	lockIDs := sortedUniqueIDs(idSet)
	if len(lockIDs) > 0 {
		if _, err := q.LockMachinesForUpdate(ctx, lockIDs); err != nil {
			return 0, fmt.Errorf("lock machines for update: %w", err)
		}
	}

	return s.expirePriorDaysInTxLocked(ctx, q, now)
}

func (s *QueueService) expirePriorDaysInTx(ctx context.Context, q *db.Queries, now time.Time) (int, error) {
	activeSD := s.sched.ActiveServiceDate(now)
	candidates, err := q.ListExpiredCandidateTurns(ctx, dateParam(activeSD))
	if err != nil {
		return 0, fmt.Errorf("list expired candidates: %w", err)
	}
	if len(candidates) == 0 {
		return 0, nil
	}

	idSet := make(map[int64]struct{}, len(candidates))
	for _, c := range candidates {
		idSet[c.MachineID] = struct{}{}
	}
	lockIDs := sortedUniqueIDs(idSet)
	if _, err := q.LockMachinesForUpdate(ctx, lockIDs); err != nil {
		return 0, fmt.Errorf("lock machines for daily reset: %w", err)
	}

	return s.expirePriorDaysInTxLocked(ctx, q, now)
}

func (s *QueueService) expirePriorDaysInTxLocked(ctx context.Context, q *db.Queries, now time.Time) (int, error) {
	activeSD := s.sched.ActiveServiceDate(now)
	candidates, err := q.ListExpiredCandidateTurns(ctx, dateParam(activeSD))
	if err != nil {
		return 0, fmt.Errorf("list expired candidates locked: %w", err)
	}
	if len(candidates) == 0 {
		return 0, nil
	}

	resetAt := s.sched.ResetTimeFor(now).UTC()
	expiredCount := 0
	for _, c := range candidates {
		rows, err := q.ExpireTurn(ctx, db.ExpireTurnParams{
			ID:         c.ID,
			FinishedAt: &resetAt,
		})
		if err != nil {
			return 0, fmt.Errorf("expire turn %d: %w", c.ID, err)
		}
		if rows == 0 {
			continue
		}
		if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
			TurnID:     c.ID,
			ResolvedAt: &resetAt,
		}); err != nil {
			return 0, fmt.Errorf("cancel pending swaps for expired turn %d: %w", c.ID, err)
		}
		if err := insertTurnEvent(ctx, q, &c.ID, c.MachineID, nil, domain.EventTurnExpired, map[string]any{
			"close_reason": string(domain.CloseDailyReset),
		}, resetAt); err != nil {
			return 0, err
		}
		expiredCount++
	}
	return expiredCount, nil
}

func (s *QueueService) promoteModuleInTx(ctx context.Context, q *db.Queries, now time.Time, moduleID int64) error {
	washerRow, dryerRow, err := loadModuleMachines(ctx, q, moduleID)
	if err != nil {
		return err
	}

	washerTurnsDB, err := q.ListActiveTurnsByMachine(ctx, washerRow.ID)
	if err != nil {
		return fmt.Errorf("list active washer turns for promotion: %w", err)
	}
	dryerTurnsDB, err := q.ListActiveTurnsByMachine(ctx, dryerRow.ID)
	if err != nil {
		return fmt.Errorf("list active dryer turns for promotion: %w", err)
	}

	washerByID := make(map[int64]domain.Turn, len(washerTurnsDB))
	for _, row := range washerTurnsDB {
		t := s.dbTurnToDomain(row)
		washerByID[t.ID] = t
	}

	nowUTC := now.UTC()

	if len(washerTurnsDB) > 0 {
		firstWasher := s.dbTurnToDomain(washerTurnsDB[0])
		if firstWasher.CanPromoteToReady(now, dbMachineToDomain(washerRow), true, nil, s.sched) {
			rows, err := q.PromoteTurnToReady(ctx, db.PromoteTurnToReadyParams{
				ID:      firstWasher.ID,
				ReadyAt: &nowUTC,
			})
			if err != nil {
				if db.IsUniqueViolation(err, "turns_one_ready_per_machine_uq") {
					return domain.ErrConflict
				}
				return fmt.Errorf("promote washer turn %d: %w", firstWasher.ID, err)
			}
			if rows == 0 {
				return domain.ErrConflict
			}
			if err := insertTurnEvent(ctx, q, &firstWasher.ID, washerRow.ID, nil, domain.EventTurnReady, map[string]any{
				"auto": true,
			}, nowUTC); err != nil {
				return err
			}
			firstWasher.Status = domain.StatusReady
			firstWasher.ReadyAt = &nowUTC
			washerByID[firstWasher.ID] = firstWasher
		}
	}

	if len(dryerTurnsDB) > 0 {
		firstDryer := s.dbTurnToDomain(dryerTurnsDB[0])
		var linkedWasher *domain.Turn
		if firstDryer.LinkedTurnID != nil {
			if lw, ok := washerByID[*firstDryer.LinkedTurnID]; ok {
				linkedWasher = &lw
			} else {
				lwRow, err := q.GetTurnByID(ctx, *firstDryer.LinkedTurnID)
				if err != nil && !db.IsNotFound(err) {
					return fmt.Errorf("lookup linked washer %d: %w", *firstDryer.LinkedTurnID, err)
				}
				if err == nil {
					lw := s.dbTurnToDomain(lwRow)
					linkedWasher = &lw
				}
			}
		}

		if firstDryer.CanPromoteToReady(now, dbMachineToDomain(dryerRow), true, linkedWasher, s.sched) {
			rows, err := q.PromoteTurnToReady(ctx, db.PromoteTurnToReadyParams{
				ID:      firstDryer.ID,
				ReadyAt: &nowUTC,
			})
			if err != nil {
				if db.IsUniqueViolation(err, "turns_one_ready_per_machine_uq") {
					return domain.ErrConflict
				}
				return fmt.Errorf("promote dryer turn %d: %w", firstDryer.ID, err)
			}
			if rows == 0 {
				return domain.ErrConflict
			}
			if err := insertTurnEvent(ctx, q, &firstDryer.ID, dryerRow.ID, nil, domain.EventTurnReady, map[string]any{
				"auto": true,
			}, nowUTC); err != nil {
				return err
			}
		}
	}

	return nil
}

func loadModuleMachines(ctx context.Context, q *db.Queries, moduleID int64) (washer db.Machine, dryer db.Machine, err error) {
	machines, err := q.ListMachinesByModule(ctx, moduleID)
	if err != nil {
		return db.Machine{}, db.Machine{}, fmt.Errorf("list machines by module: %w", err)
	}
	var hasWasher, hasDryer bool
	for _, m := range machines {
		switch domain.MachineKind(m.Kind) {
		case domain.KindWasher:
			washer = m
			hasWasher = true
		case domain.KindDryer:
			dryer = m
			hasDryer = true
		}
	}
	if !hasWasher || !hasDryer {
		return db.Machine{}, db.Machine{}, fmt.Errorf("%w: module %d missing washer or dryer", domain.ErrNotFound, moduleID)
	}
	return washer, dryer, nil
}

func insertTurnEvent(
	ctx context.Context,
	q *db.Queries,
	turnID *int64,
	machineID int64,
	actorUserID *int64,
	eventType domain.EventType,
	payload map[string]any,
	occurredAt time.Time,
) error {
	raw := []byte("{}")
	if len(payload) > 0 {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal event payload: %w", err)
		}
		raw = encoded
	}
	if _, err := q.InsertTurnEvent(ctx, db.InsertTurnEventParams{
		TurnID:      turnID,
		MachineID:   machineID,
		ActorUserID: actorUserID,
		EventType:   string(eventType),
		Payload:     raw,
		OccurredAt:  occurredAt,
	}); err != nil {
		return fmt.Errorf("insert turn event %s: %w", eventType, err)
	}
	return nil
}

func (s *QueueService) dbTurnToDomain(t db.Turn) domain.Turn {
	var closeReason *domain.CloseReason
	if t.CloseReason != nil {
		cr := domain.CloseReason(*t.CloseReason)
		closeReason = &cr
	}
	return domain.Turn{
		ID:                   t.ID,
		MachineID:            t.MachineID,
		UserID:               t.UserID,
		LinkedTurnID:         t.LinkedTurnID,
		ServiceDate:          normalizeServiceDate(t.ServiceDate, s.sched.Loc),
		QueuePosition:        int(t.QueuePosition),
		Status:               domain.TurnStatus(t.Status),
		CycleDurationMinutes: int(t.CycleDurationMinutes),
		BypassWeeklyLimit:    t.BypassWeeklyLimit,
		CreatedByUserID:      t.CreatedByUserID,
		ClosedByUserID:       t.ClosedByUserID,
		CloseReason:          closeReason,
		RequestedAt:          t.RequestedAt,
		ReadyAt:              t.ReadyAt,
		StartedAt:            t.StartedAt,
		FinishedAt:           t.FinishedAt,
		CancelledAt:          t.CancelledAt,
	}
}

func (s *QueueService) moduleRowToDomainTurn(r db.ListActiveTurnsWithUsersByModuleRow) domain.Turn {
	var closeReason *domain.CloseReason
	if r.CloseReason != nil {
		cr := domain.CloseReason(*r.CloseReason)
		closeReason = &cr
	}
	return domain.Turn{
		ID:                   r.ID,
		MachineID:            r.MachineID,
		UserID:               r.UserID,
		LinkedTurnID:         r.LinkedTurnID,
		ServiceDate:          normalizeServiceDate(r.ServiceDate, s.sched.Loc),
		QueuePosition:        int(r.QueuePosition),
		Status:               domain.TurnStatus(r.Status),
		CycleDurationMinutes: int(r.CycleDurationMinutes),
		BypassWeeklyLimit:    r.BypassWeeklyLimit,
		CreatedByUserID:      r.CreatedByUserID,
		ClosedByUserID:       r.ClosedByUserID,
		CloseReason:          closeReason,
		RequestedAt:          r.RequestedAt,
		ReadyAt:              r.ReadyAt,
		StartedAt:            r.StartedAt,
		FinishedAt:           r.FinishedAt,
		CancelledAt:          r.CancelledAt,
	}
}

func (s *QueueService) dbTurnsToDomain(rows []db.Turn) []domain.Turn {
	out := make([]domain.Turn, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.dbTurnToDomain(r))
	}
	return out
}

func dbMachineToDomain(m db.Machine) domain.Machine {
	return domain.Machine{
		ID:                   m.ID,
		ModuleID:             m.ModuleID,
		Kind:                 domain.MachineKind(m.Kind),
		Name:                 m.Name,
		Enabled:              m.Enabled,
		CycleDurationMinutes: int(m.CycleDurationMinutes),
	}
}

func dbModuleToDomain(m db.Module) domain.Module {
	return domain.Module{
		ID:        m.ID,
		Slug:      m.Slug,
		Name:      m.Name,
		CreatedAt: m.CreatedAt,
	}
}

func buildQueueTurnView(
	t domain.Turn,
	publicLabel string,
	win domain.TimeWindow,
	now time.Time,
	linkedWasherStatus *domain.TurnStatus,
) QueueTurnView {
	return QueueTurnView{
		Turn:               t,
		PublicLabel:        publicLabel,
		EstimatedStart:     win.Start,
		EstimatedEnd:       win.End,
		TimerKind:          t.TimerKind(now),
		TimerSince:         timerSinceFor(t, now),
		IsOvertime:         t.IsOvertime(now),
		LinkedWasherStatus: linkedWasherStatus,
	}
}

func timerSinceFor(t domain.Turn, now time.Time) *time.Time {
	switch t.TimerKind(now) {
	case domain.TimerWaitingStart:
		return t.ReadyAt
	case domain.TimerElapsed:
		return t.StartedAt
	case domain.TimerOvertime:
		if endAt, ok := t.CycleEndAt(); ok {
			return &endAt
		}
	}
	return nil
}

func normalizeServiceDate(d time.Time, loc *time.Location) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
}

func dateParam(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
}

func sortedUniqueIDs(set map[int64]struct{}) []int64 {
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
