package service

import (
	"context"
	"fmt"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
)

type AdminAddTurnInput struct {
	UserID       int64
	ModuleID     int64
	Kind         domain.MachineKind
	IncludeDryer bool
}

type AdminAddTurnResult struct {
	PrimaryTurn domain.Turn
	DryerTurn   *domain.Turn
	Machine     domain.Machine
	Module      domain.Module
}

type AdminQueueService struct {
	store *db.Store
	sched domain.Schedule
	clock func() time.Time
}

func NewAdminQueueService(store *db.Store, sched domain.Schedule, clock func() time.Time) *AdminQueueService {
	if clock == nil {
		clock = time.Now
	}
	if sched.Loc == nil {
		sched = domain.NewSchedule(time.UTC)
	}
	return &AdminQueueService{
		store: store,
		sched: sched,
		clock: clock,
	}
}

func (s *AdminQueueService) AddTurn(ctx context.Context, actor domain.User, in AdminAddTurnInput) (AdminAddTurnResult, error) {
	if !isActiveAdmin(actor) {
		return AdminAddTurnResult{}, domain.ErrForbidden
	}
	if in.UserID <= 0 || in.ModuleID <= 0 || (in.Kind != domain.KindWasher && in.Kind != domain.KindDryer) {
		return AdminAddTurnResult{}, domain.ErrValidation
	}

	now := s.clock()
	var res AdminAddTurnResult

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		dbActor, err := requireActiveAdminInTx(ctx, q, actor.ID)
		if err != nil {
			return err
		}

		modRow, err := q.GetModuleByID(ctx, in.ModuleID)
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

		qHelper := NewQueueService(s.store, s.sched, s.clock)
		if _, err := qHelper.lockModuleAndResetInTx(ctx, q, now, []int64{washerRow.ID, dryerRow.ID}); err != nil {
			return err
		}
		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		washerRow, dryerRow, err = loadModuleMachines(ctx, q, modRow.ID)
		if err != nil {
			return err
		}

		targetUser, err := q.GetUserByID(ctx, in.UserID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get target user: %w", err)
		}
		if !targetUser.Active {
			return domain.ErrUserInactive
		}

		serviceDate := s.sched.ActiveServiceDate(now)
		sdParam := dateParam(serviceDate)
		nowUTC := now.UTC()

		var primaryID int64
		var dryerID *int64
		var primaryMachine db.Machine

		if in.Kind == domain.KindWasher {
			primaryMachine = washerRow
			maxWasherPos, err := q.MaxActiveQueuePosition(ctx, washerRow.ID)
			if err != nil {
				return fmt.Errorf("max washer pos: %w", err)
			}
			washerTurn, err := q.CreateTurn(ctx, db.CreateTurnParams{
				MachineID:            washerRow.ID,
				UserID:               targetUser.ID,
				LinkedTurnID:         nil,
				ServiceDate:          sdParam,
				QueuePosition:        maxWasherPos + 1,
				Status:               string(domain.StatusWaiting),
				CycleDurationMinutes: washerRow.CycleDurationMinutes,
				BypassWeeklyLimit:    true,
				CreatedByUserID:      dbActor.ID,
				RequestedAt:          nowUTC,
			})
			if err != nil {
				return fmt.Errorf("admin create washer turn: %w", err)
			}
			primaryID = washerTurn.ID

			if err := insertTurnEvent(ctx, q, &washerTurn.ID, washerRow.ID, &dbActor.ID, domain.EventTurnCreated, map[string]any{
				"kind":           "washer",
				"admin_override": true,
				"include_dryer":  in.IncludeDryer,
				"queue_position": washerTurn.QueuePosition,
			}, nowUTC); err != nil {
				return err
			}

			if in.IncludeDryer {
				maxDryerPos, err := q.MaxActiveQueuePosition(ctx, dryerRow.ID)
				if err != nil {
					return fmt.Errorf("max dryer pos: %w", err)
				}
				dryerTurn, err := q.CreateTurn(ctx, db.CreateTurnParams{
					MachineID:            dryerRow.ID,
					UserID:               targetUser.ID,
					LinkedTurnID:         &washerTurn.ID,
					ServiceDate:          sdParam,
					QueuePosition:        maxDryerPos + 1,
					Status:               string(domain.StatusWaiting),
					CycleDurationMinutes: dryerRow.CycleDurationMinutes,
					BypassWeeklyLimit:    true,
					CreatedByUserID:      dbActor.ID,
					RequestedAt:          nowUTC,
				})
				if err != nil {
					return fmt.Errorf("admin create linked dryer turn: %w", err)
				}
				dryerID = &dryerTurn.ID

				if err := insertTurnEvent(ctx, q, &dryerTurn.ID, dryerRow.ID, &dbActor.ID, domain.EventTurnCreated, map[string]any{
					"kind":           "dryer",
					"admin_override": true,
					"linked_washer":  washerTurn.ID,
					"queue_position": dryerTurn.QueuePosition,
				}, nowUTC); err != nil {
					return err
				}
			}
		} else {
			primaryMachine = dryerRow
			maxDryerPos, err := q.MaxActiveQueuePosition(ctx, dryerRow.ID)
			if err != nil {
				return fmt.Errorf("max standalone dryer pos: %w", err)
			}
			dryerTurn, err := q.CreateTurn(ctx, db.CreateTurnParams{
				MachineID:            dryerRow.ID,
				UserID:               targetUser.ID,
				LinkedTurnID:         nil,
				ServiceDate:          sdParam,
				QueuePosition:        maxDryerPos + 1,
				Status:               string(domain.StatusWaiting),
				CycleDurationMinutes: dryerRow.CycleDurationMinutes,
				BypassWeeklyLimit:    true,
				CreatedByUserID:      dbActor.ID,
				RequestedAt:          nowUTC,
			})
			if err != nil {
				return fmt.Errorf("admin create standalone dryer turn: %w", err)
			}
			primaryID = dryerTurn.ID

			if err := insertTurnEvent(ctx, q, &dryerTurn.ID, dryerRow.ID, &dbActor.ID, domain.EventTurnCreated, map[string]any{
				"kind":           "dryer",
				"standalone":     true,
				"admin_override": true,
				"queue_position": dryerTurn.QueuePosition,
			}, nowUTC); err != nil {
				return err
			}
		}

		if err := qHelper.promoteModuleInTx(ctx, q, now, modRow.ID); err != nil {
			return err
		}

		primaryFinal, err := q.GetTurnByID(ctx, primaryID)
		if err != nil {
			return fmt.Errorf("reload primary admin turn: %w", err)
		}
		var dryerDomain *domain.Turn
		if dryerID != nil {
			df, err := q.GetTurnByID(ctx, *dryerID)
			if err != nil {
				return fmt.Errorf("reload dryer admin turn: %w", err)
			}
			d := qHelper.dbTurnToDomain(df)
			dryerDomain = &d
		}

		res = AdminAddTurnResult{
			PrimaryTurn: qHelper.dbTurnToDomain(primaryFinal),
			DryerTurn:   dryerDomain,
			Machine:     dbMachineToDomain(primaryMachine),
			Module:      dbModuleToDomain(modRow),
		}
		return nil
	})
	if err != nil {
		return AdminAddTurnResult{}, err
	}
	return res, nil
}

func (s *AdminQueueService) ReorderQueue(ctx context.Context, actor domain.User, machineID int64, orderedTurnIDs []int64) error {
	if !isActiveAdmin(actor) {
		return domain.ErrForbidden
	}
	if machineID <= 0 {
		return domain.ErrValidation
	}

	now := s.clock()
	return s.store.InTx(ctx, func(q *db.Queries) error {
		dbActor, err := requireActiveAdminInTx(ctx, q, actor.ID)
		if err != nil {
			return err
		}

		machineRow, err := q.GetMachineByID(ctx, machineID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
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

		activeRows, err := q.ListActiveTurnsByMachine(ctx, machineID)
		if err != nil {
			return fmt.Errorf("list active turns for reorder: %w", err)
		}

		type unstartedTurnInfo struct {
			oldIdx    int
			oldStatus string
		}

		var runningRow *db.Turn
		unstarted := make(map[int64]unstartedTurnInfo, len(activeRows))
		unstartedIdx := 0
		for i := range activeRows {
			r := activeRows[i]
			if r.Status == string(domain.StatusRunning) {
				runningRow = &r
				continue
			}
			if r.Status == string(domain.StatusWaiting) || r.Status == string(domain.StatusReady) {
				unstarted[r.ID] = unstartedTurnInfo{
					oldIdx:    unstartedIdx,
					oldStatus: r.Status,
				}
				unstartedIdx++
			}
		}

		if len(orderedTurnIDs) != len(unstarted) {
			return fmt.Errorf("%w: ordered_turn_ids length mismatch", domain.ErrValidation)
		}
		seen := make(map[int64]struct{}, len(orderedTurnIDs))
		for _, id := range orderedTurnIDs {
			if _, ok := unstarted[id]; !ok {
				return fmt.Errorf("%w: turn %d is not reorderable on machine %d", domain.ErrValidation, id, machineID)
			}
			if _, dup := seen[id]; dup {
				return fmt.Errorf("%w: duplicate turn id %d", domain.ErrValidation, id)
			}
			seen[id] = struct{}{}
		}

		if len(unstarted) == 0 {
			return nil
		}

		if _, err := q.DemoteReadyTurnsOnMachine(ctx, machineID); err != nil {
			return fmt.Errorf("demote ready turns on machine: %w", err)
		}

		startPos := int32(1)
		if runningRow != nil {
			startPos = runningRow.QueuePosition + 1
		}

		nowUTC := now.UTC()
		for idx, turnID := range orderedTurnIDs {
			newPos := startPos + int32(idx)
			rows, err := q.UpdateTurnQueuePosition(ctx, db.UpdateTurnQueuePositionParams{
				ID:            turnID,
				QueuePosition: newPos,
			})
			if err != nil {
				return fmt.Errorf("update queue position for turn %d: %w", turnID, err)
			}
			if rows == 0 {
				return domain.ErrConflict
			}
		}

		if err := qHelper.promoteModuleInTx(ctx, q, now, machineRow.ModuleID); err != nil {
			return err
		}

		postRows, err := q.ListActiveTurnsByMachine(ctx, machineID)
		if err != nil {
			return fmt.Errorf("list active turns after reorder: %w", err)
		}
		postStatusByID := make(map[int64]string, len(postRows))
		for _, r := range postRows {
			postStatusByID[r.ID] = r.Status
		}

		for idx, turnID := range orderedTurnIDs {
			info := unstarted[turnID]
			postStatus := postStatusByID[turnID]
			if info.oldIdx != idx || info.oldStatus != postStatus {
				if _, err := q.CancelPendingSwapsForTurn(ctx, db.CancelPendingSwapsForTurnParams{
					TurnID:     turnID,
					ResolvedAt: &nowUTC,
				}); err != nil {
					return fmt.Errorf("cancel swaps for reordered turn %d: %w", turnID, err)
				}
			}
		}

		if err := insertTurnEvent(ctx, q, nil, machineID, &dbActor.ID, domain.EventQueueReordered, map[string]any{
			"ordered_turn_ids": orderedTurnIDs,
		}, nowUTC); err != nil {
			return err
		}

		return nil
	})
}

func (s *AdminQueueService) ToggleMachine(ctx context.Context, actor domain.User, machineID int64, enabled bool) (domain.Machine, error) {
	if !isActiveAdmin(actor) {
		return domain.Machine{}, domain.ErrForbidden
	}
	if machineID <= 0 {
		return domain.Machine{}, domain.ErrNotFound
	}

	now := s.clock()
	var out domain.Machine

	err := s.store.InTx(ctx, func(q *db.Queries) error {
		dbActor, err := requireActiveAdminInTx(ctx, q, actor.ID)
		if err != nil {
			return err
		}

		machineRow, err := q.GetMachineByID(ctx, machineID)
		if err != nil {
			if db.IsNotFound(err) {
				return domain.ErrNotFound
			}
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

		updated, err := q.UpdateMachineEnabled(ctx, db.UpdateMachineEnabledParams{
			ID:      machineID,
			Enabled: enabled,
		})
		if err != nil {
			return fmt.Errorf("toggle machine: %w", err)
		}

		if enabled {
			if err := qHelper.promoteModuleInTx(ctx, q, now, machineRow.ModuleID); err != nil {
				return err
			}
		}

		if err := insertTurnEvent(ctx, q, nil, machineID, &dbActor.ID, domain.EventMachineToggled, map[string]any{
			"enabled": enabled,
		}, now.UTC()); err != nil {
			return err
		}

		out = dbMachineToDomain(updated)
		return nil
	})
	if err != nil {
		return domain.Machine{}, err
	}
	return out, nil
}

func requireActiveAdminInTx(ctx context.Context, q *db.Queries, actorID int64) (db.User, error) {
	dbActor, err := q.GetUserByID(ctx, actorID)
	if err != nil {
		if db.IsNotFound(err) {
			return db.User{}, domain.ErrForbidden
		}
		return db.User{}, fmt.Errorf("get admin actor: %w", err)
	}
	if dbActor.Role != string(domain.RoleAdmin) || !dbActor.Active {
		return db.User{}, domain.ErrForbidden
	}
	return dbActor, nil
}
