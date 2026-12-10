package domain_test

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
)

func mustBA(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	if err != nil {
		t.Fatalf("load BA timezone: %v", err)
	}
	return loc
}

func baTime(t *testing.T, year int, month time.Month, day, hour, min int) time.Time {
	t.Helper()
	return time.Date(year, month, day, hour, min, 0, 0, mustBA(t))
}

func TestSchedule_OperatingWindowAndServiceDate(t *testing.T) {
	sched := domain.NewSchedule(mustBA(t))

	tests := []struct {
		name            string
		now             time.Time
		wantBookingOpen bool
		wantMachineOpen bool
		wantServiceDay  string
	}{
		{
			name:            "monday 05:59 before daily reset belongs to sunday and booking closed",
			now:             baTime(t, 2026, time.May, 11, 5, 59),
			wantBookingOpen: false,
			wantMachineOpen: true,
			wantServiceDay:  "2026-05-10",
		},
		{
			name:            "monday 06:00 opens booking and starts monday service date with machine closed until 08:00",
			now:             baTime(t, 2026, time.May, 11, 6, 0),
			wantBookingOpen: true,
			wantMachineOpen: false,
			wantServiceDay:  "2026-05-11",
		},
		{
			name:            "monday 07:59 machine still closed",
			now:             baTime(t, 2026, time.May, 11, 7, 59),
			wantBookingOpen: true,
			wantMachineOpen: false,
			wantServiceDay:  "2026-05-11",
		},
		{
			name:            "monday 08:00 machine opens",
			now:             baTime(t, 2026, time.May, 11, 8, 0),
			wantBookingOpen: true,
			wantMachineOpen: true,
			wantServiceDay:  "2026-05-11",
		},
		{
			name:            "friday 23:30 stays friday service date",
			now:             baTime(t, 2026, time.May, 15, 23, 30),
			wantBookingOpen: true,
			wantMachineOpen: true,
			wantServiceDay:  "2026-05-15",
		},
		{
			name:            "saturday 01:00 keeps friday service date before 06:00 reset but rejects resident booking",
			now:             baTime(t, 2026, time.May, 16, 1, 0),
			wantBookingOpen: false,
			wantMachineOpen: true,
			wantServiceDay:  "2026-05-15",
		},
		{
			name:            "saturday 06:00 advances service date for daily reset of friday leftovers",
			now:             baTime(t, 2026, time.May, 16, 6, 0),
			wantBookingOpen: false,
			wantMachineOpen: false,
			wantServiceDay:  "2026-05-16",
		},
		{
			name:            "sunday 12:00 rejects resident booking",
			now:             baTime(t, 2026, time.May, 17, 12, 0),
			wantBookingOpen: false,
			wantMachineOpen: true,
			wantServiceDay:  "2026-05-17",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sd := sched.ActiveServiceDate(tt.now)
			if got := sd.Format("2006-01-02"); got != tt.wantServiceDay {
				t.Errorf("ActiveServiceDate(%v) = %s, want %s", tt.now, got, tt.wantServiceDay)
			}
			if got := sched.IsBookingWindowOpen(tt.now); got != tt.wantBookingOpen {
				t.Errorf("IsBookingWindowOpen(%v) = %v, want %v", tt.now, got, tt.wantBookingOpen)
			}
			if got := sched.IsMachineOpen(tt.now, sd); got != tt.wantMachineOpen {
				t.Errorf("IsMachineOpen(%v) = %v, want %v", tt.now, got, tt.wantMachineOpen)
			}
		})
	}
}

func TestSchedule_EstimateQueue_SpecExamplesAndOvertime(t *testing.T) {
	sched := domain.NewSchedule(mustBA(t))
	serviceDate := baTime(t, 2026, time.May, 12, 0, 0) // Tuesday

	t.Run("spec example at 06:00 two residents washer plus linked dryer", func(t *testing.T) {
		now := baTime(t, 2026, time.May, 12, 6, 0)
		w1ID, w2ID := int64(1), int64(2)
		washers := []domain.Turn{
			{ID: w1ID, QueuePosition: 1, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
			{ID: w2ID, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
		}
		dryers := []domain.Turn{
			{ID: 11, LinkedTurnID: &w1ID, QueuePosition: 1, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
			{ID: 12, LinkedTurnID: &w2ID, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
		}

		wEst, dEst := sched.EstimateQueue(now, serviceDate, washers, dryers)

		assertWindow(t, "washer 1", wEst[1], baTime(t, 2026, time.May, 12, 8, 0), baTime(t, 2026, time.May, 12, 8, 45))
		assertWindow(t, "washer 2", wEst[2], baTime(t, 2026, time.May, 12, 8, 45), baTime(t, 2026, time.May, 12, 9, 30))
		assertWindow(t, "dryer 1", dEst[11], baTime(t, 2026, time.May, 12, 8, 45), baTime(t, 2026, time.May, 12, 9, 30))
		assertWindow(t, "dryer 2", dEst[12], baTime(t, 2026, time.May, 12, 9, 30), baTime(t, 2026, time.May, 12, 10, 15))
	})

	t.Run("running turn in overtime sets est_end to now so next starts immediately", func(t *testing.T) {
		started := baTime(t, 2026, time.May, 12, 8, 0)
		now := baTime(t, 2026, time.May, 12, 9, 5) // 20 min overtime
		w1ID := int64(1)
		washers := []domain.Turn{
			{ID: w1ID, QueuePosition: 1, Status: domain.StatusRunning, StartedAt: &started, CycleDurationMinutes: 45},
			{ID: 2, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
		}
		dryers := []domain.Turn{
			{ID: 11, LinkedTurnID: &w1ID, QueuePosition: 1, Status: domain.StatusWaiting, CycleDurationMinutes: 45},
		}

		wEst, dEst := sched.EstimateQueue(now, serviceDate, washers, dryers)

		assertWindow(t, "overtime washer 1", wEst[1], started, now)
		assertWindow(t, "next washer 2", wEst[2], now, baTime(t, 2026, time.May, 12, 9, 50))
		assertWindow(t, "linked dryer 1", dEst[11], now, baTime(t, 2026, time.May, 12, 9, 50))
	})

	t.Run("dryer waits for max of previous dryer end and own washer end", func(t *testing.T) {
		now := baTime(t, 2026, time.May, 12, 10, 0)
		w2ID := int64(2)
		startedDryer := baTime(t, 2026, time.May, 12, 9, 30)
		washers := []domain.Turn{
			{ID: w2ID, QueuePosition: 1, Status: domain.StatusReady, CycleDurationMinutes: 45}, // 10:00..10:45
		}
		dryers := []domain.Turn{
			{ID: 10, QueuePosition: 1, Status: domain.StatusRunning, StartedAt: &startedDryer, CycleDurationMinutes: 45}, // 09:30..10:15
			{ID: 12, LinkedTurnID: &w2ID, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45},      // max(10:15, 10:45) = 10:45
		}

		_, dEst := sched.EstimateQueue(now, serviceDate, washers, dryers)
		assertWindow(t, "dryer 2 waits for washer", dEst[12], baTime(t, 2026, time.May, 12, 10, 45), baTime(t, 2026, time.May, 12, 11, 30))
	})
}

func TestPolicy_CanResidentBook(t *testing.T) {
	sched := domain.NewSchedule(mustBA(t))
	washer := domain.Machine{ID: 1, ModuleID: 1, Kind: domain.KindWasher, Enabled: true, CycleDurationMinutes: 45}
	dryer := domain.Machine{ID: 2, ModuleID: 1, Kind: domain.KindDryer, Enabled: true, CycleDurationMinutes: 45}
	user := domain.User{ID: 10, ModuleID: 1, Role: domain.RoleResident, Active: true}
	serviceDate := baTime(t, 2026, time.May, 12, 0, 0)
	readyAt := baTime(t, 2026, time.May, 12, 19, 15)

	tests := []struct {
		name    string
		check   domain.BookingCheck
		wantErr error
	}{
		{
			name: "estimated start 19:59 is allowed",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 19, 59),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        user,
				Washer:      washer,
			},
			wantErr: nil,
		},
		{
			name: "estimated start 20:00 is rejected",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 20, 0),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        user,
				Washer:      washer,
			},
			wantErr: domain.ErrCutoffExceeded,
		},
		{
			name: "booking at 19:20 with queued turn pushing start to 20:05 is rejected",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 19, 20),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        user,
				Washer:      washer,
				ActiveWasherQueue: []domain.Turn{
					{ID: 1, QueuePosition: 1, Status: domain.StatusReady, ReadyAt: &readyAt, CycleDurationMinutes: 45},
				},
			},
			wantErr: domain.ErrCutoffExceeded,
		},
		{
			name: "disabled washer rejects resident booking",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 10, 0),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        user,
				Washer:      domain.Machine{ID: 1, ModuleID: 1, Kind: domain.KindWasher, Enabled: false, CycleDurationMinutes: 45},
			},
			wantErr: domain.ErrMachineDisabled,
		},
		{
			name: "direct dryer booking forbidden",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 10, 0),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        user,
				Washer:      dryer,
			},
			wantErr: domain.ErrDryerDirectBookingForbidden,
		},
		{
			name: "resident from another module forbidden",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 12, 10, 0),
				ServiceDate: serviceDate,
				Schedule:    sched,
				User:        domain.User{ID: 10, ModuleID: 2, Role: domain.RoleResident, Active: true},
				Washer:      washer,
			},
			wantErr: domain.ErrForbidden,
		},
		{
			name: "weekly quota >= 1 rejects booking",
			check: domain.BookingCheck{
				Now:             baTime(t, 2026, time.May, 12, 10, 0),
				ServiceDate:     serviceDate,
				Schedule:        sched,
				User:            user,
				Washer:          washer,
				WeeklyWashCount: 1,
			},
			wantErr: domain.ErrWeeklyQuotaExceeded,
		},
		{
			name: "saturday rejects booking",
			check: domain.BookingCheck{
				Now:         baTime(t, 2026, time.May, 16, 10, 0),
				ServiceDate: baTime(t, 2026, time.May, 16, 0, 0),
				Schedule:    sched,
				User:        user,
				Washer:      washer,
			},
			wantErr: domain.ErrOutsideOperatingDays,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := domain.CanResidentBook(tt.check)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("CanResidentBook() err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestTurn_TimersOvertimeAndPromotion(t *testing.T) {
	sched := domain.NewSchedule(mustBA(t))
	serviceDate := baTime(t, 2026, time.May, 12, 0, 0)
	washer := domain.Machine{ID: 1, ModuleID: 1, Kind: domain.KindWasher, Enabled: true, CycleDurationMinutes: 45}
	dryer := domain.Machine{ID: 2, ModuleID: 1, Kind: domain.KindDryer, Enabled: true, CycleDurationMinutes: 45}

	t.Run("washer cannot promote at 07:59 and promotes at 08:00", func(t *testing.T) {
		turn := domain.Turn{ID: 1, ServiceDate: serviceDate, Status: domain.StatusWaiting, CycleDurationMinutes: 45}
		if turn.CanPromoteToReady(baTime(t, 2026, time.May, 12, 7, 59), washer, true, nil, sched) {
			t.Fatal("washer promoted before 08:00")
		}
		if !turn.CanPromoteToReady(baTime(t, 2026, time.May, 12, 8, 0), washer, true, nil, sched) {
			t.Fatal("washer did not promote at 08:00")
		}
	})

	t.Run("linked dryer promotes only when washer is completed or overtime", func(t *testing.T) {
		wID := int64(1)
		started := baTime(t, 2026, time.May, 12, 8, 0)
		linkedDryer := domain.Turn{ID: 2, LinkedTurnID: &wID, ServiceDate: serviceDate, Status: domain.StatusWaiting, CycleDurationMinutes: 45}

		runningWasher := &domain.Turn{ID: wID, ServiceDate: serviceDate, Status: domain.StatusRunning, StartedAt: &started, CycleDurationMinutes: 45}
		if linkedDryer.CanPromoteToReady(baTime(t, 2026, time.May, 12, 8, 44), dryer, true, runningWasher, sched) {
			t.Fatal("linked dryer promoted while washer still mid-cycle")
		}
		if !linkedDryer.CanPromoteToReady(baTime(t, 2026, time.May, 12, 8, 45), dryer, true, runningWasher, sched) {
			t.Fatal("linked dryer did not promote when washer entered overtime")
		}

		completedWasher := &domain.Turn{ID: wID, ServiceDate: serviceDate, Status: domain.StatusCompleted, StartedAt: &started, CycleDurationMinutes: 45}
		if !linkedDryer.CanPromoteToReady(baTime(t, 2026, time.May, 12, 8, 30), dryer, true, completedWasher, sched) {
			t.Fatal("linked dryer did not promote when washer completed early")
		}

		disabledDryer := dryer
		disabledDryer.Enabled = false
		if linkedDryer.CanPromoteToReady(baTime(t, 2026, time.May, 12, 8, 50), disabledDryer, true, completedWasher, sched) {
			t.Fatal("disabled dryer should not promote to ready")
		}
	})

	t.Run("timers and overtime takeover", func(t *testing.T) {
		readyAt := baTime(t, 2026, time.May, 12, 8, 0)
		readyTurn := domain.Turn{ID: 1, Status: domain.StatusReady, ReadyAt: &readyAt, CycleDurationMinutes: 45}
		if got := readyTurn.TimerKind(baTime(t, 2026, time.May, 12, 8, 7)); got != domain.TimerWaitingStart {
			t.Fatalf("TimerKind = %v, want TimerWaitingStart", got)
		}
		if got := readyTurn.TimerDuration(baTime(t, 2026, time.May, 12, 8, 7)); got != 7*time.Minute {
			t.Fatalf("TimerDuration = %v, want 7m", got)
		}

		startedAt := baTime(t, 2026, time.May, 12, 8, 10)
		runningTurn := domain.Turn{ID: 1, MachineID: 1, UserID: 10, ServiceDate: serviceDate, QueuePosition: 1, Status: domain.StatusRunning, StartedAt: &startedAt, CycleDurationMinutes: 45}
		nextTurn := domain.Turn{ID: 2, MachineID: 1, UserID: 20, ServiceDate: serviceDate, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45}

		mid := baTime(t, 2026, time.May, 12, 8, 40)
		if runningTurn.IsOvertime(mid) {
			t.Fatal("should not be overtime at 30m")
		}
		if got := runningTurn.TimerKind(mid); got != domain.TimerElapsed {
			t.Fatalf("TimerKind = %v, want TimerElapsed", got)
		}
		if err := runningTurn.CanTakeOver(mid, nextTurn, washer, nil, sched); !errors.Is(err, domain.ErrNotInOvertime) {
			t.Fatalf("CanTakeOver mid-cycle err = %v, want ErrNotInOvertime", err)
		}

		over := baTime(t, 2026, time.May, 12, 9, 5) // 10m overtime (started 08:10 + 45m = 08:55)
		if !runningTurn.IsOvertime(over) {
			t.Fatal("should be overtime at 09:05")
		}
		if got := runningTurn.TimerKind(over); got != domain.TimerOvertime {
			t.Fatalf("TimerKind = %v, want TimerOvertime", got)
		}
		if got := runningTurn.TimerDuration(over); got != 10*time.Minute {
			t.Fatalf("overtime duration = %v, want 10m", got)
		}
		if err := runningTurn.CanTakeOver(over, nextTurn, washer, nil, sched); err != nil {
			t.Fatalf("CanTakeOver in overtime err = %v, want nil", err)
		}
	})

	t.Run("linked dryer takeover requires machine open and linked washer completed or overtime", func(t *testing.T) {
		prevDay := baTime(t, 2026, time.May, 11, 8, 0)
		runningDryer := domain.Turn{ID: 10, MachineID: 2, UserID: 10, ServiceDate: prevDay, QueuePosition: 1, Status: domain.StatusRunning, StartedAt: &prevDay, CycleDurationMinutes: 45}
		nextWasherID := int64(21)
		linkedNextDryer := domain.Turn{ID: 12, MachineID: 2, UserID: 20, LinkedTurnID: &nextWasherID, ServiceDate: serviceDate, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45}
		standaloneNextDryer := domain.Turn{ID: 13, MachineID: 2, UserID: 20, LinkedTurnID: nil, ServiceDate: serviceDate, QueuePosition: 2, Status: domain.StatusWaiting, CycleDurationMinutes: 45}

		disabledDryer := dryer
		disabledDryer.Enabled = false
		overAt0930 := baTime(t, 2026, time.May, 12, 9, 30)
		completedWasher := &domain.Turn{ID: nextWasherID, ServiceDate: serviceDate, Status: domain.StatusCompleted, CycleDurationMinutes: 45}

		if err := runningDryer.CanTakeOver(overAt0930, linkedNextDryer, disabledDryer, completedWasher, sched); !errors.Is(err, domain.ErrMachineDisabled) {
			t.Fatalf("disabled dryer err = %v, want ErrMachineDisabled", err)
		}

		beforeOpen := baTime(t, 2026, time.May, 12, 7, 59)
		if err := runningDryer.CanTakeOver(beforeOpen, linkedNextDryer, dryer, completedWasher, sched); !errors.Is(err, domain.ErrMachineNotOpenYet) {
			t.Fatalf("before 08:00 err = %v, want ErrMachineNotOpenYet", err)
		}

		if err := runningDryer.CanTakeOver(overAt0930, linkedNextDryer, dryer, nil, sched); !errors.Is(err, domain.ErrInvalidTransition) {
			t.Fatalf("nil linked washer err = %v, want ErrInvalidTransition", err)
		}

		readyWasher := &domain.Turn{ID: nextWasherID, ServiceDate: serviceDate, Status: domain.StatusReady, CycleDurationMinutes: 45}
		if err := runningDryer.CanTakeOver(overAt0930, linkedNextDryer, dryer, readyWasher, sched); !errors.Is(err, domain.ErrInvalidTransition) {
			t.Fatalf("ready linked washer err = %v, want ErrInvalidTransition", err)
		}

		wStarted := baTime(t, 2026, time.May, 12, 9, 0)
		midWasher := &domain.Turn{ID: nextWasherID, ServiceDate: serviceDate, Status: domain.StatusRunning, StartedAt: &wStarted, CycleDurationMinutes: 45}
		if err := runningDryer.CanTakeOver(overAt0930, linkedNextDryer, dryer, midWasher, sched); !errors.Is(err, domain.ErrInvalidTransition) {
			t.Fatalf("mid-cycle linked washer err = %v, want ErrInvalidTransition", err)
		}

		overtimeAt0945 := baTime(t, 2026, time.May, 12, 9, 45)
		if err := runningDryer.CanTakeOver(overtimeAt0945, linkedNextDryer, dryer, midWasher, sched); err != nil {
			t.Fatalf("overtime linked washer err = %v, want nil", err)
		}
		if err := runningDryer.CanTakeOver(overAt0930, linkedNextDryer, dryer, completedWasher, sched); err != nil {
			t.Fatalf("completed linked washer err = %v, want nil", err)
		}
		if err := runningDryer.CanTakeOver(overAt0930, standaloneNextDryer, dryer, nil, sched); err != nil {
			t.Fatalf("standalone dryer takeover err = %v, want nil", err)
		}
	})
}

func TestTurn_WeeklyQuotaCancelSwapAndPrivacy(t *testing.T) {
	sched := domain.NewSchedule(mustBA(t))
	washer := domain.Machine{ID: 1, ModuleID: 1, Kind: domain.KindWasher, Enabled: true, CycleDurationMinutes: 45}
	disabledDryer := domain.Machine{ID: 2, ModuleID: 1, Kind: domain.KindDryer, Enabled: false, CycleDurationMinutes: 45}

	mon, fri := sched.WeekBounds(baTime(t, 2026, time.May, 13, 14, 0)) // Wednesday May 13
	if mon.Format("2006-01-02") != "2026-05-11" || fri.Format("2006-01-02") != "2026-05-15" {
		t.Fatalf("WeekBounds = (%s, %s), want (2026-05-11, 2026-05-15)", mon.Format("2006-01-02"), fri.Format("2006-01-02"))
	}

	quotaCases := []struct {
		status domain.TurnStatus
		bypass bool
		want   bool
	}{
		{domain.StatusWaiting, false, true},
		{domain.StatusReady, false, true},
		{domain.StatusRunning, false, true},
		{domain.StatusCompleted, false, true},
		{domain.StatusCancelled, false, false},
		{domain.StatusExpired, false, false},
		{domain.StatusCompleted, true, false},
	}
	for _, tc := range quotaCases {
		turn := domain.Turn{Status: tc.status, BypassWeeklyLimit: tc.bypass}
		if got := turn.CountsTowardWeeklyQuota(); got != tc.want {
			t.Errorf("CountsTowardWeeklyQuota(%s, bypass=%v) = %v, want %v", tc.status, tc.bypass, got, tc.want)
		}
	}

	dryerTurn := domain.Turn{ID: 5, Status: domain.StatusWaiting}
	if err := dryerTurn.CanResidentCancel(disabledDryer); !errors.Is(err, domain.ErrMachineDisabled) {
		t.Fatalf("CanResidentCancel on disabled dryer = %v, want ErrMachineDisabled", err)
	}

	if got := domain.FormatPublicLabel("Juan", "Hab 12"); got != "Juan (Hab 12)" {
		t.Fatalf("FormatPublicLabel = %q, want %q", got, "Juan (Hab 12)")
	}

	sd := baTime(t, 2026, time.May, 12, 0, 0)
	t1 := domain.Turn{ID: 1, MachineID: 1, UserID: 10, ServiceDate: sd, Status: domain.StatusWaiting}
	t2 := domain.Turn{ID: 2, MachineID: 1, UserID: 20, ServiceDate: sd, Status: domain.StatusReady}
	if err := domain.CanSwapTurns(washer, t1, t2); err != nil {
		t.Fatalf("CanSwapTurns waiting+ready = %v, want nil", err)
	}
	tRunning := t2
	tRunning.Status = domain.StatusRunning
	if err := domain.CanSwapTurns(washer, t1, tRunning); !errors.Is(err, domain.ErrSwapNotEligible) {
		t.Fatalf("CanSwapTurns running = %v, want ErrSwapNotEligible", err)
	}
}

func assertWindow(t *testing.T, label string, got domain.TimeWindow, wantStart, wantEnd time.Time) {
	t.Helper()
	if !got.Start.Equal(wantStart) || !got.End.Equal(wantEnd) {
		t.Fatalf("%s = %s..%s, want %s..%s",
			label,
			got.Start.Format("15:04"), got.End.Format("15:04"),
			wantStart.Format("15:04"), wantEnd.Format("15:04"),
		)
	}
}
