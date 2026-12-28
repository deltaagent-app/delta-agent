package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	// Calendar schedules name IANA zones. Embedding the zone database keeps
	// them working on a host without /usr/share/zoneinfo, and keeps the DST
	// tests independent of the machine's copy.
	_ "time/tzdata"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// maxScheduleTimes bounds a calendar's times of day (every 30 minutes).
	maxScheduleTimes = 48
	// scheduleMissedGrace is how late the scheduler may reach an occurrence
	// and still count it as on time. Ticks are 30 s apart and one pass creates
	// tasks one after another (a worktree each, perhaps), so a few minutes of
	// slack keeps an ordinary tick from ever counting as a missed run.
	scheduleMissedGrace = 5 * time.Minute
	// maxMissedCount bounds the count of missed calendar occurrences after a
	// very long outage; the count only feeds the timeline row.
	maxMissedCount = 1000
	// maxSchedulePreview bounds the preview endpoint's run count.
	maxSchedulePreview = 10
)

// weekdayKeys is the wire name of each day, indexed by time.Weekday.
var weekdayKeys = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// weekdayOrder is the Monday-first order weekdays are stored and returned in.
var weekdayOrder = []time.Weekday{
	time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday,
	time.Saturday, time.Sunday,
}

// calendar is a parsed calendar cadence: local times of day on a set of
// weekdays in one zone.
type calendar struct {
	loc   *time.Location
	times []int   // minutes after local midnight, sorted and unique
	days  [7]bool // indexed by time.Weekday
}

// normalizeScheduleTimes validates "HH:MM" times and returns them sorted and
// unique. "9:05" is accepted and stored as "09:05".
func normalizeScheduleTimes(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: a calendar schedule needs at least one time of day (\"HH:MM\")", ErrInvalid)
	}
	seen := make(map[int]bool, len(in))
	minutes := make([]int, 0, len(in))
	for _, raw := range in {
		m, err := parseClock(raw)
		if err != nil {
			return nil, err
		}
		if !seen[m] {
			seen[m] = true
			minutes = append(minutes, m)
		}
	}
	if len(minutes) > maxScheduleTimes {
		return nil, fmt.Errorf("%w: a calendar schedule takes at most %d times of day", ErrInvalid, maxScheduleTimes)
	}
	slices.Sort(minutes)
	out := make([]string, len(minutes))
	for i, m := range minutes {
		out[i] = fmt.Sprintf("%02d:%02d", m/60, m%60)
	}
	return out, nil
}

// parseClock reads "HH:MM" (24-hour) as minutes after midnight.
func parseClock(raw string) (int, error) {
	value := strings.TrimSpace(raw)
	hh, mm, ok := strings.Cut(value, ":")
	bad := fmt.Errorf("%w: time %q is not a 24-hour \"HH:MM\" between 00:00 and 23:59", ErrInvalid, raw)
	if !ok || len(hh) < 1 || len(hh) > 2 || len(mm) != 2 {
		return 0, bad
	}
	h, err := strconv.Atoi(hh)
	if err != nil || h < 0 || h > 23 || strings.ContainsAny(hh, "+-") {
		return 0, bad
	}
	m, err := strconv.Atoi(mm)
	if err != nil || m < 0 || m > 59 || strings.ContainsAny(mm, "+-") {
		return 0, bad
	}
	return h*60 + m, nil
}

// normalizeScheduleWeekdays validates day names and returns them unique in
// Monday-first order. An empty list means every day.
func normalizeScheduleWeekdays(in []string) ([]string, error) {
	var days [7]bool
	if len(in) == 0 {
		for i := range days {
			days[i] = true
		}
	}
	for _, raw := range in {
		key := strings.ToLower(strings.TrimSpace(raw))
		if len(key) > 3 {
			key = key[:3] // "monday" -> "mon"
		}
		idx := slices.Index(weekdayKeys[:], key)
		if idx < 0 {
			return nil, fmt.Errorf("%w: weekday %q is not one of mon, tue, wed, thu, fri, sat, sun", ErrInvalid, raw)
		}
		days[idx] = true
	}
	out := make([]string, 0, 7)
	for _, day := range weekdayOrder {
		if days[day] {
			out = append(out, weekdayKeys[day])
		}
	}
	return out, nil
}

// loadScheduleZone loads an IANA zone. "Local" is refused: a stored schedule
// must not change meaning when the server moves.
func loadScheduleZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "local") {
		return nil, fmt.Errorf("%w: timezone must be an IANA zone name such as \"Europe/Amsterdam\" or \"UTC\"", ErrInvalid)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: timezone %q is not a known IANA zone", ErrInvalid, name)
	}
	return loc, nil
}

// serverZoneName is the server's IANA zone, detected once.
var serverZoneName = sync.OnceValue(detectServerZone)

// detectServerZone names the zone time.Local was loaded from: $TZ, then the
// /etc/localtime link, then /etc/timezone, else UTC. Go itself only knows the
// local zone as "Local", which a stored schedule must not depend on.
func detectServerZone() string {
	valid := func(name string) (string, bool) {
		name = strings.TrimSpace(name)
		for _, prefix := range []string{"posix/", "right/"} {
			name = strings.TrimPrefix(name, prefix)
		}
		if name == "" || strings.EqualFold(name, "local") {
			return "", false
		}
		if _, err := time.LoadLocation(name); err != nil {
			return "", false
		}
		return name, true
	}
	fromPath := func(path string) (string, bool) {
		const marker = "zoneinfo/"
		if i := strings.LastIndex(path, marker); i >= 0 {
			return valid(path[i+len(marker):])
		}
		return "", false
	}
	if tz, ok := os.LookupEnv("TZ"); ok {
		tz = strings.TrimPrefix(tz, ":")
		if tz == "" {
			return "UTC" // TZ="" means UTC to Go
		}
		if name, ok := valid(tz); ok {
			return name
		}
		if name, ok := fromPath(tz); ok {
			return name
		}
	}
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		if name, ok := fromPath(link); ok {
			return name
		}
	}
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if name, ok := fromPath(target); ok {
			return name
		}
	}
	if data, err := os.ReadFile("/etc/timezone"); err == nil {
		if name, ok := valid(string(data)); ok {
			return name
		}
	}
	return "UTC"
}

// parseCalendar builds the calendar of a schedule whose fields were
// normalized by normalizeScheduleCadence.
func parseCalendar(sched model.Schedule) (calendar, error) {
	loc, err := loadScheduleZone(sched.Timezone)
	if err != nil {
		return calendar{}, err
	}
	cal := calendar{loc: loc}
	for _, raw := range sched.Times {
		m, err := parseClock(raw)
		if err != nil {
			return calendar{}, err
		}
		cal.times = append(cal.times, m)
	}
	if len(cal.times) == 0 {
		return calendar{}, fmt.Errorf("%w: a calendar schedule needs at least one time of day", ErrInvalid)
	}
	slices.Sort(cal.times)
	cal.times = slices.Compact(cal.times)
	anyDay := false
	for _, raw := range sched.Weekdays {
		idx := slices.Index(weekdayKeys[:], raw)
		if idx < 0 {
			return calendar{}, fmt.Errorf("%w: weekday %q is not one of mon..sun", ErrInvalid, raw)
		}
		cal.days[idx] = true
		anyDay = true
	}
	if !anyDay {
		for i := range cal.days {
			cal.days[i] = true
		}
	}
	return cal, nil
}

// wallTime returns the instant of a local date and time of day in loc.
//
// Across DST it follows two rules. A wall time that occurs twice (the hour
// repeated when clocks go back) resolves to its first instant, so it runs
// once. A wall time that does not exist (skipped when clocks go forward)
// resolves to the transition itself: the first valid instant after it.
// time.Date leaves both cases to the implementation, so they are decided here
// from the zone bounds.
func wallTime(loc *time.Location, y int, mon time.Month, d, minute int) time.Time {
	hh, mm := minute/60, minute%60
	t := time.Date(y, mon, d, hh, mm, 0, 0, loc)
	want := time.Date(y, mon, d, hh, mm, 0, 0, time.UTC)
	got := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	switch {
	case got.Equal(want):
		start, _ := t.ZoneBounds()
		if start.IsZero() {
			return t
		}
		_, prevOffset := start.Add(-time.Second).Zone()
		_, offset := t.Zone()
		if prevOffset > offset {
			// Clocks went back at start. If the same wall time also existed
			// just before, that earlier instant is the one that runs.
			earlier := want.Add(-time.Duration(prevOffset) * time.Second)
			if earlier.Before(start) {
				return earlier.In(loc)
			}
		}
		return t
	case got.After(want):
		// Placed after the gap: the gap ends where t's zone period starts.
		start, _ := t.ZoneBounds()
		return start
	default:
		// Placed before the gap: the gap ends where t's zone period ends.
		_, end := t.ZoneBounds()
		return end
	}
}

// next returns the first occurrence strictly after after.
func (c calendar) next(after time.Time) time.Time {
	local := after.In(c.loc)
	y, mon, d := local.Date()
	var best time.Time
	hit := 99
	// Start a day early: a time skipped by a gap near midnight may resolve
	// into the next day. A non-empty weekday set matches within a week.
	for i := -1; i <= 8 && i <= hit+1; i++ {
		day := time.Date(y, mon, d+i, 0, 0, 0, 0, time.UTC)
		if !c.days[day.Weekday()] {
			continue
		}
		for _, m := range c.times {
			t := wallTime(c.loc, day.Year(), day.Month(), day.Day(), m)
			if t.After(after) && (best.IsZero() || t.Before(best)) {
				best = t
				hit = min(hit, i)
			}
		}
	}
	return best.UTC()
}

// prev returns the latest occurrence at or before at.
func (c calendar) prev(at time.Time) time.Time {
	local := at.In(c.loc)
	y, mon, d := local.Date()
	var best time.Time
	hit := -99
	for i := 1; i >= -8 && i >= hit-1; i-- {
		day := time.Date(y, mon, d+i, 0, 0, 0, 0, time.UTC)
		if !c.days[day.Weekday()] {
			continue
		}
		for _, m := range c.times {
			t := wallTime(c.loc, day.Year(), day.Month(), day.Day(), m)
			if !t.After(at) && (best.IsZero() || t.After(best)) {
				best = t
				hit = max(hit, i)
			}
		}
	}
	return best.UTC()
}

// normalizeScheduleCadence validates and canonicalises the cadence fields of
// a schedule: kind, interval or calendar fields, and the missed-run policy.
// A calendar without a timezone takes the server's zone, stored by name.
func normalizeScheduleCadence(sched *model.Schedule) error {
	kind := strings.ToLower(strings.TrimSpace(sched.Kind))
	if kind == "" {
		kind = model.ScheduleInterval
	}
	switch kind {
	case model.ScheduleInterval:
		if sched.IntervalMinutes < 1 {
			return fmt.Errorf("%w: interval_minutes must be >= 1", ErrInvalid)
		}
		sched.Times, sched.Weekdays, sched.Timezone = nil, nil, ""
	case model.ScheduleCalendar:
		times, err := normalizeScheduleTimes(sched.Times)
		if err != nil {
			return err
		}
		days, err := normalizeScheduleWeekdays(sched.Weekdays)
		if err != nil {
			return err
		}
		zone := strings.TrimSpace(sched.Timezone)
		if zone == "" {
			zone = serverZoneName()
		}
		if _, err := loadScheduleZone(zone); err != nil {
			return err
		}
		sched.Times, sched.Weekdays, sched.Timezone = times, days, zone
		sched.IntervalMinutes = 0
	default:
		return fmt.Errorf("%w: kind must be %q or %q", ErrInvalid, model.ScheduleInterval, model.ScheduleCalendar)
	}
	sched.Kind = kind
	missed := strings.ToLower(strings.TrimSpace(sched.MissedRun))
	switch missed {
	case "":
		missed = model.ScheduleMissedSkip
	case model.ScheduleMissedSkip, model.ScheduleMissedRunOnce:
	default:
		return fmt.Errorf("%w: missed_run must be %q or %q", ErrInvalid, model.ScheduleMissedSkip, model.ScheduleMissedRunOnce)
	}
	sched.MissedRun = missed
	return nil
}

// scheduleIsCalendar reports a calendar schedule. Anything else, including
// a row written before kinds existed, is an interval schedule.
func scheduleIsCalendar(sched model.Schedule) bool {
	return sched.Kind == model.ScheduleCalendar
}

// scheduleFirstRun is the first occurrence of a new or re-timed schedule:
// one interval from now, or the calendar's next occurrence after now.
func scheduleFirstRun(sched model.Schedule, now time.Time) (time.Time, error) {
	if !scheduleIsCalendar(sched) {
		return now.Add(scheduleInterval(sched)), nil
	}
	cal, err := parseCalendar(sched)
	if err != nil {
		return time.Time{}, err
	}
	return cal.next(now), nil
}

// scheduleCadenceChanged reports whether an update re-times a schedule, so
// its next occurrence must be computed afresh.
func scheduleCadenceChanged(before, after model.Schedule) bool {
	if scheduleIsCalendar(before) != scheduleIsCalendar(after) {
		return true
	}
	if !scheduleIsCalendar(after) {
		return before.IntervalMinutes != after.IntervalMinutes
	}
	return before.Timezone != after.Timezone ||
		!slices.Equal(before.Times, after.Times) ||
		!slices.Equal(before.Weekdays, after.Weekdays)
}

// dueAccount describes one due schedule at the moment the scheduler reaches
// it: the occurrences that fell due since next_run_at, split into those it
// reached on time and those it missed.
type dueAccount struct {
	// next is the first occurrence strictly after now.
	next time.Time
	// onTime is set when the newest occurrence at or before now is within
	// scheduleMissedGrace, so a task should run for it.
	onTime bool
	// latest is the newest occurrence at or before now.
	latest time.Time
	// missed counts occurrences older than the grace; firstMissed and
	// lastMissed bound them. capped is set when the count stopped at
	// maxMissedCount.
	missed      int
	firstMissed time.Time
	lastMissed  time.Time
	capped      bool
}

// accountDue splits the occurrences in [next_run_at, now] into on-time and
// missed ones. A schedule without next_run_at is due now and on time.
func accountDue(sched model.Schedule, now time.Time) (dueAccount, error) {
	due := now
	if sched.NextRunAt != nil && !sched.NextRunAt.IsZero() && !sched.NextRunAt.After(now) {
		due = *sched.NextRunAt
	}
	cutoff := now.Add(-scheduleMissedGrace)
	var acct dueAccount

	if !scheduleIsCalendar(sched) {
		interval := scheduleInterval(sched)
		steps := now.Sub(due) / interval
		latest := due.Add(steps * interval)
		// The interval grid is anchored on the previous due time, exactly as
		// before calendar schedules existed.
		acct.next = nextScheduleRun(sched, now)
		acct.latest = latest
		acct.onTime = !latest.Before(cutoff)
		if due.Before(cutoff) {
			late := (cutoff.Sub(due) + interval - 1) / interval // ceil
			late = min(late, steps+1)
			acct.missed = int(late)
			acct.firstMissed = due
			acct.lastMissed = due.Add((late - 1) * interval)
		}
		return acct, nil
	}

	cal, err := parseCalendar(sched)
	if err != nil {
		return dueAccount{}, err
	}
	acct.next = cal.next(now)
	latest := cal.prev(now)
	if latest.Before(due) {
		// next_run_at was not on the calendar grid (set by an older build):
		// it is the newest occurrence there is.
		latest = due
	}
	acct.latest = latest
	acct.onTime = !latest.Before(cutoff)
	for t := due; t.Before(cutoff); t = cal.next(t) {
		if acct.missed == maxMissedCount {
			acct.capped = true
			break
		}
		if acct.missed == 0 {
			acct.firstMissed = t
		}
		acct.missed++
		acct.lastMissed = t
	}
	return acct, nil
}

// scheduleRuns lists count occurrences starting at first, in order.
func scheduleRuns(sched model.Schedule, first time.Time, count int) ([]time.Time, error) {
	runs := make([]time.Time, 0, count)
	if count <= 0 {
		return runs, nil
	}
	runs = append(runs, first.UTC())
	if !scheduleIsCalendar(sched) {
		interval := scheduleInterval(sched)
		for len(runs) < count {
			runs = append(runs, runs[len(runs)-1].Add(interval))
		}
		return runs, nil
	}
	cal, err := parseCalendar(sched)
	if err != nil {
		return nil, err
	}
	for len(runs) < count {
		runs = append(runs, cal.next(runs[len(runs)-1]))
	}
	return runs, nil
}
