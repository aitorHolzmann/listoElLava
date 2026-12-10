package domain

import "time"

type Turn struct {
	ID                   int64
	MachineID            int64
	UserID               int64
	LinkedTurnID         *int64
	ServiceDate          time.Time
	QueuePosition        int
	Status               TurnStatus
	CycleDurationMinutes int
	BypassWeeklyLimit    bool
	CreatedByUserID      int64
	ClosedByUserID       *int64
	CloseReason          *CloseReason
	RequestedAt          time.Time
	ReadyAt              *time.Time
	StartedAt            *time.Time
	FinishedAt           *time.Time
	CancelledAt          *time.Time
}

func (t Turn) IsActive() bool {
	return t.Status == StatusWaiting || t.Status == StatusReady || t.Status == StatusRunning
}

func (t Turn) IsTerminal() bool {
	return !t.IsActive()
}

func (t Turn) CycleDuration() time.Duration {
	if t.CycleDurationMinutes <= 0 {
		return 45 * time.Minute
	}
	return time.Duration(t.CycleDurationMinutes) * time.Minute
}

func (t Turn) CycleEndAt() (time.Time, bool) {
	if t.StartedAt == nil {
		return time.Time{}, false
	}
	return t.StartedAt.Add(t.CycleDuration()), true
}

func (t Turn) IsOvertime(now time.Time) bool {
	if t.Status != StatusRunning || t.StartedAt == nil {
		return false
	}
	return !now.Before(t.StartedAt.Add(t.CycleDuration()))
}

func (t Turn) TimerKind(now time.Time) TimerKind {
	switch t.Status {
	case StatusReady:
		return TimerWaitingStart
	case StatusRunning:
		if t.IsOvertime(now) {
			return TimerOvertime
		}
		return TimerElapsed
	default:
		return TimerNone
	}
}

func (t Turn) TimerDuration(now time.Time) time.Duration {
	var d time.Duration
	switch t.TimerKind(now) {
	case TimerWaitingStart:
		if t.ReadyAt != nil {
			d = now.Sub(*t.ReadyAt)
		}
	case TimerElapsed:
		if t.StartedAt != nil {
			d = now.Sub(*t.StartedAt)
		}
	case TimerOvertime:
		if endAt, ok := t.CycleEndAt(); ok {
			d = now.Sub(endAt)
		}
	default:
		return 0
	}
	if d < 0 {
		return 0
	}
	return d
}

func (t Turn) CountsTowardWeeklyQuota() bool {
	if t.BypassWeeklyLimit {
		return false
	}
	return t.Status == StatusWaiting ||
		t.Status == StatusReady ||
		t.Status == StatusRunning ||
		t.Status == StatusCompleted
}

// CanPromoteToReady checks whether a waiting turn can automatically become ready.
func (t Turn) CanPromoteToReady(
	now time.Time,
	machine Machine,
	isFirstActive bool,
	linkedWasher *Turn,
	sched Schedule,
) bool {
	if t.Status != StatusWaiting || !isFirstActive || !machine.Enabled {
		return false
	}
	if !sched.IsMachineOpen(now, t.ServiceDate) {
		return false
	}
	if machine.Kind == KindDryer && t.LinkedTurnID != nil {
		if linkedWasher == nil {
			return false
		}
		if linkedWasher.Status != StatusCompleted && !linkedWasher.IsOvertime(now) {
			return false
		}
	}
	return true
}

func (t Turn) CanResidentStart(now time.Time, machine Machine, sched Schedule) error {
	if !machine.Enabled {
		return ErrMachineDisabled
	}
	if t.Status != StatusReady {
		return ErrInvalidTransition
	}
	if !sched.IsMachineOpen(now, t.ServiceDate) {
		return ErrMachineNotOpenYet
	}
	return nil
}

func (t Turn) CanResidentCancel(machine Machine) error {
	if machine.Kind == KindDryer && !machine.Enabled {
		return ErrMachineDisabled
	}
	if t.Status != StatusWaiting && t.Status != StatusReady {
		return ErrInvalidTransition
	}
	return nil
}

func (t Turn) CanTakeOver(
	now time.Time,
	next Turn,
	machine Machine,
	nextLinkedWasher *Turn,
	sched Schedule,
) error {
	if !machine.Enabled {
		return ErrMachineDisabled
	}
	if !sched.IsMachineOpen(now, next.ServiceDate) {
		return ErrMachineNotOpenYet
	}
	if t.Status != StatusRunning || !t.IsOvertime(now) {
		return ErrNotInOvertime
	}
	if next.Status != StatusWaiting || next.MachineID != t.MachineID {
		return ErrInvalidTransition
	}
	if machine.Kind == KindDryer && next.LinkedTurnID != nil {
		if nextLinkedWasher == nil || (nextLinkedWasher.Status != StatusCompleted && !nextLinkedWasher.IsOvertime(now)) {
			return ErrInvalidTransition
		}
	}
	return nil
}
