package installation

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// BackupPlan is when the database pbh runs is backed up and how long the backups are kept. An admin sets it in the panel, so it
// lies in that database (paperboat.installation_settings, BackupPlanSetting), where pbh reads it: a server that is down is not
// asked, and a restored database brings its plan with it.
type BackupPlan struct {
	Schedule  string `json:"schedule"`   // five cron fields
	AnySecond bool   `json:"any_second"` // also every change in between
	KeepDays  int    `json:"keep_days"`
}

// BackupPlanSetting is the plan's name in paperboat.installation_settings.
const BackupPlanSetting = "backups"

// DefaultBackupPlan holds until an admin sets another one.
var DefaultBackupPlan = BackupPlan{Schedule: "0 1 * * *", KeepDays: 14}

// longestBackupInterval: a schedule that hardly ever runs is no backup.
const longestBackupInterval = 31 * 24 * time.Hour

// Check returns the plan with its schedule in the one form it is written to /etc/cron.d in, or what is wrong with it.
func (p BackupPlan) Check() (BackupPlan, error) {
	// There, a line break or a sixth word would be another command.
	if strings.ContainsFunc(p.Schedule, func(r rune) bool { return r != ' ' && (r < '!' || r > '~') }) {
		return p, errors.New("a schedule has five cron fields")
	}
	every, err := ScheduleInterval(p.Schedule)
	switch {
	case err != nil:
		return p, err
	case every == 0:
		return p, errors.New("this schedule never runs")
	case every > longestBackupInterval:
		return p, errors.New("backups must run at least once a month")
	case p.KeepDays < 1 || p.KeepDays > 3650:
		return p, errors.New("backups are kept for 1 to 3650 days")
	}
	p.Schedule = strings.Join(strings.Fields(p.Schedule), " ")
	return p, nil
}

// ScheduleInterval is the longest wait between two runs of five cron fields, 0 when there are none.
func ScheduleInterval(schedule string) (time.Duration, error) {
	c, err := parseCron(schedule)
	if err != nil {
		return 0, err
	}
	return c.interval(), nil
}

type cron struct {
	minute, hour, day, month, weekday uint64 // one bit per allowed value
	anyDay, anyWeekday                bool
}

func parseCron(v string) (cron, error) {
	var c cron
	fields := strings.Fields(v)
	if len(fields) != 5 {
		return c, errors.New("a schedule has five cron fields")
	}
	for i, f := range []struct {
		set      *uint64
		min, max int
		name     string
	}{{&c.minute, 0, 59, "minute"}, {&c.hour, 0, 23, "hour"}, {&c.day, 1, 31, "day"}, {&c.month, 1, 12, "month"}, {&c.weekday, 0, 7, "weekday"}} {
		bits, err := cronField(fields[i], f.min, f.max)
		if err != nil {
			return c, fmt.Errorf("the %s field %q is not valid", f.name, fields[i])
		}
		*f.set = bits
	}
	c.weekday |= c.weekday >> 7 // 7 is Sunday too
	c.anyDay, c.anyWeekday = strings.HasPrefix(fields[2], "*"), strings.HasPrefix(fields[4], "*")
	return c, nil
}

var cronPart = regexp.MustCompile(`^(\*|([0-9]{1,2})(-([0-9]{1,2}))?)(/([0-9]{1,2}))?$`)

func cronField(field string, low, high int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		m := cronPart.FindStringSubmatch(part)
		if m == nil {
			return 0, errors.New("syntax")
		}
		from, to, step := low, high, 1
		if m[1] != "*" {
			from, _ = strconv.Atoi(m[2])
			to = from
			if m[4] != "" {
				to, _ = strconv.Atoi(m[4])
			} else if m[5] != "" {
				return 0, errors.New("a step needs a range")
			}
		}
		if m[6] != "" {
			step, _ = strconv.Atoi(m[6])
		}
		if from < low || to > high || from > to || step < 1 {
			return 0, errors.New("range")
		}
		for n := from; n <= to; n += step {
			bits |= 1 << n
		}
	}
	return bits, nil
}

// interval is the longest wait between two runs, 0 when there are none. Looked at over eight years, which holds every
// calendar case including 29 February.
func (c cron) interval() time.Duration {
	var longest, previous time.Duration
	seen := false
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for day := 0; day < 8*365+2; day++ {
		date := start.AddDate(0, 0, day)
		onDay, onWeekday := c.day&(1<<date.Day()) != 0, c.weekday&(1<<int(date.Weekday())) != 0
		match := onDay && onWeekday
		// cron runs on either when both fields are restricted.
		if !c.anyDay && !c.anyWeekday {
			match = onDay || onWeekday
		}
		if !match || c.month&(1<<int(date.Month())) == 0 {
			continue
		}
		for hour := 0; hour < 24; hour++ {
			for minute := 0; c.hour&(1<<hour) != 0 && minute < 60; minute++ {
				if c.minute&(1<<minute) == 0 {
					continue
				}
				at := time.Duration(day)*24*time.Hour + time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute
				if seen {
					longest = max(longest, at-previous)
				}
				previous, seen = at, true
			}
		}
	}
	return longest
}
