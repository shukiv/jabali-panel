package cronvalidate

import (
	"fmt"
	"strings"

	"github.com/robfig/cron/v3"
)

// starBit is robfig/cron's marker for fields written as * or ? (without a
// step greater than one). It is deliberately local because cron keeps it private.
const starBit uint64 = 1 << 63

var systemdWeekdays = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// CronToSystemdCalendars renders a five-field cron schedule as systemd
// OnCalendar expressions. Cron uses OR when both day fields are restricted,
// so those schedules require two calendar expressions.
func CronToSystemdCalendars(expr string) ([]string, error) {
	if err := ValidateSchedule(expr); err != nil {
		return nil, fmt.Errorf("validate cron schedule: %w", err)
	}
	parsed, err := cronScheduleParser().Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("parse cron schedule: %w", err)
	}
	spec, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("unexpected cron schedule type %T", parsed)
	}

	minute := renderField(spec.Minute, 0, 59, nil)
	hour := renderField(spec.Hour, 0, 23, nil)
	dom := renderField(spec.Dom, 1, 31, nil)
	month := renderField(spec.Month, 1, 12, nil)
	// systemd numbers weekdays Monday first, while cron numbers Sunday as 0.
	dow := renderWeekdays(spec.Dow)
	dateAndTime := fmt.Sprintf("*-%s-%s %s:%s:00", month, dom, hour, minute)
	calendars := []string{dateAndTime}
	// robfig treats a stepped field like */2 as restricted, so restricted DOM
	// and DOW are OR-ed. Vixie/cronie treat a field starting with * as a star
	// and AND them; we keep robfig's meaning, as the panel has always validated and shown it.
	if spec.Dom&starBit == 0 && spec.Dow&starBit == 0 {
		weekdayCalendar := "*-" + month + "-* " + hour + ":" + minute + ":00"
		if dow != "*" {
			weekdayCalendar = dow + " " + weekdayCalendar
		}
		calendars = []string{weekdayCalendar, dateAndTime}
	} else if dow != "*" {
		calendars[0] = dow + " " + dateAndTime
	}
	for _, cal := range calendars {
		for _, r := range cal {
			if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || strings.ContainsRune("*,.:- ", r)) {
				return nil, fmt.Errorf("rendered calendar contains invalid character %q", r)
			}
		}
	}
	return calendars, nil
}

func renderWeekdays(bits uint64) string {
	values := make([]int, 0, 7)
	for _, day := range []int{1, 2, 3, 4, 5, 6, 0} {
		if bits&(uint64(1)<<day) != 0 {
			values = append(values, day)
		}
	}
	if len(values) == 7 {
		return "*"
	}
	return renderValues(values, func(v int) string { return systemdWeekdays[v] })
}

func renderField(bits uint64, min, max int, name func(int) string) string {
	values := make([]int, 0, max-min+1)
	for value := min; value <= max; value++ {
		if bits&(uint64(1)<<value) != 0 {
			values = append(values, value)
		}
	}
	if len(values) == max-min+1 {
		return "*"
	}
	if name == nil {
		name = func(v int) string { return fmt.Sprint(v) }
	}
	return renderValues(values, name)
}

func renderValues(values []int, format func(int) string) string {
	parts := make([]string, 0, len(values))
	for i := 0; i < len(values); {
		j := i + 1
		for j < len(values) && values[j] == values[j-1]+1 {
			j++
		}
		if j-i >= 3 {
			parts = append(parts, format(values[i])+".."+format(values[j-1]))
		} else {
			for k := i; k < j; k++ {
				parts = append(parts, format(values[k]))
			}
		}
		i = j
	}
	return strings.Join(parts, ",")
}
