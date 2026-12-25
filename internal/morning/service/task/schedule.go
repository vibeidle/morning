package task

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func validateSchedule(row model.Automation) error {
	if !slices.Contains([]string{"manual", "message", "event", "once", "interval", "cron"}, row.Trigger) {
		return errors.ErrInvalidArgument.New("Invalid task trigger")
	}
	if err := validateEventOptions(row); err != nil {
		return err
	}
	if row.Trigger != "once" && !row.At.IsZero() || row.Trigger != "interval" && row.EverySeconds != 0 || row.Trigger != "cron" && row.Cron != "" {
		return errors.ErrInvalidArgument.New("Schedule parameters must match the selected trigger")
	}
	switch row.Trigger {
	case "once":
		if row.At.IsZero() || row.At.Year() < 1 || row.At.Year() > 9999 {
			return errors.ErrInvalidArgument.New("Once trigger requires a valid at time")
		}
	case "interval":
		if row.EverySeconds <= 0 || row.EverySeconds > math.MaxInt64/int64(time.Second) {
			return errors.ErrInvalidArgument.New("Interval requires a positive everySeconds within duration range")
		}
	case "cron":
		if _, err := nextCron(row.Cron, time.Now()); err != nil {
			return err
		}
	}
	return nil
}

// nextCron accepts five fields in the service time zone, without TZ prefixes, seconds fields or descriptors.
func nextCron(spec string, after time.Time) (time.Time, error) {
	if len(strings.Fields(spec)) != 5 {
		return time.Time{}, errors.ErrInvalidArgument.New("Cron requires five fields in the service timezone")
	}
	parsed, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(spec)
	if err != nil {
		return time.Time{}, errors.ErrInvalidArgument.New("Invalid five-field cron expression")
	}
	next := parsed.Next(after.Local())
	if next.IsZero() {
		return next, errors.ErrInvalidArgument.New("Cron has no future occurrence")
	}
	return sqltype.NormalizeTime(next), nil
}

func scheduleChanged(c model.AutomationChanges) bool {
	return c.Trigger != nil || c.At != nil || c.EverySeconds != nil || c.Cron != nil || c.Enabled != nil
}

// resetSchedule recalculates only when users edit schedule fields; ordinary goal edits do not shift interval phase.
func resetSchedule(row *model.Automation, now time.Time) error {
	row.NextRunAt, row.ScheduleError = time.Time{}, ""
	if row.Trigger != "once" {
		row.OnceConsumedAt = nil
	}
	if !row.Enabled {
		return nil
	}
	row.OnceConsumedAt = nil
	switch row.Trigger {
	case "once":
		if !row.At.After(now) {
			return errors.ErrInvalidArgument.New("Enabled once trigger requires a future at time; use manual start to run now")
		}
		row.NextRunAt = row.At
	case "interval":
		row.NextRunAt = sqltype.NormalizeTime(now.Add(time.Duration(row.EverySeconds) * time.Second))
	case "cron":
		next, err := nextCron(row.Cron, now)
		if err != nil {
			return err
		}
		row.NextRunAt = next
	}
	return nil
}

// cronWindow returns the range between the two latest scheduled times, independent of last success or actual execution delay.
// It follows local calendar ticks, not fixed 24-hour days, and widens the search only for sparse schedules.
func cronWindow(spec string, now time.Time) (time.Time, time.Time, error) {
	schedule, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(spec)
	if err != nil {
		return time.Time{}, time.Time{}, errors.ErrInvalidArgument.New("Invalid cron expression")
	}
	for span := time.Hour; span <= 16*366*24*time.Hour; span *= 2 {
		var start, end time.Time
		for at := schedule.Next(now.Add(-span).Local()); !at.IsZero() && !at.After(now); at = schedule.Next(at) {
			start, end = end, at
		}
		if !start.IsZero() {
			return sqltype.NormalizeTime(start), sqltype.NormalizeTime(end), nil
		}
	}
	return time.Time{}, time.Time{}, errors.ErrInvalidArgument.New("Cron has no previous complete window")
}

// advanceSchedule consumes due schedules even when busy or failing, independently of model-execution success.
func advanceSchedule(row *model.Automation, now time.Time) error {
	row.ScheduleError = ""
	switch row.Trigger {
	case "once":
		row.Enabled, row.NextRunAt = false, time.Time{}
	case "interval":
		d := time.Duration(row.EverySeconds) * time.Second
		row.NextRunAt = sqltype.NormalizeTime(now.Add(d - now.Sub(row.NextRunAt)%d))
	case "cron":
		next, err := nextCron(row.Cron, now)
		if err != nil {
			return err
		}
		row.NextRunAt = next
	default:
		return errors.ErrInvalidArgument.New("Automation does not have a time trigger")
	}
	return nil
}

// ReconcileBotSchedule reconciles one enabled scheduled Automation when its owning Bot is re-enabled.
// Expired cron/interval rules advance nextRunAt to the next future occurrence; expired once rules are disabled with scheduleError.
func ReconcileBotSchedule(row *model.Automation, now time.Time) (bool, error) {
	now = sqltype.NormalizeTime(now)
	switch row.Trigger {
	case "once":
		if !row.At.After(now) || (!row.NextRunAt.IsZero() && !row.NextRunAt.After(now)) {
			row.Enabled = false
			row.NextRunAt = time.Time{}
			row.ScheduleError = "Expired while Bot was disabled; no catch-up run was started"
			return true, nil
		}
		row.NextRunAt = sqltype.NormalizeTime(row.At)
		row.ScheduleError = ""
		return false, nil
	case "interval":
		if row.NextRunAt.IsZero() {
			row.NextRunAt = sqltype.NormalizeTime(now.Add(time.Duration(row.EverySeconds) * time.Second))
			row.ScheduleError = ""
			return false, nil
		}
		if !row.NextRunAt.After(now) {
			if err := advanceSchedule(row, now); err != nil {
				return false, err
			}
		}
		return false, nil
	case "cron":
		if row.NextRunAt.IsZero() || !row.NextRunAt.After(now) {
			next, err := nextCron(row.Cron, now)
			if err != nil {
				return false, err
			}
			row.NextRunAt = next
			row.ScheduleError = ""
		}
		return false, nil
	default:
		return false, nil
	}
}

// initializeSchedules restores only future schedules at startup, explicitly skipping those missed during downtime.
func (s *Service) initializeSchedules(ctx context.Context) error {
	rows, err := s.store.ScheduledAutomations(ctx, time.Time{})
	if err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	for _, row := range rows {
		if err := validateSchedule(row); err != nil {
			return err
		}
		missed := !row.NextRunAt.IsZero() && !row.NextRunAt.After(now)
		if missed {
			if err := advanceSchedule(&row, now); err != nil {
				return err
			}
			row.ScheduleError = "Scheduled time was missed while the service was stopped; no catch-up run was started"
		} else if row.Trigger == "cron" || row.NextRunAt.IsZero() {
			if err := resetSchedule(&row, now); err != nil {
				return err
			}
		} else {
			continue
		}
		if err := s.store.UpdateAutomation(ctx, row.ID, map[string]any{"enabled": row.Enabled, "next_run_at": row.NextRunAt, "schedule_error": row.ScheduleError}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) scheduleLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			rows, err := s.store.ScheduledAutomations(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Scheduled automation scan failed")
				}
				continue
			}
			for _, row := range rows {
				if err := s.startTriggered(ctx, row.ID, true); err != nil && ctx.Err() == nil {
					xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(row.ID)), err).Msg("Scheduled automation could not start")
				}
			}
		}
	}
}
