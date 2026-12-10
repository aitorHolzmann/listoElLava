package domain

import (
	"fmt"
	"strings"
	"time"
)

type BookingCheck struct {
	Now               time.Time
	ServiceDate       time.Time
	Schedule          Schedule
	User              User
	Washer            Machine
	WeeklyWashCount   int
	HasActiveOnWasher bool
	ActiveWasherQueue []Turn
}

// CanResidentBook validates all pure domain preconditions for a resident booking Lavarropas.
func CanResidentBook(in BookingCheck) error {
	if !in.User.Active {
		return ErrUserInactive
	}
	if in.Washer.Kind != KindWasher {
		return ErrDryerDirectBookingForbidden
	}
	if in.User.ModuleID != in.Washer.ModuleID {
		return ErrForbidden
	}
	if !in.Washer.Enabled {
		return ErrMachineDisabled
	}
	if !in.Schedule.IsBookingWindowOpen(in.Now) {
		wd := in.Now.In(in.Schedule.Loc).Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			return ErrOutsideOperatingDays
		}
		return ErrBookingClosed
	}
	if in.HasActiveOnWasher {
		return ErrAlreadyQueuedOnMachine
	}
	if in.WeeklyWashCount > 0 {
		return ErrWeeklyQuotaExceeded
	}
	nextStart := in.Schedule.EstimateNextWasherStart(in.Now, in.ServiceDate, in.ActiveWasherQueue)
	if !in.Schedule.IsBeforeBookingCutoff(in.ServiceDate, nextStart) {
		return ErrCutoffExceeded
	}
	return nil
}

// CanSwapTurns checks whether two turns may enter or complete a resident swap.
func CanSwapTurns(machine Machine, requester Turn, target Turn) error {
	if machine.Kind != KindWasher {
		return ErrSwapNotEligible
	}
	if requester.ID == target.ID || requester.UserID == target.UserID {
		return ErrSwapNotEligible
	}
	if requester.MachineID != machine.ID || target.MachineID != machine.ID {
		return ErrSwapNotEligible
	}
	if !sameCalendarDate(requester.ServiceDate, target.ServiceDate) {
		return ErrSwapNotEligible
	}
	if !isUnstartedStatus(requester.Status) || !isUnstartedStatus(target.Status) {
		return ErrSwapNotEligible
	}
	return nil
}

func isUnstartedStatus(s TurnStatus) bool {
	return s == StatusWaiting || s == StatusReady
}

func sameCalendarDate(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// FormatPublicLabel formats the strict public privacy identity: "Name (Room)".
func FormatPublicLabel(name, room string) string {
	n := strings.TrimSpace(name)
	r := strings.TrimSpace(room)
	if r == "" {
		return n
	}
	return fmt.Sprintf("%s (%s)", n, r)
}
