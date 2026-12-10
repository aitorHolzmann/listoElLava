package domain

import (
	"slices"
	"time"
)

const (
	DailyResetHour    = 6
	MachineOpenHour   = 8
	BookingCutoffHour = 20
)

type Schedule struct {
	Loc *time.Location
}

func NewSchedule(loc *time.Location) Schedule {
	if loc == nil {
		loc = time.UTC
	}
	return Schedule{Loc: loc}
}

// ActiveServiceDate returns the operating date (00:00 in Loc) active at now.
// Before 06:00 local time, turns from the previous calendar day remain active
// until the 06:00 daily reset transitions them to expired.
func (s Schedule) ActiveServiceDate(now time.Time) time.Time {
	local := now.In(s.Loc)
	if local.Hour() < DailyResetHour {
		local = local.AddDate(0, 0, -1)
	}
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, s.Loc)
}

// ResetTimeFor returns the 06:00 reset instant corresponding to ActiveServiceDate(now).
func (s Schedule) ResetTimeFor(now time.Time) time.Time {
	sd := s.ActiveServiceDate(now)
	return time.Date(sd.Year(), sd.Month(), sd.Day(), DailyResetHour, 0, 0, 0, s.Loc)
}

// DayOpen returns 08:00 local time for serviceDate.
func (s Schedule) DayOpen(serviceDate time.Time) time.Time {
	sd := serviceDate.In(s.Loc)
	return time.Date(sd.Year(), sd.Month(), sd.Day(), MachineOpenHour, 0, 0, 0, s.Loc)
}

// BookingCutoff returns 20:00 local time for serviceDate (bookings require est_start < 20:00).
func (s Schedule) BookingCutoff(serviceDate time.Time) time.Time {
	sd := serviceDate.In(s.Loc)
	return time.Date(sd.Year(), sd.Month(), sd.Day(), BookingCutoffHour, 0, 0, 0, s.Loc)
}

// IsBookingWindowOpen reports whether residents may book on Mon–Fri from 06:00 onward.
func (s Schedule) IsBookingWindowOpen(now time.Time) bool {
	local := now.In(s.Loc)
	wd := local.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return local.Hour() >= DailyResetHour
}

// IsMachineOpen reports whether physical machine start (>= 08:00) is open for serviceDate.
func (s Schedule) IsMachineOpen(now time.Time, serviceDate time.Time) bool {
	return !now.In(s.Loc).Before(s.DayOpen(serviceDate))
}

// IsBeforeBookingCutoff reports whether estimatedStart is strictly before 20:00 (i.e. <= 19:59).
func (s Schedule) IsBeforeBookingCutoff(serviceDate time.Time, estimatedStart time.Time) bool {
	return estimatedStart.In(s.Loc).Before(s.BookingCutoff(serviceDate))
}

// WeekBounds returns the Monday and Friday dates (00:00 in Loc) of the calendar week
// containing ActiveServiceDate(now).
func (s Schedule) WeekBounds(now time.Time) (time.Time, time.Time) {
	sd := s.ActiveServiceDate(now)
	offset := (int(sd.Weekday()) + 6) % 7 // Monday = 0, ..., Sunday = 6
	monday := sd.AddDate(0, 0, -offset)
	friday := monday.AddDate(0, 0, 4)
	return monday, friday
}

// EstimateQueue computes live start/end windows for active washer and dryer turns.
func (s Schedule) EstimateQueue(
	now time.Time,
	serviceDate time.Time,
	washerTurns []Turn,
	dryerTurns []Turn,
) (map[int64]TimeWindow, map[int64]TimeWindow) {
	localNow := now.In(s.Loc)
	cursor := maxTime(localNow, s.DayOpen(serviceDate))

	washerEst := make(map[int64]TimeWindow, len(washerTurns))
	activeWashers := sortActiveTurns(washerTurns)
	var prevWasherEnd time.Time
	for i, turn := range activeWashers {
		w := estimateSingle(localNow, cursor, prevWasherEnd, i == 0, turn)
		washerEst[turn.ID] = w
		prevWasherEnd = w.End
	}

	dryerEst := make(map[int64]TimeWindow, len(dryerTurns))
	activeDryers := sortActiveTurns(dryerTurns)
	var prevDryerEnd time.Time
	for i, turn := range activeDryers {
		var w TimeWindow
		switch turn.Status {
		case StatusRunning:
			w = estimateRunning(localNow, turn)
		case StatusReady:
			w = TimeWindow{Start: cursor, End: cursor.Add(turn.CycleDuration())}
		default: // StatusWaiting
			base := cursor
			if i > 0 {
				base = maxTime(base, prevDryerEnd)
			}
			if turn.LinkedTurnID != nil {
				if linkedWin, ok := washerEst[*turn.LinkedTurnID]; ok {
					base = maxTime(base, linkedWin.End)
				}
			}
			w = TimeWindow{Start: base, End: base.Add(turn.CycleDuration())}
		}
		dryerEst[turn.ID] = w
		prevDryerEnd = w.End
	}

	return washerEst, dryerEst
}

// EstimateNextWasherStart returns the estimated start time for a newly appended washer turn.
func (s Schedule) EstimateNextWasherStart(now time.Time, serviceDate time.Time, washerTurns []Turn) time.Time {
	localNow := now.In(s.Loc)
	cursor := maxTime(localNow, s.DayOpen(serviceDate))
	activeWashers := sortActiveTurns(washerTurns)
	if len(activeWashers) == 0 {
		return cursor
	}
	washerEst, _ := s.EstimateQueue(localNow, serviceDate, activeWashers, nil)
	last := activeWashers[len(activeWashers)-1]
	return maxTime(cursor, washerEst[last.ID].End)
}

func sortActiveTurns(turns []Turn) []Turn {
	active := make([]Turn, 0, len(turns))
	for _, t := range turns {
		if t.IsActive() {
			active = append(active, t)
		}
	}
	slices.SortFunc(active, func(a, b Turn) int {
		if a.QueuePosition != b.QueuePosition {
			return a.QueuePosition - b.QueuePosition
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return active
}

func estimateSingle(localNow, cursor, prevEnd time.Time, isFirst bool, turn Turn) TimeWindow {
	switch turn.Status {
	case StatusRunning:
		return estimateRunning(localNow, turn)
	case StatusReady:
		return TimeWindow{Start: cursor, End: cursor.Add(turn.CycleDuration())}
	default: // StatusWaiting
		start := cursor
		if !isFirst {
			start = maxTime(start, prevEnd)
		}
		return TimeWindow{Start: start, End: start.Add(turn.CycleDuration())}
	}
}

func estimateRunning(localNow time.Time, turn Turn) TimeWindow {
	start := localNow
	if turn.StartedAt != nil {
		start = turn.StartedAt.In(localNow.Location())
	}
	end := maxTime(start.Add(turn.CycleDuration()), localNow)
	return TimeWindow{Start: start, End: end}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
