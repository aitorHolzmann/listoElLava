package service

import (
	"context"
	"fmt"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
)

type SwapRequest struct {
	ID              int64
	RequesterTurnID int64
	TargetTurnID    int64
	Status          domain.SwapStatus
	CreatedAt       time.Time
	ResolvedAt      *time.Time
}

type SwapResult struct {
	Swap          SwapRequest
	RequesterTurn domain.Turn
	TargetTurn    domain.Turn
	Module        domain.Module
	Machine       domain.Machine
	WhatsApp      *notify.WhatsAppPrompt
}

type PendingSwapView struct {
	ID                   int64
	RequesterTurnID      int64
	TargetTurnID         int64
	RequesterPublicLabel string
	TargetPublicLabel    string
	RequesterPosition    int
	TargetPosition       int
	MachineID            int64
	MachineName          string
	ModuleID             int64
	ModuleSlug           string
	ModuleName           string
	IsIncoming           bool
	IsOutgoing           bool
	CreatedAt            time.Time
}

type SwapService struct {
	store    *db.Store
	sched    domain.Schedule
	clock    func() time.Time
	notifier notify.Notifier
}

func NewSwapService(store *db.Store, sched domain.Schedule, clock func() time.Time, notifier notify.Notifier) *SwapService {
	if clock == nil {
		clock = time.Now
	}
	if sched.Loc == nil {
		sched = domain.NewSchedule(time.UTC)
	}
	if notifier == nil {
		notifier = notify.NewInAppNotifier(store, clock)
	}
	return &SwapService{
		store:    store,
		sched:    sched,
		clock:    clock,
		notifier: notifier,
	}
}

func (s *SwapService) RequestSwap(ctx context.Context, actor domain.User, requesterTurnID, targetTurnID int64) (SwapResult, error) {
	if actor.ID <= 0 {
		return SwapResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return SwapResult{}, domain.ErrUserInactive
	}
	if requesterTurnID <= 0 || targetTurnID <= 0 {
		return SwapResult{}, domain.ErrValidation
	}

	now := s.clock()
	var res SwapResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		dbUser, err := q.GetUserByID(ctx, actor.ID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get actor: %w", err)
		}
		if !dbUser.Active {
			return domain.ErrUserInactive
		}

		reqTurnRow, err := q.GetTurnByID(ctx, requesterTurnID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get requester turn: %w", err)
		}
		tgtTurnRow, err := q.GetTurnByID(ctx, targetTurnID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get target turn: %w", err)
		}

		reqMachineRow, err := q.GetMachineByID(ctx, reqTurnRow.MachineID)
		if err != nil {
			return fmt.Errorf("get requester machine: %w", err)
		}
		tgtMachineRow, err := q.GetMachineByID(ctx, tgtTurnRow.MachineID)
		if err != nil {
			return fmt.Errorf("get target machine: %w", err)
		}
		if reqMachineRow.ModuleID != tgtMachineRow.ModuleID {
			return domain.ErrSwapNotEligible
		}

		modRow, err := q.GetModuleByID(ctx, reqMachineRow.ModuleID)
		if err != nil {
			return fmt.Errorf("get module: %w", err)
		}
		washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}

		qHelper := NewQueueService(s.store, s.sched, s.clock)
		if _, err := qHelper.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		reqTurnRow, err = q.GetTurnByID(ctx, requesterTurnID)
		if err != nil {
			return fmt.Errorf("reload requester turn: %w", err)
		}
		tgtTurnRow, err = q.GetTurnByID(ctx, targetTurnID)
		if err != nil {
			return fmt.Errorf("reload target turn: %w", err)
		}
		washerRow, err = q.GetMachineByID(ctx, washerRow.ID)
		if err != nil {
			return fmt.Errorf("reload washer: %w", err)
		}

		if reqTurnRow.UserID != dbUser.ID || dbUser.ModuleID != modRow.ID {
			return domain.ErrForbidden
		}

		domWasher := dbMachineToDomain(washerRow)
		domReq := qHelper.dbTurnToDomain(reqTurnRow)
		domTgt := qHelper.dbTurnToDomain(tgtTurnRow)
		if err := domain.CanSwapTurns(domWasher, domReq, domTgt); err != nil {
			return err
		}

		nowUTC := now.UTC()
		swapRow, err := q.CreateSwapRequest(ctx, db.CreateSwapRequestParams{
			RequesterTurnID: domReq.ID,
			TargetTurnID:    domTgt.ID,
			CreatedAt:       nowUTC,
		})
		if err != nil {
			if db.IsUniqueViolation(err, "turn_swap_one_pending_per_requester_uq") {
				return domain.ErrConflict
			}
			return fmt.Errorf("create swap request: %w", err)
		}

		tgtOwnerRow, err := q.GetUserByID(ctx, domTgt.UserID)
		if err != nil {
			return fmt.Errorf("get target owner: %w", err)
		}
		domTgtOwner := dbUserToDomain(tgtOwnerRow)
		msg := notify.SwapRequestedMessage(modRow.Name)

		if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
			UserID:     domTgtOwner.ID,
			TurnID:     &domTgt.ID,
			Kind:       "swap_requested",
			Message:    msg,
			OccurredAt: nowUTC,
		}); err != nil {
			return err
		}

		if err := insertTurnEvent(ctx, q, &domReq.ID, washerRow.ID, &dbUser.ID, domain.EventSwapRequested, map[string]any{
			"swap_id":        swapRow.ID,
			"target_turn_id": domTgt.ID,
		}, nowUTC); err != nil {
			return err
		}

		wp := notify.BuildWhatsAppPrompt(
			domain.FormatPublicLabel(domTgtOwner.Name, domTgtOwner.Room),
			domTgtOwner.Phone,
			msg,
		)

		res = SwapResult{
			Swap:          dbSwapToDomain(swapRow),
			RequesterTurn: domReq,
			TargetTurn:    domTgt,
			Module:        dbModuleToDomain(modRow),
			Machine:       domWasher,
			WhatsApp:      &wp,
		}
		return nil
	})
	if err != nil {
		return SwapResult{}, err
	}
	return res, nil
}

func (s *SwapService) AcceptSwap(ctx context.Context, actor domain.User, swapID int64) (SwapResult, error) {
	if actor.ID <= 0 {
		return SwapResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return SwapResult{}, domain.ErrUserInactive
	}
	if swapID <= 0 {
		return SwapResult{}, domain.ErrNotFound
	}

	now := s.clock()
	var res SwapResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		dbUser, err := q.GetUserByID(ctx, actor.ID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get actor: %w", err)
		}
		if !dbUser.Active {
			return domain.ErrUserInactive
		}

		swapRow, err := q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get swap request: %w", err)
		}
		reqTurnRow, err := q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("get requester turn: %w", err)
		}
		tgtTurnRow, err := q.GetTurnByID(ctx, swapRow.TargetTurnID)
		if err != nil {
			return fmt.Errorf("get target turn: %w", err)
		}
		reqMachineRow, err := q.GetMachineByID(ctx, reqTurnRow.MachineID)
		if err != nil {
			return fmt.Errorf("get machine: %w", err)
		}
		modRow, err := q.GetModuleByID(ctx, reqMachineRow.ModuleID)
		if err != nil {
			return fmt.Errorf("get module: %w", err)
		}
		washerRow, dryerRow, err := loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}

		qHelper := NewQueueService(s.store, s.sched, s.clock)
		if _, err := qHelper.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		swapRow, err = q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			return fmt.Errorf("reload swap request: %w", err)
		}
		reqTurnRow, err = q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("reload requester turn: %w", err)
		}
		tgtTurnRow, err = q.GetTurnByID(ctx, swapRow.TargetTurnID)
		if err != nil {
			return fmt.Errorf("reload target turn: %w", err)
		}
		washerRow, err = q.GetMachineByID(ctx, washerRow.ID)
		if err != nil {
			return fmt.Errorf("reload washer: %w", err)
		}

		if tgtTurnRow.UserID != dbUser.ID {
			return domain.ErrForbidden
		}
		if swapRow.Status != string(domain.SwapPending) {
			return domain.ErrInvalidTransition
		}

		domWasher := dbMachineToDomain(washerRow)
		domReq := qHelper.dbTurnToDomain(reqTurnRow)
		domTgt := qHelper.dbTurnToDomain(tgtTurnRow)
		if err := domain.CanSwapTurns(domWasher, domReq, domTgt); err != nil {
			return err
		}

		// Atomically swap washer positions/statuses respecting turns_one_ready_per_machine_uq.
		if err := swapTurnPairInTx(ctx, q, reqTurnRow, tgtTurnRow); err != nil {
			return err
		}

		// Check linked dryers: swap atomically if both exist and both are unstarted (waiting/ready).
		reqDryerRow, errReqD := q.GetTurnByLinkedTurnID(ctx, &reqTurnRow.ID)
		if errReqD != nil && !db.IsNotFound(errReqD) {
			return fmt.Errorf("lookup requester linked dryer: %w", errReqD)
		}
		tgtDryerRow, errTgtD := q.GetTurnByLinkedTurnID(ctx, &tgtTurnRow.ID)
		if errTgtD != nil && !db.IsNotFound(errTgtD) {
			return fmt.Errorf("lookup target linked dryer: %w", errTgtD)
		}
		if errReqD == nil && errTgtD == nil && isUnstartedDBStatus(reqDryerRow.Status) && isUnstartedDBStatus(tgtDryerRow.Status) {
			if err := swapTurnPairInTx(ctx, q, reqDryerRow, tgtDryerRow); err != nil {
				return err
			}
		}

		nowUTC := now.UTC()
		resolvedRows, err := q.ResolveSwapRequest(ctx, db.ResolveSwapRequestParams{
			ID:         swapRow.ID,
			Status:     string(domain.SwapAccepted),
			ResolvedAt: &nowUTC,
		})
		if err != nil {
			return fmt.Errorf("accept swap request: %w", err)
		}
		if resolvedRows == 0 {
			return domain.ErrConflict
		}

		if _, err := q.CancelCompetingSwaps(ctx, db.CancelCompetingSwapsParams{
			ResolvedAt:    &nowUTC,
			ExcludeSwapID: swapRow.ID,
			TurnAID:       reqTurnRow.ID,
			TurnBID:       tgtTurnRow.ID,
		}); err != nil {
			return fmt.Errorf("cancel competing swaps: %w", err)
		}

		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		if err := insertTurnEvent(ctx, q, &reqTurnRow.ID, washerRow.ID, &dbUser.ID, domain.EventSwapAccepted, map[string]any{
			"swap_id":        swapRow.ID,
			"target_turn_id": tgtTurnRow.ID,
		}, nowUTC); err != nil {
			return err
		}

		reqOwnerRow, err := q.GetUserByID(ctx, reqTurnRow.UserID)
		if err != nil {
			return fmt.Errorf("get requester owner: %w", err)
		}
		domReqOwner := dbUserToDomain(reqOwnerRow)
		msg := notify.SwapAcceptedMessage(modRow.Name)

		if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
			UserID:     domReqOwner.ID,
			TurnID:     &reqTurnRow.ID,
			Kind:       "swap_accepted",
			Message:    msg,
			OccurredAt: nowUTC,
		}); err != nil {
			return err
		}

		reqFinal, err := q.GetTurnByID(ctx, reqTurnRow.ID)
		if err != nil {
			return fmt.Errorf("reload requester turn after swap: %w", err)
		}
		tgtFinal, err := q.GetTurnByID(ctx, tgtTurnRow.ID)
		if err != nil {
			return fmt.Errorf("reload target turn after swap: %w", err)
		}
		swapFinal, err := q.GetSwapRequestByID(ctx, swapRow.ID)
		if err != nil {
			return fmt.Errorf("reload swap request: %w", err)
		}

		wp := notify.BuildWhatsAppPrompt(
			domain.FormatPublicLabel(domReqOwner.Name, domReqOwner.Room),
			domReqOwner.Phone,
			msg,
		)

		res = SwapResult{
			Swap:          dbSwapToDomain(swapFinal),
			RequesterTurn: qHelper.dbTurnToDomain(reqFinal),
			TargetTurn:    qHelper.dbTurnToDomain(tgtFinal),
			Module:        dbModuleToDomain(modRow),
			Machine:       domWasher,
			WhatsApp:      &wp,
		}
		return nil
	})
	if err != nil {
		return SwapResult{}, err
	}
	return res, nil
}

func (s *SwapService) RejectSwap(ctx context.Context, actor domain.User, swapID int64) (SwapResult, error) {
	if actor.ID <= 0 {
		return SwapResult{}, domain.ErrForbidden
	}
	if !actor.Active {
		return SwapResult{}, domain.ErrUserInactive
	}
	if swapID <= 0 {
		return SwapResult{}, domain.ErrNotFound
	}

	now := s.clock()
	var res SwapResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		dbUser, err := q.GetUserByID(ctx, actor.ID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get actor: %w", err)
		}
		if !dbUser.Active {
			return domain.ErrUserInactive
		}

		swapRow, err := q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get swap request: %w", err)
		}
		reqTurnRow, err := q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("get requester turn: %w", err)
		}
		tgtTurnRow, err := q.GetTurnByID(ctx, swapRow.TargetTurnID)
		if err != nil {
			return fmt.Errorf("get target turn: %w", err)
		}
		machineRow, err := q.GetMachineByID(ctx, reqTurnRow.MachineID)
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

		qHelper := NewQueueService(s.store, s.sched, s.clock)
		if _, err := qHelper.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		swapRow, err = q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			return fmt.Errorf("reload swap: %w", err)
		}
		reqTurnRow, err = q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("reload requester turn: %w", err)
		}
		tgtTurnRow, err = q.GetTurnByID(ctx, swapRow.TargetTurnID)
		if err != nil {
			return fmt.Errorf("reload target turn: %w", err)
		}

		if tgtTurnRow.UserID != dbUser.ID {
			return domain.ErrForbidden
		}
		if swapRow.Status != string(domain.SwapPending) {
			return domain.ErrInvalidTransition
		}

		nowUTC := now.UTC()
		rows, err := q.ResolveSwapRequest(ctx, db.ResolveSwapRequestParams{
			ID:         swapRow.ID,
			Status:     string(domain.SwapRejected),
			ResolvedAt: &nowUTC,
		})
		if err != nil {
			return fmt.Errorf("reject swap: %w", err)
		}
		if rows == 0 {
			return domain.ErrConflict
		}

		if err := insertTurnEvent(ctx, q, &reqTurnRow.ID, washerRow.ID, &dbUser.ID, domain.EventSwapRejected, map[string]any{
			"swap_id":        swapRow.ID,
			"target_turn_id": tgtTurnRow.ID,
		}, nowUTC); err != nil {
			return err
		}

		reqOwnerRow, err := q.GetUserByID(ctx, reqTurnRow.UserID)
		if err != nil {
			return fmt.Errorf("get requester owner: %w", err)
		}
		domReqOwner := dbUserToDomain(reqOwnerRow)
		msg := notify.SwapRejectedMessage(modRow.Name)

		if err := sendNotificationInTx(ctx, s.notifier, q, notify.EventNotification{
			UserID:     domReqOwner.ID,
			TurnID:     &reqTurnRow.ID,
			Kind:       "swap_rejected",
			Message:    msg,
			OccurredAt: nowUTC,
		}); err != nil {
			return err
		}

		swapFinal, err := q.GetSwapRequestByID(ctx, swapRow.ID)
		if err != nil {
			return fmt.Errorf("reload rejected swap: %w", err)
		}

		wp := notify.BuildWhatsAppPrompt(
			domain.FormatPublicLabel(domReqOwner.Name, domReqOwner.Room),
			domReqOwner.Phone,
			msg,
		)

		res = SwapResult{
			Swap:          dbSwapToDomain(swapFinal),
			RequesterTurn: qHelper.dbTurnToDomain(reqTurnRow),
			TargetTurn:    qHelper.dbTurnToDomain(tgtTurnRow),
			Module:        dbModuleToDomain(modRow),
			Machine:       dbMachineToDomain(washerRow),
			WhatsApp:      &wp,
		}
		return nil
	})
	if err != nil {
		return SwapResult{}, err
	}
	return res, nil
}

func (s *SwapService) CancelSwap(ctx context.Context, actor domain.User, swapID int64) error {
	if actor.ID <= 0 {
		return domain.ErrForbidden
	}
	if !actor.Active {
		return domain.ErrUserInactive
	}
	if swapID <= 0 {
		return domain.ErrNotFound
	}

	now := s.clock()
	return s.store.InTx(ctx, func(q *db.Queries) error {
		dbUser, err := q.GetUserByID(ctx, actor.ID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get actor: %w", err)
		}
		if !dbUser.Active {
			return domain.ErrUserInactive
		}

		swapRow, err := q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get swap: %w", err)
		}
		reqTurnRow, err := q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("get requester turn: %w", err)
		}
		machineRow, err := q.GetMachineByID(ctx, reqTurnRow.MachineID)
		if err != nil {
			return fmt.Errorf("get machine: %w", err)
		}
		washerRow, dryerRow, err := loadModuleMachines(ctx, q, machineRow.ModuleID)
		if err != nil {
			return err
		}

		qHelper := NewQueueService(s.store, s.sched, s.clock)
		if _, err := qHelper.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := qHelper.promoteModuleInTx(ctx, q, now, machineRow.ModuleID); err != nil {
			return err
		}

		swapRow, err = q.GetSwapRequestByID(ctx, swapID)
		if err != nil {
			return fmt.Errorf("reload swap: %w", err)
		}
		reqTurnRow, err = q.GetTurnByID(ctx, swapRow.RequesterTurnID)
		if err != nil {
			return fmt.Errorf("reload requester turn: %w", err)
		}

		if reqTurnRow.UserID != dbUser.ID {
			return domain.ErrForbidden
		}
		if swapRow.Status != string(domain.SwapPending) {
			return domain.ErrInvalidTransition
		}

		nowUTC := now.UTC()
		rows, err := q.ResolveSwapRequest(ctx, db.ResolveSwapRequestParams{
			ID:         swapRow.ID,
			Status:     string(domain.SwapCancelled),
			ResolvedAt: &nowUTC,
		})
		if err != nil {
			return fmt.Errorf("cancel swap: %w", err)
		}
		if rows == 0 {
			return domain.ErrConflict
		}
		return nil
	})
}

func (s *SwapService) ListPendingSwapsForUser(ctx context.Context, userID int64) ([]PendingSwapView, error) {
	if userID <= 0 {
		return nil, domain.ErrForbidden
	}

	rows, err := s.store.Queries().ListPendingSwapsForUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list pending swaps: %w", err)
	}

	out := make([]PendingSwapView, 0, len(rows))
	for _, r := range rows {
		out = append(out, PendingSwapView{
			ID:                   r.ID,
			RequesterTurnID:      r.RequesterTurnID,
			TargetTurnID:         r.TargetTurnID,
			RequesterPublicLabel: domain.FormatPublicLabel(r.RequesterName, r.RequesterRoom),
			TargetPublicLabel:    domain.FormatPublicLabel(r.TargetName, r.TargetRoom),
			RequesterPosition:    int(r.RequesterQueuePosition),
			TargetPosition:       int(r.TargetQueuePosition),
			MachineID:            r.MachineID,
			MachineName:          r.MachineName,
			ModuleID:             r.ModuleID,
			ModuleSlug:           r.ModuleSlug,
			ModuleName:           r.ModuleName,
			IsIncoming:           r.TargetUserID == userID,
			IsOutgoing:           r.RequesterUserID == userID,
			CreatedAt:            r.CreatedAt,
		})
	}
	return out, nil
}

func swapTurnPairInTx(ctx context.Context, q *db.Queries, a, b db.Turn) error {
	if a.Status == string(domain.StatusReady) {
		if _, err := q.DemoteReadyTurnToWaiting(ctx, a.ID); err != nil {
			return fmt.Errorf("demote turn %d: %w", a.ID, err)
		}
	}
	if b.Status == string(domain.StatusReady) {
		if _, err := q.DemoteReadyTurnToWaiting(ctx, b.ID); err != nil {
			return fmt.Errorf("demote turn %d: %w", b.ID, err)
		}
	}

	rowsA, err := q.UpdateTurnPositionAndStatus(ctx, db.UpdateTurnPositionAndStatusParams{
		ID:            a.ID,
		QueuePosition: b.QueuePosition,
		Status:        b.Status,
		ReadyAt:       b.ReadyAt,
	})
	if err != nil {
		return fmt.Errorf("swap update turn %d: %w", a.ID, err)
	}
	if rowsA == 0 {
		return domain.ErrConflict
	}

	rowsB, err := q.UpdateTurnPositionAndStatus(ctx, db.UpdateTurnPositionAndStatusParams{
		ID:            b.ID,
		QueuePosition: a.QueuePosition,
		Status:        a.Status,
		ReadyAt:       a.ReadyAt,
	})
	if err != nil {
		return fmt.Errorf("swap update turn %d: %w", b.ID, err)
	}
	if rowsB == 0 {
		return domain.ErrConflict
	}

	return nil
}

func isUnstartedDBStatus(status string) bool {
	return status == string(domain.StatusWaiting) || status == string(domain.StatusReady)
}

func dbSwapToDomain(s db.TurnSwapRequest) SwapRequest {
	return SwapRequest{
		ID:              s.ID,
		RequesterTurnID: s.RequesterTurnID,
		TargetTurnID:    s.TargetTurnID,
		Status:          domain.SwapStatus(s.Status),
		CreatedAt:       s.CreatedAt,
		ResolvedAt:      s.ResolvedAt,
	}
}
