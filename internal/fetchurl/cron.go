package fetchurl

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidCron indicates a malformed or impossible 5-field cron expression.
var ErrInvalidCron = errors.New("fetchurl: invalid cron expression")

// CronSchedule represents a parsed standard 5-field cron schedule
// (minute, hour, day-of-month, month, day-of-week).
type CronSchedule struct {
	expr    string
	minutes uint64 // bits 0..59
	hours   uint32 // bits 0..23
	dom     uint32 // bits 1..31
	months  uint16 // bits 1..12
	dow     uint8  // bits 0..6 (0 = Sunday)
	domWild bool
	dowWild bool
}

var cronAliases = map[string]string{
	"@hourly":    "0 * * * *",
	"@daily":     "0 0 * * *",
	"@midnight":  "0 0 * * *",
	"@weekly":    "0 0 * * 0",
	"@monthly":   "0 0 1 * *",
	"@yearly":    "0 0 1 1 *",
	"@annually":  "0 0 1 1 *",
	"@every_30m": "*/30 * * * *",
	"@every_15m": "*/15 * * * *",
	"@every_5m":  "*/5 * * * *",
}

// maxDaysPerMonth indexed by month 1..12 (February allows 29 for leap years).
var maxDaysPerMonth = [13]int{
	0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31,
}

// ParseCron parses a standard 5-field cron expression ("minute hour dom month dow")
// or supported alias (@hourly, @daily, @weekly, @monthly, @yearly, @every_30m, etc.).
func ParseCron(expr string) (*CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty expression", ErrInvalidCron)
	}

	expanded := trimmed
	if strings.HasPrefix(trimmed, "@") {
		alias, ok := cronAliases[strings.ToLower(trimmed)]
		if !ok {
			return nil, fmt.Errorf("%w: unknown alias %q", ErrInvalidCron, trimmed)
		}
		expanded = alias
	}

	fields := strings.Fields(expanded)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: expected 5 fields, got %d", ErrInvalidCron, len(fields))
	}

	minutes, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, fmt.Errorf("%w: minute: %v", ErrInvalidCron, err)
	}
	hours, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, fmt.Errorf("%w: hour: %v", ErrInvalidCron, err)
	}
	dom, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, fmt.Errorf("%w: day-of-month: %v", ErrInvalidCron, err)
	}
	months, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, fmt.Errorf("%w: month: %v", ErrInvalidCron, err)
	}
	dow, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return nil, fmt.Errorf("%w: day-of-week: %v", ErrInvalidCron, err)
	}

	cs := &CronSchedule{
		expr:    trimmed,
		minutes: minutes,
		hours:   uint32(hours),
		dom:     uint32(dom),
		months:  uint16(months),
		dow:     uint8(dow),
		domWild: fields[2] == "*",
		dowWild: fields[4] == "*",
	}

	// Reject impossible month+day-of-month combinations when day-of-week is wildcarded
	// (e.g., "0 0 31 2 *" or "0 0 31 4 *").
	if cs.dowWild && !cs.domWild && !cs.hasReachableMonthDay() {
		return nil, fmt.Errorf("%w: no calendar date matches month and day-of-month", ErrInvalidCron)
	}

	return cs, nil
}

// String returns the original trimmed cron expression.
func (c *CronSchedule) String() string {
	if c == nil {
		return ""
	}
	return c.expr
}

func (c *CronSchedule) hasReachableMonthDay() bool {
	for m := 1; m <= 12; m++ {
		if (c.months & (1 << uint(m))) == 0 {
			continue
		}
		maxDay := maxDaysPerMonth[m]
		for d := 1; d <= maxDay; d++ {
			if (c.dom & (1 << uint(d))) != 0 {
				return true
			}
		}
	}
	return false
}

func (c *CronSchedule) matchesDay(day int, weekday time.Weekday) bool {
	domMatch := (c.dom & (1 << uint(day))) != 0
	dowMatch := (c.dow & (1 << uint(weekday))) != 0
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// NextAfter returns the next local time strictly after from (truncated to minute + 1 minute)
// matching the cron schedule, scanning up to 5 years safely. Returns zero time if no match exists.
func (c *CronSchedule) NextAfter(from time.Time) time.Time {
	if c == nil {
		return time.Time{}
	}
	loc := time.Local
	local := from.In(loc)
	// Truncate to current minute and advance by 1 minute.
	t := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), 0, 0, loc).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)

	for !t.After(limit) {
		if (c.months & (1 << uint(t.Month()))) == 0 {
			next := time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			if !next.After(t) {
				t = t.Add(24 * time.Hour)
			} else {
				t = next
			}
			continue
		}
		if !c.matchesDay(t.Day(), t.Weekday()) {
			next := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			if !next.After(t) {
				t = t.Add(time.Hour)
			} else {
				t = next
			}
			continue
		}
		if (c.hours & (1 << uint(t.Hour()))) == 0 {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			if !next.After(t) {
				t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
			} else {
				t = next
			}
			continue
		}
		if (c.minutes & (1 << uint(t.Minute()))) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

func parseCronField(field string, minVal, maxVal int, isDOW bool) (uint64, error) {
	if field == "" {
		return 0, errors.New("empty field")
	}
	parts := strings.Split(field, ",")
	var mask uint64
	for _, part := range parts {
		if part == "" {
			return 0, fmt.Errorf("empty list element in %q", field)
		}
		m, err := parseCronPart(part, minVal, maxVal, isDOW)
		if err != nil {
			return 0, err
		}
		mask |= m
	}
	if mask == 0 {
		return 0, fmt.Errorf("field %q matches no values", field)
	}
	return mask, nil
}

func parseCronPart(part string, minVal, maxVal int, isDOW bool) (uint64, error) {
	step := 1
	rangeExpr := part
	if strings.Contains(part, "/") {
		idx := strings.IndexByte(part, '/')
		if strings.IndexByte(part[idx+1:], '/') >= 0 {
			return 0, fmt.Errorf("too many '/' in %q", part)
		}
		rangeExpr = part[:idx]
		stepStr := part[idx+1:]
		if rangeExpr == "" || stepStr == "" {
			return 0, fmt.Errorf("invalid step expression %q", part)
		}
		s, err := parseUintStrict(stepStr)
		if err != nil || s <= 0 {
			return 0, fmt.Errorf("invalid step %q in %q", stepStr, part)
		}
		step = s
	}

	parseMax := maxVal
	if isDOW {
		parseMax = 7 // allow 7 as alias for 0 (Sunday)
	}

	var start, end int
	switch {
	case rangeExpr == "*":
		start, end = minVal, maxVal
	case strings.Contains(rangeExpr, "-"):
		idx := strings.IndexByte(rangeExpr, '-')
		if strings.IndexByte(rangeExpr[idx+1:], '-') >= 0 {
			return 0, fmt.Errorf("invalid range %q", rangeExpr)
		}
		aStr, bStr := rangeExpr[:idx], rangeExpr[idx+1:]
		if aStr == "" || bStr == "" {
			return 0, fmt.Errorf("invalid range %q", rangeExpr)
		}
		a, err := parseUintStrict(aStr)
		if err != nil {
			return 0, fmt.Errorf("invalid range start %q", aStr)
		}
		b, err := parseUintStrict(bStr)
		if err != nil {
			return 0, fmt.Errorf("invalid range end %q", bStr)
		}
		if a < minVal || a > parseMax || b < minVal || b > parseMax {
			return 0, fmt.Errorf("range %d-%d out of bounds [%d,%d]", a, b, minVal, parseMax)
		}
		if a > b {
			return 0, fmt.Errorf("range start %d > end %d", a, b)
		}
		start, end = a, b
	default:
		v, err := parseUintStrict(rangeExpr)
		if err != nil {
			return 0, fmt.Errorf("invalid value %q", rangeExpr)
		}
		if v < minVal || v > parseMax {
			return 0, fmt.Errorf("value %d out of bounds [%d,%d]", v, minVal, parseMax)
		}
		if strings.Contains(part, "/") {
			// Standard cron: "a/n" starts at a up to maxVal (or 7 if a==7 for DOW).
			start = v
			end = maxVal
			if isDOW && v == 7 {
				start = 0
			}
		} else {
			start, end = v, v
		}
	}

	var mask uint64
	for v := start; v <= end; v += step {
		bit := v
		if isDOW && bit == 7 {
			bit = 0
		}
		mask |= 1 << uint(bit)
	}
	return mask, nil
}

func parseUintStrict(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty integer")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit in %q", s)
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	return v, nil
}
