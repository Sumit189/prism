package main

// A compact cron for the schedules (scheduler.go): the five fields of crontab(5), minute hour day-of-month month
// day-of-week, each a *, a value, a range a-b, a list a,b,c, or a step */n, a-b/n, a/n (from a to the end), with
// the names JAN-DEC and SUN-SAT (any case, also in ranges), 7 as another Sunday, ? as *, and the macros @hourly,
// @daily (@midnight), @weekly, @monthly, @yearly (@annually). As in Vixie cron, when both day fields are restricted
// a day matches either one (0 0 1 * MON: the 1st, and every Monday); when either starts with * both must match.
//
// Times are wall-clock times in the schedule's zone (time/tzdata is built in, so any IANA name works without the
// system's zone files). Daylight saving time, Vixie-style: a time skipped when clocks go forward (02:30 on the
// spring night in Europe or America) runs at the first instant after the gap (03:00), once; a time that happens
// twice when clocks go back runs once, at its first occurrence.

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // IANA zones without the system's zoneinfo (slim containers)
)

type cronSpec struct {
	src                        string
	min, hour, dom, month, dow uint64 // bit i set: value i matches
	domStar, dowStar           bool   // the day field starts with * (or ?): the other one alone decides
}

var cronMacros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var (
	cronMonths = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	cronDays   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

// parseCron reads a five-field expression (or a macro). Its errors say which field is wrong, for the editor.
func parseCron(s string) (*cronSpec, error) {
	src := strings.Join(strings.Fields(s), " ")
	expr := src
	if strings.HasPrefix(expr, "@") {
		m, ok := cronMacros[strings.ToLower(expr)]
		if !ok {
			return nil, fmt.Errorf("unknown macro %q: use @hourly, @daily, @weekly, @monthly or @yearly", expr)
		}
		expr = m
	}
	f := strings.Fields(expr)
	if len(f) != 5 {
		return nil, fmt.Errorf("a schedule has five fields (minute hour day-of-month month day-of-week), not %d", len(f))
	}
	c := &cronSpec{src: src}
	var err error
	fields := []struct {
		dst    *uint64
		lo, hi int
		names  []string
		base   int
		what   string
	}{
		{&c.min, 0, 59, nil, 0, "minute"}, {&c.hour, 0, 23, nil, 0, "hour"}, {&c.dom, 1, 31, nil, 0, "day of month"},
		{&c.month, 1, 12, cronMonths, 1, "month"}, {&c.dow, 0, 7, cronDays, 0, "day of week"},
	}
	for i, x := range fields {
		if *x.dst, err = cronField(f[i], x.lo, x.hi, x.names, x.base); err != nil {
			return nil, fmt.Errorf("%s %q: %v", x.what, f[i], err)
		}
	}
	if c.dow&(1<<7) != 0 { // 7 is Sunday too
		c.dow = c.dow&^(1<<7) | 1
	}
	c.domStar = f[2][0] == '*' || f[2][0] == '?'
	c.dowStar = f[4][0] == '*' || f[4][0] == '?'
	return c, nil
}

// cronField reads one field into a bit set of the values it matches.
func cronField(f string, lo, hi int, names []string, base int) (uint64, error) {
	val := func(s string) (int, error) {
		for i, n := range names {
			if strings.EqualFold(s, n) {
				return i + base, nil
			}
		}
		v, err := strconv.Atoi(s)
		if err != nil || s == "" || s[0] == '+' || s[0] == '-' {
			return 0, fmt.Errorf("%q is not a number%s", s, map[bool]string{true: " or a name", false: ""}[names != nil])
		}
		if v < lo || v > hi {
			return 0, fmt.Errorf("%d is out of range %d-%d", v, lo, hi)
		}
		return v, nil
	}
	var bits uint64
	for _, part := range strings.Split(f, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n < 1 || n > hi {
				return 0, fmt.Errorf("step %q must be a number from 1 to %d", stepS, hi)
			}
			step = n
		}
		var a, b int
		switch {
		case rng == "":
			return 0, fmt.Errorf("an empty value")
		case rng == "*" || rng == "?":
			a, b = lo, hi
		default:
			x, y, isRange := strings.Cut(rng, "-")
			var err error
			if a, err = val(x); err != nil {
				return 0, err
			}
			switch {
			case isRange:
				if b, err = val(y); err != nil {
					return 0, err
				}
				if b < a {
					return 0, fmt.Errorf("the range %s runs backwards", rng)
				}
			case hasStep:
				b = hi // a/n: from a to the end
			default:
				b = a
			}
		}
		for v := a; v <= b; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

// dayMatches: the calendar day matches the month and the day fields (Vixie's OR when both days are restricted).
func (c *cronSpec) dayMatches(d time.Time) bool {
	if c.month&(1<<int(d.Month())) == 0 {
		return false
	}
	dom, dow := c.dom&(1<<d.Day()) != 0, c.dow&(1<<int(d.Weekday())) != 0
	if c.domStar || c.dowStar {
		return dom && dow
	}
	return dom || dow
}

// cronSearchDays bounds the search: 28 years holds every weekday on every date (Feb 29 on a Monday included).
const cronSearchDays = 366 * 29

// next is the first time strictly after `after` that the schedule matches in loc; zero when it never does
// (February 30th).
func (c *cronSpec) next(after time.Time, loc *time.Location) time.Time {
	t := after.In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) // the calendar, free of DST
	for i := 0; i < cronSearchDays; i, day = i+1, day.AddDate(0, 0, 1) {
		if !c.dayMatches(day) {
			continue
		}
		for h := 0; h < 24; h++ {
			if c.hour&(1<<h) == 0 {
				continue
			}
			for m := 0; m < 60; m++ {
				if c.min&(1<<m) == 0 {
					continue
				}
				if at := wallTime(day.Year(), day.Month(), day.Day(), h, m, loc); at.After(after) {
					return at
				}
			}
		}
	}
	return time.Time{}
}

// nextN is the next n run times after t.
func (c *cronSpec) nextN(after time.Time, loc *time.Location, n int) []time.Time {
	var out []time.Time
	for len(out) < n {
		if after = c.next(after, loc); after.IsZero() {
			break
		}
		out = append(out, after)
	}
	return out
}

// wallTime is the instant a wall-clock minute in loc names: in a gap (clocks went forward) the first instant after
// it, and for a time that happens twice the first.
func wallTime(y int, mo time.Month, d, h, mi int, loc *time.Location) time.Time {
	t := time.Date(y, mo, d, h, mi, 0, 0, loc)
	if t.Day() != d || t.Hour() != h || t.Minute() != mi {
		want := time.Date(y, mo, d, h, mi, 0, 0, time.UTC)
		start := t.Add(-4 * time.Hour).Truncate(time.Minute)
		for i := 0; i <= 8*60; i++ {
			w := start.Add(time.Duration(i) * time.Minute)
			if !wallOf(w).Before(want) {
				return w
			}
		}
		return t
	}
	for _, back := range []time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour, 30 * time.Minute} {
		if e := t.Add(-back); wallOf(e).Equal(wallOf(t)) {
			return e
		}
	}
	return t
}

// wallOf is t's wall clock (to the minute) as a UTC time, to compare wall clocks across offsets.
func wallOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
}

// ---- time zones ----

// serverZone is the IANA name of this machine's zone: $TZ, else where /etc/localtime points; "" when it can't
// tell (then the zone is called by its offset).
var serverZone = sync.OnceValue(func() string {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if _, z, ok := strings.Cut(p, "zoneinfo/"); ok {
			if _, err := time.LoadLocation(z); err == nil {
				return z
			}
		}
	}
	return ""
})

// zoneLoc is a schedule's zone: an IANA name, or "" for the server's.
func zoneLoc(name string) (*time.Location, error) {
	if name == "" {
		if z := serverZone(); z != "" {
			return time.LoadLocation(z)
		}
		return time.Local, nil
	}
	if strings.EqualFold(name, "local") || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
		return nil, fmt.Errorf("%q is not a time zone: use an IANA name such as Europe/Berlin or UTC", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%q is not a time zone: use an IANA name such as Europe/Berlin or UTC", name)
	}
	return loc, nil
}

// zoneName is how a schedule's zone is shown: its IANA name, or the server's offset when it has none.
func zoneName(name string) string {
	if name != "" {
		return name
	}
	if z := serverZone(); z != "" {
		return z
	}
	_, off := time.Now().Zone()
	if off == 0 {
		return "UTC"
	}
	sign := "+"
	if off < 0 {
		sign, off = "-", -off
	}
	return fmt.Sprintf("UTC%s%02d:%02d", sign, off/3600, off%3600/60)
}

// ---- in words ----

var cronDayNames = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}

// single is the one value a field's bits hold, or -1.
func cronOne(bits uint64, lo, hi int) int {
	v := -1
	for i := lo; i <= hi; i++ {
		if bits&(1<<i) != 0 {
			if v >= 0 {
				return -1
			}
			v = i
		}
	}
	return v
}

func cronAll(bits uint64, lo, hi int) bool {
	for i := lo; i <= hi; i++ {
		if bits&(1<<i) == 0 {
			return false
		}
	}
	return true
}

// describeCron says a schedule in words: "Daily at 03:00 (Asia/Kolkata)", "Weekly on Monday at 09:30 (UTC)",
// "Hourly at :15", "Weekdays at 08:00 (…)", else "Cron 0 */6 * * * (…)".
func describeCron(c *cronSpec, zone string) string {
	m, h := cronOne(c.min, 0, 59), cronOne(c.hour, 0, 23)
	// the day of month written as *: "1-31" isn't, and with a weekday it would OR with it (every day, not weekly)
	anyDay := c.domStar && cronAll(c.dom, 1, 31) && cronAll(c.month, 1, 12)
	at := fmt.Sprintf("%02d:%02d", h, m)
	switch {
	case m >= 0 && cronAll(c.hour, 0, 23) && anyDay && cronAll(c.dow, 0, 6):
		if m == 0 {
			return "Hourly, on the hour"
		}
		return fmt.Sprintf("Hourly at :%02d", m)
	case m >= 0 && h >= 0 && anyDay && cronAll(c.dow, 0, 6):
		return fmt.Sprintf("Daily at %s (%s)", at, zone)
	case m >= 0 && h >= 0 && anyDay && cronOne(c.dow, 0, 6) >= 0:
		return fmt.Sprintf("Weekly on %s at %s (%s)", cronDayNames[cronOne(c.dow, 0, 6)], at, zone)
	case m >= 0 && h >= 0 && anyDay && c.dow == 0b0111110:
		return fmt.Sprintf("Weekdays at %s (%s)", at, zone)
	}
	return fmt.Sprintf("Cron %s (%s)", c.src, zone)
}

// describeEvery says an interval in words.
func describeEvery(d time.Duration) string {
	switch m := int(d / time.Minute); {
	case m == 1:
		return "Every minute"
	case m == 60:
		return "Every hour"
	case m%60 == 0:
		return fmt.Sprintf("Every %d hours", m/60)
	default:
		return fmt.Sprintf("Every %d minutes", m)
	}
}
