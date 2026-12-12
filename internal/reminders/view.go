package reminders

import (
	"fmt"
	"time"
)

// ScheduleSummary describes a reminder's schedule and its next due time in one
// line, as the model's schedule tools report it.
func ScheduleSummary(reminder Reminder) string {
	due := reminder.NextDueAt.Format(time.RFC3339)

	switch reminder.Schedule.Type {
	case ScheduleTypeOneShot:
		return fmt.Sprintf("once at %s", due)
	case ScheduleTypeIntervalDays, ScheduleTypeIntervalWeeks, ScheduleTypeWeekdays, ScheduleTypeMonthly:
		return fmt.Sprintf("%s, next at %s", ScheduleConfig(reminder.Schedule), due)
	default:
		return due
	}
}

// ScheduleConfig describes how a schedule repeats, without any due time:
// "once", "every 2 day(s)", "on Monday, Friday at 09:00 (Europe/Berlin)". It is
// empty for an unknown schedule type.
func ScheduleConfig(schedule Schedule) string {
	switch schedule.Type {
	case ScheduleTypeOneShot:
		return "once"
	case ScheduleTypeIntervalDays:
		return fmt.Sprintf("every %d day(s)", schedule.IntervalValue)
	case ScheduleTypeIntervalWeeks:
		return fmt.Sprintf("every %d week(s)", schedule.IntervalValue)
	case ScheduleTypeWeekdays:
		return fmt.Sprintf("on %s at %s (%s)", weekdaySummary(schedule.WeekdayMask), formatMinutes(schedule.TimeOfDayMinutes), schedule.Timezone)
	case ScheduleTypeMonthly:
		return fmt.Sprintf("monthly on day %d at %s (%s)", schedule.DayOfMonth, formatMinutes(schedule.TimeOfDayMinutes), schedule.Timezone)
	default:
		return ""
	}
}

func weekdaySummary(mask WeekdayMask) string {
	names := make([]string, 0, 7)
	for _, day := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
		if mask.Has(day) {
			names = append(names, day.String())
		}
	}

	return stringsJoin(names, ", ")
}

func formatMinutes(minutes int) string {
	hours := minutes / 60
	mins := minutes % 60

	return fmt.Sprintf("%02d:%02d", hours, mins)
}

func stringsJoin(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	result := parts[0]
	for _, part := range parts[1:] {
		result += sep + part
	}

	return result
}
