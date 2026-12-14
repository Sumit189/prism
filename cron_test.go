package main

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func mustCron(t *testing.T, s string) *cronSpec {
	t.Helper()
	c, err := parseCron(s)
	if err != nil {
		t.Fatalf("parseCron(%q): %v", s, err)
	}
	return c
}

func mustTZ(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := zoneLoc(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// bitsOf lists a field's values.
func bitsOf(b uint64, hi int) []int {
	var out []int
	for i := 0; i <= hi; i++ {
		if b&(1<<i) != 0 {
			out = append(out, i)
		}
	}
	return out
}

func TestCronFields(t *testing.T) {
	for _, tc := range []struct {
		expr                       string
		min, hour, dom, month, dow string
	}{
		{"* * * * *", "0-59", "0-23", "1-31", "1-12", "0-6"},
		{"0 3 * * *", "0", "3", "1-31", "1-12", "0-6"},
		{"*/15 9-17/2 1,15 JAN,jul MON-FRI", "0 15 30 45", "9 11 13 15 17", "1 15", "1 7", "1-5"},
		{"5/20 0 * * 7", "5 25 45", "0", "1-31", "1-12", "0"}, // a/n runs to the end; 7 is Sunday
		{"0 0 ? * sun,6", "0", "0", "1-31", "1-12", "0 6"},
		{"0 0 * dec-dec 5-7", "0", "0", "1-31", "12", "0 5 6"},
		{"1,2,3-5 * * * *", "1-5", "0-23", "1-31", "1-12", "0-6"},
		{"@daily", "0", "0", "1-31", "1-12", "0-6"},
		{"@HOURLY", "0", "0-23", "1-31", "1-12", "0-6"},
		{"@weekly", "0", "0", "1-31", "1-12", "0"},
		{"@monthly", "0", "0", "1", "1-12", "0-6"},
		{"@yearly", "0", "0", "1", "1", "0-6"},
	} {
		c := mustCron(t, tc.expr)
		got := []string{fmtBits(bitsOf(c.min, 59)), fmtBits(bitsOf(c.hour, 23)), fmtBits(bitsOf(c.dom, 31)), fmtBits(bitsOf(c.month, 12)), fmtBits(bitsOf(c.dow, 7))}
		want := []string{tc.min, tc.hour, tc.dom, tc.month, tc.dow}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q field %d: %s, want %s", tc.expr, i, got[i], want[i])
			}
		}
	}
}

// fmtBits writes a run of every value from a to b as "a-b", else the values.
func fmtBits(v []int) string {
	if len(v) > 2 && v[len(v)-1]-v[0] == len(v)-1 {
		return strconv.Itoa(v[0]) + "-" + strconv.Itoa(v[len(v)-1])
	}
	var s []string
	for _, x := range v {
		s = append(s, strconv.Itoa(x))
	}
	return strings.Join(s, " ")
}

func TestCronInvalid(t *testing.T) {
	for expr, want := range map[string]string{
		"":                "five fields",
		"* * * *":         "five fields",
		"* * * * * *":     "five fields",
		"60 * * * *":      "minute",
		"* 24 * * *":      "out of range",
		"* * 0 * *":       "day of month",
		"* * 32 * *":      "day of month",
		"* * * 13 *":      "month",
		"* * * * 8":       "day of week",
		"5-1 * * * *":     "backwards",
		"*/0 * * * *":     "step",
		"*/x * * * *":     "step",
		"*/61 * * * *":    "step",
		"1,,2 * * * *":    "empty",
		"* * * FOO *":     "not a number",
		"* * * * MONDAY":  "not a number",
		"-1 * * * *":      "not a number",
		"+1 * * * *":      "not a number",
		"@every 5m":       "unknown macro",
		"a b c d e":       "minute",
		"0 3 * JAN-FOO *": "month",
	} {
		if _, err := parseCron(expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseCron(%q) = %v, want an error about %q", expr, err, want)
		}
	}
}

func TestCronNext(t *testing.T) {
	utc := time.UTC
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02 15:04", s, utc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		expr, after string
		want        []string
	}{
		{"0 3 * * *", "2026-06-01 02:59", []string{"2026-06-01 03:00", "2026-06-02 03:00"}},
		{"0 3 * * *", "2026-06-01 03:00", []string{"2026-06-02 03:00"}}, // strictly after
		{"*/15 * * * *", "2026-06-01 10:07", []string{"2026-06-01 10:15", "2026-06-01 10:30", "2026-06-01 10:45", "2026-06-01 11:00"}},
		{"30 9 * * MON", "2026-06-03 00:00", []string{"2026-06-08 09:30", "2026-06-15 09:30"}}, // a Wednesday
		{"0 0 1 JAN,JUL *", "2026-03-01 00:00", []string{"2026-07-01 00:00", "2027-01-01 00:00"}},
		{"0 0 29 2 *", "2026-01-01 00:00", []string{"2028-02-29 00:00"}},
		{"0 12 * * 1-5", "2026-06-05 13:00", []string{"2026-06-08 12:00"}}, // Friday afternoon: Monday
		// Vixie: both days restricted: either one. The 13th, and every Friday.
		{"0 0 13 * FRI", "2026-06-01 00:00", []string{"2026-06-05 00:00", "2026-06-12 00:00", "2026-06-13 00:00", "2026-06-19 00:00"}},
		// a day field starting with * makes it AND: odd days that are Mondays
		{"0 0 */2 * 1", "2026-06-01 00:00", []string{"2026-06-15 00:00", "2026-06-29 00:00"}},
		{"0 0 1 * *", "2026-01-31 12:00", []string{"2026-02-01 00:00", "2026-03-01 00:00"}},
	} {
		c := mustCron(t, tc.expr)
		got := c.nextN(at(tc.after), utc, len(tc.want))
		var gs []string
		for _, g := range got {
			gs = append(gs, g.Format("2006-01-02 15:04"))
		}
		if strings.Join(gs, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%q after %s: %v, want %v", tc.expr, tc.after, gs, tc.want)
		}
	}
	if n := mustCron(t, "0 0 30 2 *").next(at("2026-01-01 00:00"), utc); !n.IsZero() {
		t.Errorf("February 30th ran: %v", n)
	}
	// in a zone: 03:00 in Kolkata is 21:30 UTC the day before
	n := mustCron(t, "0 3 * * *").next(at("2026-06-01 12:00"), mustTZ(t, "Asia/Kolkata"))
	if n.UTC().Format("2006-01-02 15:04") != "2026-06-01 21:30" {
		t.Errorf("Kolkata: %v", n.UTC())
	}
}

// Daylight saving time in New York, 2026: clocks go forward at 02:00 on March 8 (02:00-02:59 never happens) and back
// at 02:00 on November 1 (01:00-01:59 happens twice).
func TestCronDST(t *testing.T) {
	ny := mustTZ(t, "America/New_York")
	local := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ny)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	utc := func(ts []time.Time) string {
		var s []string
		for _, x := range ts {
			s = append(s, x.UTC().Format("01-02 15:04"))
		}
		return strings.Join(s, ",")
	}
	// spring: 02:30 doesn't exist that night: it runs at 03:00 EDT (07:00 UTC), once, and at 02:30 EDT the next day
	if got := utc(mustCron(t, "30 2 * * *").nextN(local("2026-03-07 12:00"), ny, 2)); got != "03-08 07:00,03-09 06:30" {
		t.Errorf("spring 02:30: %s", got)
	}
	// hourly across the gap: 01:00 EST, then 03:00 EDT (the 02:00 run, moved), then 04:00: no run twice
	if got := utc(mustCron(t, "0 * * * *").nextN(local("2026-03-08 00:30"), ny, 3)); got != "03-08 06:00,03-08 07:00,03-08 08:00" {
		t.Errorf("spring hourly: %s", got)
	}
	// a daily run at 03:00 is untouched
	if got := utc(mustCron(t, "0 3 * * *").nextN(local("2026-03-07 12:00"), ny, 2)); got != "03-08 07:00,03-09 07:00" {
		t.Errorf("spring 03:00: %s", got)
	}
	// autumn: 01:30 happens twice; it runs once, at the first (EDT, 05:30 UTC), and the next day at 01:30 EST
	if got := utc(mustCron(t, "30 1 * * *").nextN(local("2026-10-31 12:00"), ny, 2)); got != "11-01 05:30,11-02 06:30" {
		t.Errorf("autumn 01:30: %s", got)
	}
	// every 30 minutes: the repeated hour isn't run again
	if got := utc(mustCron(t, "*/30 * * * *").nextN(local("2026-11-01 00:45"), ny, 4)); got != "11-01 05:00,11-01 05:30,11-01 07:00,11-01 07:30" {
		t.Errorf("autumn every 30 minutes: %s", got)
	}
	// a zone with a 30-minute shift (Lord Howe, back at 02:00 on April 5, 2026): 01:45 once
	lh := mustTZ(t, "Australia/Lord_Howe")
	from, _ := time.ParseInLocation("2006-01-02 15:04", "2026-04-04 12:00", lh)
	ts := mustCron(t, "45 1 * * *").nextN(from, lh, 2)
	if len(ts) != 2 || ts[1].Sub(ts[0]) != 24*time.Hour+30*time.Minute {
		t.Errorf("Lord Howe: %v", ts)
	}
}

func TestCronDescribe(t *testing.T) {
	for expr, want := range map[string]string{
		"0 3 * * *":    "Daily at 03:00 (Asia/Kolkata)",
		"30 9 * * 1":   "Weekly on Monday at 09:30 (Asia/Kolkata)",
		"0 9 * * SUN":  "Weekly on Sunday at 09:00 (Asia/Kolkata)",
		"0 * * * *":    "Hourly, on the hour",
		"15 * * * *":   "Hourly at :15",
		"0 8 * * 1-5":  "Weekdays at 08:00 (Asia/Kolkata)",
		"0 */6 * * *":  "Cron 0 */6 * * * (Asia/Kolkata)",
		"@daily":       "Daily at 00:00 (Asia/Kolkata)",
		"0  3 *  * * ": "Daily at 03:00 (Asia/Kolkata)",
		"0 3 1-31 * 1": "Cron 0 3 1-31 * 1 (Asia/Kolkata)", // the days OR: every day, not weekly
	} {
		if got := describeCron(mustCron(t, expr), "Asia/Kolkata"); got != want {
			t.Errorf("%q: %q, want %q", expr, got, want)
		}
	}
	for expr, want := range map[string]string{"0 3 * * *": "daily", "0 3 * * 2": "weekly", "7 * * * *": "hourly", "0 3 * * 1-5": "cron", "0 3 1 * *": "cron", "0 3 1-31 * 2": "cron"} {
		if got := cronPreset(mustCron(t, expr)); got != want {
			t.Errorf("preset of %q: %s, want %s", expr, got, want)
		}
	}
	for d, want := range map[time.Duration]string{time.Minute: "Every minute", 15 * time.Minute: "Every 15 minutes", time.Hour: "Every hour", 6 * time.Hour: "Every 6 hours"} {
		if got := describeEvery(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}

func TestZones(t *testing.T) {
	if _, err := zoneLoc(""); err != nil {
		t.Errorf("the server's zone: %v", err)
	}
	for _, bad := range []string{"Mars/Olympus", "local", "Local", "/etc/localtime", "../../etc/passwd", "Europe/../UTC"} {
		if _, err := zoneLoc(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"UTC", "Europe/Berlin", "Asia/Kolkata", "America/Argentina/Buenos_Aires"} {
		if _, err := zoneLoc(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	if zoneName("Europe/Berlin") != "Europe/Berlin" || zoneName("") == "" {
		t.Error("zone names")
	}
	if err := checkGap(mustCron(t, "*/10 * * * *"), time.UTC, time.Hour, time.Now()); err == nil {
		t.Error("every 10 minutes passed a one-hour gap")
	}
	if err := checkGap(mustCron(t, "0 0 31 2 *"), time.UTC, time.Hour, time.Now()); err == nil || !strings.Contains(err.Error(), "never runs") {
		t.Errorf("never: %v", err)
	}
	if err := checkGap(mustCron(t, "0 */2 * * *"), time.UTC, time.Hour, time.Now()); err != nil {
		t.Error(err)
	}
}
