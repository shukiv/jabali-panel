package cronvalidate

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func TestCronToSystemdCalendars(t *testing.T) {
	cases := []struct {
		expr string
		want []string
	}{
		{"*/15 * * * *", []string{"*-*-* *:0,15,30,45:00"}},
		{"0 9 * * 1-5", []string{"Mon..Fri *-*-* 9:0:00"}},
		{"0 9 1 * 1", []string{"Mon *-*-* 9:0:00", "*-*-1 9:0:00"}},
		{"0 0 * JAN *", []string{"*-1-* 0:0:00"}},
		{"0 0 * * 1-5/2", []string{"Mon,Wed,Fri *-*-* 0:0:00"}},
		{"0 0 * * */2", []string{"Tue,Thu,Sat,Sun *-*-* 0:0:00"}},
		{"0 0 */2 * 1", []string{"Mon *-*-* 0:0:00", "*-*-1,3,5,7,9,11,13,15,17,19,21,23,25,27,29,31 0:0:00"}},
		{"0 0 * * 0-6", []string{"*-*-* 0:0:00"}},
		{"0 0 1 * 0-6", []string{"*-*-* 0:0:00", "*-*-1 0:0:00"}},
		{"0 0 1 * 0,1,2,3,4,5,6", []string{"*-*-* 0:0:00", "*-*-1 0:0:00"}},
		{"0 0 * * 0-2", []string{"Mon,Tue,Sun *-*-* 0:0:00"}},
		{"0 0 * * ?", []string{"*-*-* 0:0:00"}},
		{"0 0 1/3 * *", []string{"*-*-1,4,7,10,13,16,19,22,25,28,31 0:0:00"}},
		{"0 0 * * 0", []string{"Sun *-*-* 0:0:00"}},
		{"0 0 * * MON-FRI", []string{"Mon..Fri *-*-* 0:0:00"}},
		{"0 0 * * 0,3", []string{"Wed,Sun *-*-* 0:0:00"}},
		{"0 0 1 JAN,MAR *", []string{"*-1,3-1 0:0:00"}},
		{"0 0 * */2 *", []string{"*-1,3,5,7,9,11-* 0:0:00"}},
		{"0 1-23/3 * * *", []string{"*-*-* 1,4,7,10,13,16,19,22:0:00"}},
		{"*/10 8-16 * * 1-5", []string{"Mon..Fri *-*-* 8..16:0,10,20,30,40,50:00"}},
		{"0 0 */3 * *", []string{"*-*-1,4,7,10,13,16,19,22,25,28,31 0:0:00"}},
		{"0 5 1,15 * 5", []string{"Fri *-*-* 5:0:00", "*-*-1,15 5:0:00"}},
		{"0 9 * * 0-5", []string{"Mon..Fri,Sun *-*-* 9:0:00"}},
		{"0 0 29 2 *", []string{"*-2-29 0:0:00"}},
		{"0 0 * * 1/2", []string{"Mon,Wed,Fri *-*-* 0:0:00"}},
		{"0 0 1 * 0", []string{"Sun *-*-* 0:0:00", "*-*-1 0:0:00"}},
		{"0 7 * * TUE-THU", []string{"Tue..Thu *-*-* 7:0:00"}},
		{"0 0 * * SAT,SUN", []string{"Sat,Sun *-*-* 0:0:00"}},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			got, err := CronToSystemdCalendars(tc.expr)
			if err != nil {
				t.Fatalf("CronToSystemdCalendars: %v", err)
			}
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCronCalendarEquivalence(t *testing.T) {
	inputs := []string{"*/15 * * * *", "0 9 * * 1-5", "0 9 1 * 1", "0 0 * JAN *", "0 0 * * 1-5/2", "0 0 * * */2", "0 0 */2 * 1", "0 0 * * 0-6", "0 0 1 * 0-6", "0 0 1 * 0,1,2,3,4,5,6", "0 0 * * 0-2", "0 0 * * ?", "0 0 1/3 * *", "0 0 * * 0", "0 0 * * MON-FRI", "0 0 * * 0,3", "0 0 1 JAN,MAR *", "0 0 * */2 *", "0 1-23/3 * * *", "*/10 8-16 * * 1-5", "0 0 */3 * *", "0 5 1,15 * 5", "0 9 * * 0-5", "0 0 29 2 *", "0 0 * * 1/2", "0 0 1 * 0", "0 7 * * TUE-THU", "0 0 * * SAT,SUN"}
	parser := cronScheduleParser()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if testing.Short() {
		end = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	}
	for _, expr := range inputs {
		t.Run(expr, func(t *testing.T) {
			parsed, err := parser.Parse(expr)
			if err != nil {
				t.Fatal(err)
			}
			spec := parsed.(*cron.SpecSchedule)
			calendars, err := CronToSystemdCalendars(expr)
			if err != nil {
				t.Fatal(err)
			}
			want := make([]time.Time, 0)
			next := spec.Next(start.Add(-time.Minute))
			for !next.IsZero() && next.Before(end) {
				want = append(want, next)
				next = spec.Next(next)
			}
			got := make([]time.Time, 0)
			for at := start; at.Before(end); at = at.Add(time.Minute) {
				for _, cal := range calendars {
					if matchesCalendar(cal, at) {
						got = append(got, at)
						break
					}
				}
			}
			if len(got) != len(want) {
				t.Fatalf("got %d instants, want %d", len(got), len(want))
			}
			for i := range got {
				if !got[i].Equal(want[i]) {
					t.Fatalf("instant %d: got %s, want %s", i, got[i], want[i])
				}
			}
		})
	}
}

func TestGeneratedCalendarsAcceptedBySystemd(t *testing.T) {
	path, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("systemd-analyze not on PATH")
	}
	inputs := []string{"*/15 * * * *", "0 9 * * 1-5", "0 9 1 * 1", "0 0 * JAN *", "0 0 * * 1-5/2", "0 0 * * */2", "0 0 * * 0-6", "0 0 1 * 0-6", "0 0 1 * 0,1,2,3,4,5,6", "0 0 * * 0-2", "0 0 * * ?", "0 0 1/3 * *", "0 0 * * 0", "0 0 * * MON-FRI", "0 0 * * 0,3", "0 0 1 JAN,MAR *", "0 0 * */2 *", "0 1-23/3 * * *", "*/10 8-16 * * 1-5", "0 0 */3 * *", "0 5 1,15 * 5", "0 9 * * 0-5", "0 0 29 2 *", "0 0 * * 1/2", "0 0 1 * 0", "0 7 * * TUE-THU", "0 0 * * SAT,SUN"}
	for _, expr := range inputs {
		calendars, err := CronToSystemdCalendars(expr)
		if err != nil {
			t.Fatal(err)
		}
		for _, cal := range calendars {
			t.Run(cal, func(t *testing.T) {
				cmd := exec.Command(path, "calendar", cal)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("systemd-analyze calendar %q: %v: %s", cal, err, output)
				}
			})
		}
	}
}

func matchesCalendar(cal string, at time.Time) bool {
	fields := strings.Fields(cal)
	weekday := ""
	if len(fields) == 3 {
		weekday = fields[0]
		fields = fields[1:]
	}
	if len(fields) != 2 {
		return false
	}
	date := strings.Split(fields[0], "-")
	clock := strings.Split(fields[1], ":")
	if len(date) != 3 || len(clock) != 3 {
		return false
	}
	monthNames := map[string]int{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}
	weekdayNames := map[string]int{"Sun": 0, "Mon": 1, "Tue": 2, "Wed": 3, "Thu": 4, "Fri": 5, "Sat": 6}
	return componentMatches(date[0], at.Year(), nil) && componentMatches(date[1], int(at.Month()), monthNames) && componentMatches(date[2], at.Day(), nil) && componentMatches(clock[0], at.Hour(), nil) && componentMatches(clock[1], at.Minute(), nil) && componentMatches(clock[2], 0, nil) && (weekday == "" || componentMatches(weekday, int(at.Weekday()), weekdayNames))
}

func componentMatches(field string, value int, names map[string]int) bool {
	if field == "*" {
		return true
	}
	for _, atom := range strings.Split(field, ",") {
		rangeParts := strings.Split(atom, "..")
		lo, ok1 := parseCalendarValue(rangeParts[0], names)
		if !ok1 {
			continue
		}
		hi := lo
		if len(rangeParts) == 2 {
			var ok bool
			hi, ok = parseCalendarValue(rangeParts[1], names)
			if !ok {
				continue
			}
		}
		if value >= lo && value <= hi {
			return true
		}
	}
	return false
}

func parseCalendarValue(value string, names map[string]int) (int, bool) {
	if n, ok := names[value]; ok {
		return n, true
	}
	var n int
	if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}
