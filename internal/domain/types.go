package domain

import (
	"errors"
	"time"
)

type MachineKind string

const (
	KindWasher MachineKind = "washer"
	KindDryer  MachineKind = "dryer"
)

type TurnStatus string

const (
	StatusWaiting   TurnStatus = "waiting"
	StatusReady     TurnStatus = "ready"
	StatusRunning   TurnStatus = "running"
	StatusCompleted TurnStatus = "completed"
	StatusCancelled TurnStatus = "cancelled"
	StatusExpired   TurnStatus = "expired"
)

type CloseReason string

const (
	CloseOwnerReleased     CloseReason = "owner_released"
	CloseTakenOverByNext   CloseReason = "taken_over_by_next"
	CloseAdminCompleted    CloseReason = "admin_completed"
	CloseOwnerCancelled    CloseReason = "owner_cancelled"
	CloseAdminCancelled    CloseReason = "admin_cancelled"
	CloseCascadeFromWasher CloseReason = "cascade_from_washer"
	CloseDailyReset        CloseReason = "daily_reset"
)

type UserRole string

const (
	RoleResident UserRole = "resident"
	RoleAdmin    UserRole = "admin"
)

type SwapStatus string

const (
	SwapPending   SwapStatus = "pending"
	SwapAccepted  SwapStatus = "accepted"
	SwapRejected  SwapStatus = "rejected"
	SwapCancelled SwapStatus = "cancelled"
)

type EventType string

const (
	EventTurnCreated    EventType = "turn_created"
	EventTurnReady      EventType = "turn_ready"
	EventTurnStarted    EventType = "turn_started"
	EventTurnReleased   EventType = "turn_released"
	EventTurnTakenOver  EventType = "turn_taken_over"
	EventTurnCancelled  EventType = "turn_cancelled"
	EventTurnExpired    EventType = "turn_expired"
	EventQueueReordered EventType = "queue_reordered"
	EventSwapRequested  EventType = "swap_requested"
	EventSwapAccepted   EventType = "swap_accepted"
	EventSwapRejected   EventType = "swap_rejected"
	EventNudgeSent      EventType = "nudge_sent"
	EventMachineToggled EventType = "machine_toggled"
)

type TimerKind string

const (
	TimerNone         TimerKind = "none"
	TimerWaitingStart TimerKind = "waiting_start"
	TimerElapsed      TimerKind = "elapsed"
	TimerOvertime     TimerKind = "overtime"
)

const NudgeCooldown = 5 * time.Minute

var (
	ErrOutsideOperatingDays       = errors.New("outside operating days (Monday to Friday)")
	ErrBookingClosed              = errors.New("booking window is closed")
	ErrCutoffExceeded             = errors.New("estimated start time exceeds 19:59 booking cutoff")
	ErrMachineDisabled            = errors.New("machine is currently disabled")
	ErrDryerDirectBookingForbidden = errors.New("residents cannot book dryer directly")
	ErrWeeklyQuotaExceeded        = errors.New("weekly washer limit reached")
	ErrAlreadyQueuedOnMachine     = errors.New("user already has an active turn on this machine")
	ErrInvalidTransition          = errors.New("invalid turn state transition")
	ErrMachineNotOpenYet          = errors.New("machine cannot start before 08:00")
	ErrNotInOvertime              = errors.New("current turn is not in overtime")
	ErrNudgeCooldown              = errors.New("nudge cooldown active")
	ErrForbidden                  = errors.New("action forbidden")
	ErrNotFound                   = errors.New("resource not found")
	ErrConflict                   = errors.New("state conflict")
	ErrValidation                 = errors.New("validation failed")
	ErrUserInactive               = errors.New("user account is inactive")
	ErrSwapNotEligible            = errors.New("turns are not eligible for swap")
	ErrInvalidCredentials         = errors.New("invalid email or password")
)

type Module struct {
	ID        int64
	Slug      string
	Name      string
	CreatedAt time.Time
}

type Machine struct {
	ID                   int64
	ModuleID             int64
	Kind                 MachineKind
	Name                 string
	Enabled              bool
	CycleDurationMinutes int
}

type User struct {
	ID        int64
	ModuleID  int64
	Name      string
	Email     string
	Room      string
	Phone     string
	Role      UserRole
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (u User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

type TimeWindow struct {
	Start time.Time
	End   time.Time
}
